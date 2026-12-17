package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

// fakeDatasetRepo is the minimal DataRepository needed by the dir-file listing
// and the batch import: dataset lookup plus go_file rows.
type fakeDatasetRepo struct {
	interfaces.DataRepository

	dataset *types.Dataset
	files   []*types.File
	nextID  int64
	// baseDir 模拟 repository 读取时注入 storage.base_dir。
	baseDir string
}

func (r *fakeDatasetRepo) GetDatasetByID(_ context.Context, id int64) (*types.Dataset, error) {
	if r.dataset == nil || r.dataset.ID != id {
		return nil, gorm.ErrRecordNotFound
	}
	r.dataset.SetBaseDir(r.baseDir)
	return r.dataset, nil
}

func (r *fakeDatasetRepo) GetFileByPathAndDatasetID(_ context.Context, path string, datasetID int64) (*types.File, error) {
	for _, file := range r.files {
		if file.Path == path && file.DatasetID == datasetID {
			return file, nil
		}
	}
	return nil, gorm.ErrRecordNotFound
}

func (r *fakeDatasetRepo) CreateFile(_ context.Context, file *types.File) error {
	r.nextID++
	file.ID = r.nextID
	r.files = append(r.files, file)
	return nil
}

func (r *fakeDatasetRepo) SetFileDataset(_ context.Context, id int64, datasetID int64) error {
	for _, file := range r.files {
		if file.ID == id {
			file.DatasetID = datasetID
			return nil
		}
	}
	return gorm.ErrRecordNotFound
}

func (r *fakeDatasetRepo) SetFileParent(_ context.Context, id int64, parentID int64, isDir bool) error {
	for _, file := range r.files {
		if file.ID == id {
			file.ParentID = parentID
			file.IsDir = isDir
			return nil
		}
	}
	return gorm.ErrRecordNotFound
}

func (r *fakeDatasetRepo) ExistsFileByPathInDataset(_ context.Context, datasetID int64, path string) (bool, error) {
	for _, file := range r.files {
		if file.Path == path && file.DatasetID == datasetID {
			return true, nil
		}
	}
	return false, nil
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func mustSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

// TestImportDatasetDirFilesFollowsSymlinks locks in that symlinked files and
// symlinked directories are imported with the link path (so everything stays
// under the storage base dir), that broken links are reported as failures
// instead of aborting the import, and that re-running stays idempotent.
func TestImportDatasetDirFilesFollowsSymlinks(t *testing.T) {
	ctx := context.Background()
	baseDir := t.TempDir()
	const (
		datasetID int64 = 202512091
		projectID int64 = 7
	)

	dataset := &types.Dataset{ID: datasetID}
	datasetDir := utils.GetDatasetDir(baseDir, projectID, datasetID)
	mustWriteFile(t, filepath.Join(datasetDir, "real", "a.txt"), "aaa")
	mustWriteFile(t, filepath.Join(datasetDir, "real", "b.txt"), "bb")

	// Data that lives outside the dataset workspace, reachable only via links.
	external := filepath.Join(t.TempDir(), "external")
	mustWriteFile(t, filepath.Join(external, "linked.tsv"), "linked-data")
	mustWriteFile(t, filepath.Join(external, "sub", "deep.tsv"), "deep-data")

	mustSymlink(t, filepath.Join(external, "linked.tsv"), filepath.Join(datasetDir, "link.tsv"))
	mustSymlink(t, external, filepath.Join(datasetDir, "linkdir"))
	// A cycle: never descended into twice, must not hang.
	mustSymlink(t, external, filepath.Join(external, "loop"))
	// A broken link: reported, import continues.
	mustSymlink(t, filepath.Join(external, "missing.tsv"), filepath.Join(datasetDir, "broken.tsv"))

	repo := &fakeDatasetRepo{dataset: dataset, baseDir: baseDir}
	svc := &dataService{dataRepo: repo, baseDir: baseDir}

	result, err := svc.ImportDatasetDirFiles(ctx, datasetID, projectID, types.RoleDefault)
	if err != nil {
		t.Fatalf("import: %v", err)
	}

	// real/, real/a.txt, real/b.txt, link.tsv, linkdir/, linkdir/linked.tsv,
	// linkdir/sub/, linkdir/sub/deep.tsv
	if result.Imported != 8 || result.Total != 8 {
		t.Fatalf("expected 8 imported of 8 total, got imported=%d total=%d skipped=%d failed=%d errors=%v",
			result.Imported, result.Total, result.Skipped, result.Failed, result.Errors)
	}
	if result.Failed != 1 || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], "broken.tsv") {
		t.Fatalf("expected the broken link to be the only failure, got failed=%d errors=%v", result.Failed, result.Errors)
	}

	byPath := make(map[string]*types.File, len(repo.files))
	for _, file := range repo.files {
		byPath[file.Path] = file
	}

	linked := byPath[filepath.Join(datasetDir, "link.tsv")]
	if linked == nil {
		t.Fatalf("symlinked file was not imported: %v", repo.files)
	}
	if linked.IsDir {
		t.Fatalf("symlinked file imported as directory")
	}
	if linked.Size != int64(len("linked-data")) {
		t.Fatalf("expected target size %d, got %d", len("linked-data"), linked.Size)
	}

	linkDirRow := byPath[filepath.Join(datasetDir, "linkdir")]
	if linkDirRow == nil || !linkDirRow.IsDir {
		t.Fatalf("symlinked directory was not imported as a directory: %v", linkDirRow)
	}
	subRow := byPath[filepath.Join(datasetDir, "linkdir", "sub")]
	if subRow == nil || !subRow.IsDir || subRow.ParentID != linkDirRow.ID {
		t.Fatalf("nested symlinked directory has wrong hierarchy: %v", subRow)
	}
	deepRow := byPath[filepath.Join(datasetDir, "linkdir", "sub", "deep.tsv")]
	if deepRow == nil || deepRow.IsDir || deepRow.ParentID != subRow.ID {
		t.Fatalf("file inside symlinked directory has wrong hierarchy: %v", deepRow)
	}
	if byPath[filepath.Join(datasetDir, "linkdir", "loop")] != nil {
		t.Fatalf("a symlink cycle should not be imported twice")
	}
	if byPath[filepath.Join(datasetDir, "broken.tsv")] != nil {
		t.Fatalf("a broken symlink must not be imported")
	}

	// Listing reports the same files (broken link omitted) and marks them added.
	listedDir, listed, err := svc.ListDatasetDirFiles(ctx, datasetID, projectID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if listedDir != datasetDir {
		t.Fatalf("expected dir %q, got %q", datasetDir, listedDir)
	}
	// link.tsv, linkdir/linked.tsv, linkdir/sub/deep.tsv, real/a.txt, real/b.txt
	if len(listed) != 5 {
		t.Fatalf("expected 5 listed files, got %d: %v", len(listed), listed)
	}
	for _, item := range listed {
		if !item.Added {
			t.Fatalf("expected %q to be flagged as added", item.RelativePath)
		}
	}

	// Re-import is idempotent.
	again, err := svc.ImportDatasetDirFiles(ctx, datasetID, projectID, types.RoleDefault)
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	if again.Imported != 0 || again.Skipped != 8 || again.Failed != 1 {
		t.Fatalf("expected idempotent re-import, got imported=%d skipped=%d failed=%d",
			again.Imported, again.Skipped, again.Failed)
	}
	if len(repo.files) != 8 {
		t.Fatalf("expected 8 go_file rows after re-import, got %d", len(repo.files))
	}
}
