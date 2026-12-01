package service

import (
	"context"
	stderrs "errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/biox-dev/gobrave/internal/config"
	apperrors "github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

type dataService struct {
	dataRepo interfaces.DataRepository
	baseDir  string
}

func NewDataService(cfg *config.Config, dataRepo interfaces.DataRepository) interfaces.DataService {
	baseDir := ""
	if cfg != nil && cfg.Storage != nil {
		baseDir = strings.TrimSpace(cfg.Storage.BaseDir)
	}

	return &dataService{dataRepo: dataRepo, baseDir: baseDir}
}

func (s *dataService) CreateDataset(ctx context.Context, dataset *types.Dataset, projectID int64) error {
	if projectID == 0 {
		return gorm.ErrRecordNotFound
	}

	projectExists, err := s.dataRepo.ExistsProjectByID(ctx, projectID)
	if err != nil {
		return err
	}
	if !projectExists {
		return gorm.ErrRecordNotFound
	}

	// The dataset and its project binding must be created atomically so that a
	// dataset never exists without being attached to the active project.
	err = s.dataRepo.WithTransaction(ctx, func(tx interfaces.DataRepository) error {
		if err := tx.CreateDataset(ctx, dataset); err != nil {
			return err
		}

		return tx.CreateProjectDataset(ctx, &types.ProjectDataset{
			ProjectID: projectID,
			DatasetID: dataset.ID,
		})
	})
	if err != nil {
		return err
	}

	// Ensure the dataset workspace directory exists (created lazily on first
	// use by downstream steps otherwise). Shared datasets live under
	// <baseDir>/shared/dataset/<id> instead of the project directory.
	if err := s.ensureDatasetDir(dataset, projectID); err != nil {
		return err
	}

	return nil
}

// EnsureDatasetDir validates that the dataset exists and creates the dataset
// workspace directory (utils.GetDatasetDir) when it is missing. It returns the
// dataset directory path so callers can use it directly.
func (s *dataService) EnsureDatasetDir(ctx context.Context, datasetID int64, projectID int64) (string, error) {
	if datasetID == 0 || projectID == 0 {
		return "", gorm.ErrRecordNotFound
	}

	dataset, err := s.dataRepo.GetDatasetByID(ctx, datasetID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			return "", gorm.ErrRecordNotFound
		}
		return "", err
	}

	if strings.TrimSpace(s.baseDir) == "" {
		return "", fmt.Errorf("storage base dir is required")
	}

	if err := s.ensureDatasetDir(dataset, projectID); err != nil {
		return "", err
	}

	return dataset.WorkspaceDir(s.baseDir, projectID), nil
}

// ensureDatasetDir creates the dataset workspace directory (Dataset.WorkspaceDir)
// when it is missing. A blank baseDir disables directory provisioning.
func (s *dataService) ensureDatasetDir(dataset *types.Dataset, projectID int64) error {
	if strings.TrimSpace(s.baseDir) == "" {
		return nil
	}
	if dataset == nil || dataset.ID == 0 {
		return gorm.ErrRecordNotFound
	}

	dir := dataset.WorkspaceDir(s.baseDir, projectID)
	info, err := os.Stat(dir)
	switch {
	case err == nil && info.IsDir():
		return nil
	case err == nil:
		return fmt.Errorf("dataset path %q already exists and is not a directory", dir)
	case !os.IsNotExist(err):
		return err
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("failed to create dataset directory %q: %w", dir, err)
	}
	return nil
}

// datasetDir resolves the absolute dataset workspace directory
// (Dataset.WorkspaceDir, i.e. the shared dir for shared datasets) for an
// existing dataset and project.
func (s *dataService) datasetDir(ctx context.Context, datasetID int64, projectID int64) (string, error) {
	if datasetID == 0 {
		return "", gorm.ErrRecordNotFound
	}
	if projectID == 0 {
		return "", fmt.Errorf("project id is required")
	}

	dataset, err := s.dataRepo.GetDatasetByID(ctx, datasetID)
	if err != nil {
		return "", err
	}

	baseDir := strings.TrimSpace(s.baseDir)
	if baseDir == "" {
		return "", fmt.Errorf("storage base dir is required")
	}

	absBaseDir, err := utils.ResolveExternalPath(baseDir)
	if err != nil {
		return "", err
	}

	return dataset.WorkspaceDir(absBaseDir, projectID), nil
}

// ListDatasetDirFiles returns the dataset workspace directory path and every
// regular file found under it, recursively. Each entry is flagged with whether
// it already belongs to the dataset (go_file.dataset_id + go_file.path), which
// is what the batch import skips on.
func (s *dataService) ListDatasetDirFiles(ctx context.Context, datasetID int64, projectID int64) (string, []*types.DatasetDirFile, error) {
	return s.listDatasetDirFiles(ctx, datasetID, projectID)
}

// listDatasetDirFiles is the shared implementation of the dir-file listing: it
// walks the whole dataset tree and reports every regular file (directories are
// only descended into, never reported).
func (s *dataService) listDatasetDirFiles(ctx context.Context, datasetID int64, projectID int64) (string, []*types.DatasetDirFile, error) {
	dir, err := s.datasetDir(ctx, datasetID, projectID)
	if err != nil {
		return "", nil, err
	}

	items := make([]*types.DatasetDirFile, 0)
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			// The directory is provisioned lazily; an absent one simply has no files.
			return dir, items, nil
		}
		return "", nil, err
	}
	if !info.IsDir() {
		return "", nil, fmt.Errorf("dataset path %q is not a directory", dir)
	}

	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			// The dataset root is always descended into; directories are never
			// reported themselves.
			return nil
		}
		// Symlinks can point outside the dataset directory; skip them so the
		// importer never registers a path that escaped GetDatasetDir.
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}

		item, err := s.newDatasetDirFile(ctx, datasetID, dir, path, entry)
		if err != nil {
			return err
		}
		items = append(items, item)
		return nil
	})
	if err != nil {
		return "", nil, err
	}

	sort.Slice(items, func(i, j int) bool {
		return items[i].RelativePath < items[j].RelativePath
	})

	return dir, items, nil
}

// newDatasetDirFile builds the listing entry for one file discovered under the
// dataset workspace directory.
func (s *dataService) newDatasetDirFile(ctx context.Context, datasetID int64, datasetDir, path string, entry fs.DirEntry) (*types.DatasetDirFile, error) {
	fileInfo, err := entry.Info()
	if err != nil {
		return nil, err
	}

	relativePath, err := filepath.Rel(datasetDir, path)
	if err != nil {
		relativePath = entry.Name()
	}

	added, err := s.dataRepo.ExistsFileByPathInDataset(ctx, datasetID, path)
	if err != nil {
		return nil, err
	}

	return &types.DatasetDirFile{
		Name:         entry.Name(),
		RelativePath: filepath.ToSlash(relativePath),
		Path:         path,
		Format:       strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."),
		Size:         fileInfo.Size(),
		ModTime:      fileInfo.ModTime().Format(time.RFC3339),
		Added:        added,
	}, nil
}

// ImportDatasetDirFiles registers every file and directory under the dataset
// workspace directory, recursively, as a go_file tree bound to the dataset:
//
//	dataset root (parent_id = 0)
//	├── dir/            (go_file row, is_dir = true)
//	│   └── a.tsv       (go_file.parent_id = dir.id)
//	└── b.tsv
//
// Entries already belonging to the dataset (same go_file.dataset_id +
// go_file.path) are skipped, so re-running the import is
// idempotent; their parent_id / is_dir are still refreshed so rows imported by
// the old flat importer are repaired in place.
func (s *dataService) ImportDatasetDirFiles(ctx context.Context, datasetID int64, projectID int64, role types.Role) (*types.ImportDatasetDirFilesResult, error) {
	dir, err := s.datasetDir(ctx, datasetID, projectID)
	if err != nil {
		return nil, err
	}

	absBaseDir, err := utils.ResolveExternalPath(strings.TrimSpace(s.baseDir))
	if err != nil {
		return nil, err
	}

	if types.NormalizeRole(string(role)) == "" {
		role = types.RoleDefault
	}

	result := &types.ImportDatasetDirFilesResult{}
	// dirIDs maps an absolute directory path to its go_file.id. The dataset root
	// maps to 0, which is therefore the parent of every top-level entry.
	dirIDs := map[string]int64{dir: 0}

	walkErr := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", path, walkErr))
			return nil
		}
		if path == dir {
			return nil
		}
		// Symlinks can point outside the dataset directory; skip them so the
		// importer never registers a path that escaped the dataset dir.
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}

		// WalkDir visits a directory before its children, so the parent row id is
		// already known here.
		parentID := dirIDs[filepath.Dir(path)]

		result.Total++
		fileID, imported, err := s.importDatasetEntry(ctx, absBaseDir, datasetID, path, parentID, entry.IsDir(), role)
		if err != nil {
			result.Failed++
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", filepath.Base(path), err))
			return nil
		}
		if entry.IsDir() {
			dirIDs[path] = fileID
		}
		if imported {
			result.Imported++
		} else {
			result.Skipped++
		}
		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	return result, nil
}

// importDatasetEntry upserts one physical path as a go_file row that belongs to
// the dataset (go_file.dataset_id). It reports the row id and whether this call
// created the dataset membership; an entry already registered for the dataset is
// skipped (imported = false) but its hierarchy fields are synced, so a re-import
// repairs rows imported by the old flat importer.
func (s *dataService) importDatasetEntry(ctx context.Context, absBaseDir string, datasetID int64, path string, parentID int64, isDir bool, role types.Role) (int64, bool, error) {
	resolvedPath, err := utils.SafePathUnderBase(absBaseDir, path)
	if err != nil {
		return 0, false, err
	}

	var format string
	var size int64
	if !isDir {
		info, err := os.Stat(resolvedPath)
		if err != nil {
			return 0, false, err
		}
		format = strings.TrimPrefix(strings.ToLower(filepath.Ext(resolvedPath)), ".")
		size = info.Size()
	}

	// Files registered outside of any assay share the assayID 0 scope. The lookup
	// is scoped to this dataset so a re-import is idempotent and never matches a
	// row owned by another dataset.
	file, err := s.dataRepo.GetFileByPathAndAssayIDAndDatasetID(ctx, resolvedPath, 0, datasetID)
	if err != nil && !stderrs.Is(err, gorm.ErrRecordNotFound) {
		return 0, false, err
	}

	imported := false
	if file == nil {
		// Claim an unbound row with the same path when one exists (rows created
		// before the dataset relation moved onto go_file.dataset_id).
		unbound, lookupErr := s.dataRepo.GetFileByPathAndAssayIDAndDatasetID(ctx, resolvedPath, 0, 0)
		switch {
		case lookupErr == nil:
			if err := s.dataRepo.SetFileDataset(ctx, unbound.ID, datasetID); err != nil {
				return 0, false, err
			}
			file = unbound
			imported = true
		case !stderrs.Is(lookupErr, gorm.ErrRecordNotFound):
			return 0, false, lookupErr
		}
	}

	if file == nil {
		file = &types.File{
			FileName:  filepath.Base(resolvedPath),
			Path:      resolvedPath,
			Format:    format,
			Size:      size,
			Storage:   "LOCAL",
			Role:      role,
			DatasetID: datasetID,
			ParentID:  parentID,
			IsDir:     isDir,
		}
		if err := s.dataRepo.CreateFile(ctx, file); err != nil {
			return 0, false, err
		}
		imported = true
	}

	if file.ParentID != parentID || file.IsDir != isDir {
		if err := s.dataRepo.SetFileParent(ctx, file.ID, parentID, isDir); err != nil {
			return 0, false, err
		}
	}

	return file.ID, imported, nil
}

// ListDatasetFiles returns the files that belong to one dataset
// (go_file.dataset_id). A non-nil parentID restricts the result to the direct
// children of that directory row.
func (s *dataService) ListDatasetFiles(ctx context.Context, datasetID int64, parentID *int64) ([]*types.FileWithDatasetInfo, error) {
	if datasetID == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if _, err := s.dataRepo.GetDatasetByID(ctx, datasetID); err != nil {
		return nil, err
	}
	return s.dataRepo.ListFileByDatasetID(ctx, datasetID, parentID)
}

func (s *dataService) GetDatasetByID(ctx context.Context, id int64) (*types.Dataset, error) {
	dataset, err := s.dataRepo.GetDatasetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return dataset, nil
}

func (s *dataService) UpdateDataset(ctx context.Context, dataset *types.Dataset) error {
	_, err := s.dataRepo.GetDatasetByID(ctx, dataset.ID)
	if err != nil {
		return err
	}
	return s.dataRepo.UpdateDataset(ctx, dataset)
}

func (s *dataService) DeleteDataset(ctx context.Context, id int64) error {
	_, err := s.dataRepo.GetDatasetByID(ctx, id)
	if err != nil {
		return err
	}
	return s.dataRepo.DeleteDatasetWithRelations(ctx, id)
}

func (s *dataService) ListDataset(ctx context.Context) ([]*types.Dataset, error) {
	return s.dataRepo.ListDataset(ctx)
}

func (s *dataService) ListDatasetByProjectID(ctx context.Context, projectID int64) ([]*types.Dataset, error) {
	return s.dataRepo.ListDatasetByProjectID(ctx, projectID)
}

func (s *dataService) PageDatasetByProjectID(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset, projectID int64) (*types.PageResult, error) {
	if pagination == nil {
		pagination = &types.Pagination{}
	}

	items, total, err := s.dataRepo.PageDatasetByProjectID(ctx, pagination, query, projectID)
	if err != nil {
		return nil, err
	}

	return types.NewPageResult(total, pagination, items), nil
}

// PageSharedDataset pages every shared dataset, marking the ones already bound
// to the project so the picker can disable them.
func (s *dataService) PageSharedDataset(ctx context.Context, pagination *types.Pagination, query *types.QueryDataset, projectID int64) (*types.PageResult, error) {
	if pagination == nil {
		pagination = &types.Pagination{}
	}

	items, total, err := s.dataRepo.PageSharedDataset(ctx, pagination, query)
	if err != nil {
		return nil, err
	}

	boundIDs := make(map[int64]struct{})
	if projectID != 0 {
		bound, err := s.dataRepo.ListDatasetByProjectID(ctx, projectID)
		if err != nil {
			return nil, err
		}
		for _, item := range bound {
			if item != nil {
				boundIDs[item.ID] = struct{}{}
			}
		}
	}

	result := make([]*types.SharedDatasetItem, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		_, isBound := boundIDs[item.ID]
		result = append(result, &types.SharedDatasetItem{Dataset: *item, Bound: isBound})
	}

	return types.NewPageResult(total, pagination, result), nil
}

// AddSharedDatasetsToProject binds shared datasets to the project. Datasets that
// are missing or not shared are rejected in Errors; already bound ones are only
// counted in Skipped so repeated calls are idempotent.
func (s *dataService) AddSharedDatasetsToProject(ctx context.Context, projectID int64, datasetIDs []int64) (*types.AddSharedDatasetsResult, error) {
	if projectID == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if len(datasetIDs) == 0 {
		return nil, apperrors.NewValidationError("dataset_ids is required")
	}

	projectExists, err := s.dataRepo.ExistsProjectByID(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if !projectExists {
		return nil, gorm.ErrRecordNotFound
	}

	bound, err := s.dataRepo.ListDatasetByProjectID(ctx, projectID)
	if err != nil {
		return nil, err
	}
	boundIDs := make(map[int64]struct{}, len(bound))
	for _, item := range bound {
		if item != nil {
			boundIDs[item.ID] = struct{}{}
		}
	}

	result := &types.AddSharedDatasetsResult{}
	seen := make(map[int64]struct{}, len(datasetIDs))
	for _, datasetID := range datasetIDs {
		if datasetID == 0 {
			continue
		}
		if _, duplicated := seen[datasetID]; duplicated {
			continue
		}
		seen[datasetID] = struct{}{}

		if _, alreadyBound := boundIDs[datasetID]; alreadyBound {
			result.Skipped++
			continue
		}

		dataset, err := s.dataRepo.GetDatasetByID(ctx, datasetID)
		if err != nil {
			if stderrs.Is(err, gorm.ErrRecordNotFound) {
				result.Errors = append(result.Errors, fmt.Sprintf("dataset %d not found", datasetID))
				continue
			}
			return nil, err
		}
		if !dataset.Shared {
			result.Errors = append(result.Errors, fmt.Sprintf("dataset %d is not shared", datasetID))
			continue
		}

		if err := s.dataRepo.CreateProjectDataset(ctx, &types.ProjectDataset{
			ProjectID: projectID,
			DatasetID: datasetID,
		}); err != nil {
			result.Errors = append(result.Errors, fmt.Sprintf("dataset %d: %v", datasetID, err))
			continue
		}
		result.Added++
	}

	return result, nil
}

func (s *dataService) CreateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error {
	projectExists, err := s.dataRepo.ExistsProjectByID(ctx, projectDataset.ProjectID)
	if err != nil {
		return err
	}
	if !projectExists {
		return gorm.ErrRecordNotFound
	}

	datasetExists, err := s.dataRepo.ExistsDatasetByID(ctx, projectDataset.DatasetID)
	if err != nil {
		return err
	}
	if !datasetExists {
		return gorm.ErrRecordNotFound
	}

	if err := s.dataRepo.CreateProjectDataset(ctx, projectDataset); err != nil {
		return err
	}

	return nil
}

func (s *dataService) GetProjectDatasetByID(ctx context.Context, id int64) (*types.ProjectDataset, error) {
	return s.dataRepo.GetProjectDatasetByID(ctx, id)
}

func (s *dataService) UpdateProjectDataset(ctx context.Context, projectDataset *types.ProjectDataset) error {
	_, err := s.dataRepo.GetProjectDatasetByID(ctx, projectDataset.ID)
	if err != nil {
		return err
	}

	projectExists, err := s.dataRepo.ExistsProjectByID(ctx, projectDataset.ProjectID)
	if err != nil {
		return err
	}
	if !projectExists {
		return gorm.ErrRecordNotFound
	}

	datasetExists, err := s.dataRepo.ExistsDatasetByID(ctx, projectDataset.DatasetID)
	if err != nil {
		return err
	}
	if !datasetExists {
		return gorm.ErrRecordNotFound
	}

	if err := s.dataRepo.UpdateProjectDataset(ctx, projectDataset); err != nil {
		return err
	}

	return nil
}

func (s *dataService) DeleteProjectDataset(ctx context.Context, id int64) error {
	_, err := s.dataRepo.GetProjectDatasetByID(ctx, id)
	if err != nil {
		return err
	}
	return s.dataRepo.DeleteProjectDataset(ctx, id)
}

func (s *dataService) ListProjectDataset(ctx context.Context) ([]*types.ProjectDataset, error) {
	return s.dataRepo.ListProjectDataset(ctx)
}

// ensureFileAssayExists verifies the owning assay of a file. assayID 0 means the
// file is not owned by any assay (dataset-only attachment) and is always valid.
func (s *dataService) ensureFileAssayExists(ctx context.Context, assayID int64) error {
	if assayID == 0 {
		return nil
	}
	exists, err := s.dataRepo.ExistsAssayByID(ctx, assayID)
	if err != nil {
		return err
	}
	if !exists {
		return gorm.ErrRecordNotFound
	}
	return nil
}

func (s *dataService) CreateFile(ctx context.Context, file *types.File) error {
	if err := s.ensureFileAssayExists(ctx, file.AssayID); err != nil {
		return err
	}
	if strings.TrimSpace(file.Path) == "" {
		return apperrors.NewValidationError("path is required")
	}

	// A path may only be registered once per assay scope. Two rows for the same
	// (path, assay_id) would make the assay own the same file twice and the
	// analysis input resolver would pick one of them at random.
	_, err := s.dataRepo.GetFileByPathAndAssayID(ctx, file.Path, file.AssayID)
	if err == nil {
		return apperrors.NewConflictError("file already registered for this assay: " + file.Path)
	}
	if !stderrs.Is(err, gorm.ErrRecordNotFound) {
		return err
	}

	return s.dataRepo.CreateFile(ctx, file)
}

func (s *dataService) GetFileByID(ctx context.Context, id int64) (*types.File, error) {
	return s.dataRepo.GetFileByID(ctx, id)
}

func (s *dataService) UpdateFile(ctx context.Context, file *types.File) error {
	_, err := s.dataRepo.GetFileByID(ctx, file.ID)
	if err != nil {
		return err
	}
	if err := s.ensureFileAssayExists(ctx, file.AssayID); err != nil {
		return err
	}
	return s.dataRepo.UpdateFile(ctx, file)
}

func (s *dataService) DeleteFile(ctx context.Context, id int64) error {
	_, err := s.dataRepo.GetFileByID(ctx, id)
	if err != nil {
		return err
	}
	return s.dataRepo.DeleteFileWithRelations(ctx, id)
}

func (s *dataService) ListFile(ctx context.Context) ([]*types.File, error) {
	return s.dataRepo.ListFile(ctx)
}

func (s *dataService) ListFileByProjectID(ctx context.Context, projectID int64, roles []types.Role) ([]*types.FileWithDatasetInfo, error) {
	return s.dataRepo.ListFileByProjectID(ctx, projectID, roles)
}

func (s *dataService) ListFileByProjectIDViaAnalysisNode(ctx context.Context, projectID int64) ([]*types.FileWithDatasetInfo, error) {
	return s.dataRepo.ListFileByProjectIDViaAnalysisNode(ctx, projectID)
}

func (s *dataService) ListFileByAssayID(ctx context.Context, assayID int64) ([]*types.File, error) {
	return s.dataRepo.ListFileByAssayID(ctx, assayID)
}

func (s *dataService) ListFileByAssayIDAndRole(ctx context.Context, assayID int64, roles []types.Role) ([]*types.File, error) {
	return s.dataRepo.ListFileByAssayIDAndRole(ctx, assayID, roles)
}

func (s *dataService) ListFileByAnalysisNodeID(ctx context.Context, analysisNodeID int64) ([]*types.File, error) {
	return s.dataRepo.ListFileByAnalysisNodeID(ctx, analysisNodeID)
}

func (s *dataService) ListFileByProjectIDGroupByRole(ctx context.Context, projectID int64) ([]*types.FileByProjectRoleGroup, error) {
	items, err := s.dataRepo.ListFileByProjectID(ctx, projectID, nil)
	if err != nil {
		return nil, err
	}

	groups := make([]*types.FileByProjectRoleGroup, 0)
	groupIndex := make(map[types.Role]int)
	for _, item := range items {
		idx, ok := groupIndex[item.Role]
		if !ok {
			idx = len(groups)
			groupIndex[item.Role] = idx
			groups = append(groups, &types.FileByProjectRoleGroup{
				Role:  item.Role,
				Items: make([]*types.FileWithDatasetInfo, 0),
			})
		}
		groups[idx].Items = append(groups[idx].Items, item)
	}

	return groups, nil
}

func (s *dataService) AddFileToDataset(ctx context.Context, req *types.AddFileToDatasetRequest) (*types.AddFileToDatasetResponse, error) {
	if req == nil {
		return nil, fmt.Errorf("request is required")
	}

	dataset, err := s.dataRepo.GetDatasetByID(ctx, req.DatasetID)
	if err != nil {
		return nil, err
	}
	if dataset == nil {
		return nil, gorm.ErrRecordNotFound
	}

	baseDir := strings.TrimSpace(s.baseDir)
	if baseDir == "" {
		return nil, fmt.Errorf("storage base dir is required")
	}
	if req.ProjectID == 0 {
		return nil, fmt.Errorf("project id is required")
	}

	absBaseDir, err := utils.ResolveExternalPath(baseDir)
	if err != nil {
		return nil, err
	}

	relativePath := strings.TrimSpace(req.Path)
	if relativePath == "" {
		return nil, fmt.Errorf("path is required")
	}
	source := strings.TrimSpace(req.Source)
	var candidatePath string
	if source == "data" {
		candidatePath = filepath.Join(absBaseDir, source, strconv.FormatInt(req.ProjectID, 10), strings.TrimLeft(relativePath, string(filepath.Separator)))
	} else if source == "analysis" {
		candidatePath = relativePath
	} else {
		return nil, fmt.Errorf("invalid source: %s", source)
	}

	resolvedPath, err := utils.SafePathUnderBase(absBaseDir, candidatePath)
	if err != nil {
		return nil, err
	}
	var size int64 = 0
	if !req.IsPrefix {
		info, err := os.Stat(resolvedPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, gorm.ErrRecordNotFound
			}
			return nil, err
		}
		if info.IsDir() {
			// A folder path is allowed: register the directory itself (a whole
			// folder can be added to the dataset). Directories keep no byte size
			// and are never copied.
			size = 0
		} else {
			size = info.Size()
			// If copy is requested, copy file to analysis_result dir with timestamp prefix
			if req.IsCopy {
				destDir := dataset.WorkspaceDir(absBaseDir, req.ProjectID)
				if err := os.MkdirAll(destDir, 0755); err != nil {
					return nil, fmt.Errorf("failed to create destination directory: %w", err)
				}

				origName := strings.TrimSpace(req.FileName)
				if origName == "" {
					origName = filepath.Base(resolvedPath)
				}
				timestamp := time.Now().Format("20060102150405")
				destName := timestamp + "_" + origName
				destPath := filepath.Join(destDir, destName)

				if err := copyFile(resolvedPath, destPath); err != nil {
					return nil, fmt.Errorf("failed to copy file: %w", err)
				}
				// Refresh stat on the new file
				info, err = os.Stat(destPath)
				if err != nil {
					return nil, err
				}
				resolvedPath = destPath
			}
		}
	}

	role := types.NormalizeRole(string(req.Role))
	if role == "" {
		role = types.RoleDefault
	}

	// Files are assay-private: a path registered outside of any assay (assayID 0)
	// is a distinct row from an assay-owned one, so the lookup is assay-scoped.
	// It is also dataset-scoped: a file lives in at most one dataset
	// (go_file.dataset_id), so a row owned by another dataset is never reused.
	file, err := s.dataRepo.GetFileByPathAndAssayIDAndDatasetID(ctx, resolvedPath, 0, req.DatasetID)
	if err != nil && !stderrs.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if file == nil {
		// Claim an unbound row with the same path when one exists.
		unbound, lookupErr := s.dataRepo.GetFileByPathAndAssayIDAndDatasetID(ctx, resolvedPath, 0, 0)
		switch {
		case lookupErr == nil:
			file = unbound
		case !stderrs.Is(lookupErr, gorm.ErrRecordNotFound):
			return nil, lookupErr
		}
	}

	// Use custom file name if provided, otherwise derive from path
	displayName := strings.TrimSpace(req.FileName)
	if displayName == "" {
		displayName = filepath.Base(resolvedPath)
	}

	response := &types.AddFileToDatasetResponse{}
	err = s.dataRepo.WithTransaction(ctx, func(tx interfaces.DataRepository) error {
		if file == nil {
			file = &types.File{
				FileName:       displayName,
				Path:           resolvedPath,
				AnalysisNodeID: req.AnalysisNodeID,
				Format:         strings.TrimPrefix(strings.ToLower(filepath.Ext(resolvedPath)), "."),
				Size:           size,
				Storage:        "LOCAL",
				Role:           role,
				DatasetID:      req.DatasetID,
				ParentID:       req.ParentID,
			}
			if err := tx.CreateFile(ctx, file); err != nil {
				return err
			}
		} else {
			if file.DatasetID == 0 {
				if err := tx.SetFileDataset(ctx, file.ID, req.DatasetID); err != nil {
					return err
				}
				file.DatasetID = req.DatasetID
			}
			if file.Role != role {
				// Role now lives on the file (go_file.role): keep it in sync when the same
				// file is added under a different role.
				file.Role = role
				if err := tx.UpdateFile(ctx, file); err != nil {
					return err
				}
			}
		}

		response.File = file
		return nil
	})
	if err != nil {
		return nil, err
	}

	return response, nil
}

// UploadFileToDataset stores an uploaded file into the dataset's own workspace
// directory (utils.GetDatasetDir) and registers it as a dataset file with the
// given role. When parentID is non-zero the file is written inside that
// directory row (so the browser shows it in the folder the user opened).
// It reuses AddFileToDataset with source "analysis" so the File bookkeeping and
// path-safety checks stay in one place.
//
// src is consumed once; the caller owns its lifetime.
func (s *dataService) UploadFileToDataset(
	ctx context.Context,
	datasetID int64,
	projectID int64,
	parentID int64,
	role types.Role,
	fileName string,
	src io.Reader,
) (*types.AddFileToDatasetResponse, error) {
	if datasetID == 0 {
		return nil, gorm.ErrRecordNotFound
	}

	if projectID == 0 {
		return nil, fmt.Errorf("project id is required")
	}

	dataset, err := s.dataRepo.GetDatasetByID(ctx, datasetID)
	if err != nil {
		return nil, err
	}
	if dataset == nil {
		return nil, gorm.ErrRecordNotFound
	}

	baseDir := strings.TrimSpace(s.baseDir)
	if baseDir == "" {
		return nil, fmt.Errorf("storage base dir is required")
	}
	absBaseDir, err := utils.ResolveExternalPath(baseDir)
	if err != nil {
		return nil, err
	}

	// Keep the uploaded file inside the dataset workspace directory (or inside
	// the opened folder when parentID is set).
	destDir, err := s.datasetEntryDir(ctx, datasetID, dataset.WorkspaceDir(absBaseDir, projectID), parentID)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create dataset directory: %w", err)
	}

	origName := filepath.Base(strings.TrimSpace(fileName))
	if origName == "" || origName == "." || origName == string(filepath.Separator) {
		origName = "upload"
	}
	destPath := filepath.Join(destDir, time.Now().Format("20060102150405")+"_"+origName)

	dst, err := os.Create(destPath)
	if err != nil {
		return nil, fmt.Errorf("failed to create upload file: %w", err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		_ = os.Remove(destPath)
		return nil, fmt.Errorf("failed to write upload file: %w", err)
	}
	if err := dst.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize upload file: %w", err)
	}

	return s.AddFileToDataset(ctx, &types.AddFileToDatasetRequest{
		DatasetID: datasetID,
		ProjectID: projectID,
		Path:      destPath,
		ParentID:  parentID,
		Role:      role,
		FileName:  origName,
		Source:    "analysis",
	})
}

// datasetEntryDir resolves the physical directory a new entry belongs to: the
// dataset workspace directory itself for parentID 0, otherwise the parent
// directory row's own path. The parent must be a directory row of the dataset.
func (s *dataService) datasetEntryDir(ctx context.Context, datasetID int64, datasetDir string, parentID int64) (string, error) {
	if parentID == 0 {
		return datasetDir, nil
	}

	parent, err := s.dataRepo.GetFileByID(ctx, parentID)
	if err != nil {
		return "", err
	}
	if !parent.IsDir {
		return "", apperrors.NewValidationError("parent_id is not a directory")
	}
	if _, err := utils.SafePathUnderBase(datasetDir, parent.Path); err != nil {
		return "", apperrors.NewValidationError("parent_id is outside the dataset directory")
	}
	bound, err := s.dataRepo.ExistsFileByPathInDataset(ctx, datasetID, parent.Path)
	if err != nil {
		return "", err
	}
	if !bound {
		return "", apperrors.NewValidationError("parent_id is not part of this dataset")
	}
	return parent.Path, nil
}

// CreateDatasetDir creates one directory inside the dataset workspace directory
// (parentID 0 = dataset root), creates it on disk and registers it as a go_file
// row with IsDir = true bound to the dataset, so the file browser shows it as a
// folder that can be opened and uploaded into.
func (s *dataService) CreateDatasetDir(ctx context.Context, datasetID int64, projectID int64, parentID int64, name string) (*types.File, error) {
	dir, err := s.datasetDir(ctx, datasetID, projectID)
	if err != nil {
		return nil, err
	}

	rawName := strings.TrimSpace(name)
	cleanName, err := utils.SafeFileName(rawName)
	if err != nil || cleanName != rawName {
		return nil, apperrors.NewValidationError("invalid folder name")
	}

	parentDir, err := s.datasetEntryDir(ctx, datasetID, dir, parentID)
	if err != nil {
		return nil, err
	}

	destPath := filepath.Join(parentDir, cleanName)
	info, statErr := os.Stat(destPath)
	switch {
	case statErr == nil && !info.IsDir():
		return nil, apperrors.NewConflictError("a file with the same name already exists")
	case statErr != nil && !os.IsNotExist(statErr):
		return nil, statErr
	case os.IsNotExist(statErr):
		if err := os.MkdirAll(destPath, 0o755); err != nil {
			return nil, fmt.Errorf("failed to create folder %q: %w", destPath, err)
		}
	}

	file := &types.File{
		FileName:  cleanName,
		Path:      destPath,
		Storage:   "LOCAL",
		Role:      types.RoleDefault,
		DatasetID: datasetID,
		ParentID:  parentID,
		IsDir:     true,
	}
	err = s.dataRepo.WithTransaction(ctx, func(tx interfaces.DataRepository) error {
		existing, err := tx.GetFileByPathAndAssayIDAndDatasetID(ctx, destPath, 0, datasetID)
		if err != nil && !stderrs.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if existing != nil {
			return apperrors.NewConflictError("folder already exists")
		}

		unbound, err := tx.GetFileByPathAndAssayIDAndDatasetID(ctx, destPath, 0, 0)
		if err != nil && !stderrs.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if unbound != nil {
			if err := tx.SetFileDataset(ctx, unbound.ID, datasetID); err != nil {
				return err
			}
			if err := tx.SetFileParent(ctx, unbound.ID, parentID, true); err != nil {
				return err
			}
			unbound.DatasetID = datasetID
			unbound.ParentID = parentID
			unbound.IsDir = true
			file = unbound
			return nil
		}

		if err := tx.CreateFile(ctx, file); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	return file, nil
}

func (s *dataService) CreateAssay(ctx context.Context, assay *types.Assay) error {
	assay.SampleName = strings.TrimSpace(assay.SampleName)
	if assay.SampleName == "" {
		return apperrors.NewValidationError("sample_name is required")
	}

	return s.dataRepo.CreateAssay(ctx, assay)
}

func (s *dataService) GetAssayByID(ctx context.Context, id int64) (*types.Assay, error) {
	return s.dataRepo.GetAssayByID(ctx, id)
}

func (s *dataService) UpdateAssay(ctx context.Context, assay *types.Assay) error {
	if _, err := s.dataRepo.GetAssayByID(ctx, assay.ID); err != nil {
		return err
	}

	assay.SampleName = strings.TrimSpace(assay.SampleName)
	if assay.SampleName == "" {
		return apperrors.NewValidationError("sample_name is required")
	}

	return s.dataRepo.UpdateAssay(ctx, assay)
}

func (s *dataService) DeleteAssay(ctx context.Context, id int64) error {
	_, err := s.dataRepo.GetAssayByID(ctx, id)
	if err != nil {
		return err
	}
	return s.dataRepo.DeleteAssayWithRelations(ctx, id)
}

func (s *dataService) ListAssay(ctx context.Context) ([]*types.Assay, error) {
	return s.dataRepo.ListAssay(ctx)
}

func (s *dataService) PageAssayByProjectID(ctx context.Context, pagination *types.Pagination, projectID int64) (*types.PageResult, error) {
	if pagination == nil {
		pagination = &types.Pagination{}
	}

	items, total, err := s.dataRepo.PageAssayByProjectID(ctx, pagination, projectID)
	if err != nil {
		return nil, err
	}

	return types.NewPageResult(total, pagination, items), nil
}

func (s *dataService) ListAssayByProjectID(ctx context.Context, projectID int64, roles []types.Role) ([]*types.AssayWithDatasetInfo, error) {
	return s.dataRepo.ListAssayByProjectID(ctx, projectID, roles)
}

func (s *dataService) CreateDatasetAssay(ctx context.Context, datasetAssay *types.DatasetAssay) error {
	datasetExists, err := s.dataRepo.ExistsDatasetByID(ctx, datasetAssay.DatasetID)
	if err != nil {
		return err
	}
	if !datasetExists {
		return gorm.ErrRecordNotFound
	}

	assay, err := s.dataRepo.GetAssayByID(ctx, datasetAssay.AssayID)
	if err != nil {
		return err
	}

	// sample_name (+ role) is only unique inside a dataset, so binding is where a
	// duplicate within the same dataset is rejected (the DB index is not unique).
	if err := s.ensureAssayNameUniqueInDataset(ctx, datasetAssay.DatasetID, assay.SampleName, assay.Role, 0); err != nil {
		return err
	}

	return s.dataRepo.CreateDatasetAssay(ctx, datasetAssay)
}

// ensureAssayNameUniqueInDataset enforces that sample_name + role is unique
// inside one dataset (excluding excludeAssayID). The same name may exist in
// other datasets.
func (s *dataService) ensureAssayNameUniqueInDataset(ctx context.Context, datasetID int64, sampleName string, role types.Role, excludeAssayID int64) error {
	exists, err := s.dataRepo.ExistsAssayNameInDataset(ctx, datasetID, sampleName, role, excludeAssayID)
	if err != nil {
		return err
	}
	if exists {
		return apperrors.NewConflictError("sample_name already exists in this dataset: " + sampleName)
	}
	return nil
}

func (s *dataService) GetDatasetAssayByID(ctx context.Context, id int64) (*types.DatasetAssay, error) {
	return s.dataRepo.GetDatasetAssayByID(ctx, id)
}

func (s *dataService) GetDatasetAssayByAssayID(ctx context.Context, assayID int64) (*types.DatasetAssay, error) {
	return s.dataRepo.GetDatasetAssayByAssayID(ctx, assayID)
}

func (s *dataService) UpdateDatasetAssay(ctx context.Context, datasetAssay *types.DatasetAssay) error {
	_, err := s.dataRepo.GetDatasetAssayByID(ctx, datasetAssay.ID)
	if err != nil {
		return err
	}

	datasetExists, err := s.dataRepo.ExistsDatasetByID(ctx, datasetAssay.DatasetID)
	if err != nil {
		return err
	}
	if !datasetExists {
		return gorm.ErrRecordNotFound
	}

	assay, err := s.dataRepo.GetAssayByID(ctx, datasetAssay.AssayID)
	if err != nil {
		return err
	}

	if err := s.ensureAssayNameUniqueInDataset(ctx, datasetAssay.DatasetID, assay.SampleName, assay.Role, assay.ID); err != nil {
		return err
	}

	return s.dataRepo.UpdateDatasetAssay(ctx, datasetAssay)
}

func (s *dataService) DeleteDatasetAssay(ctx context.Context, id int64) error {
	_, err := s.dataRepo.GetDatasetAssayByID(ctx, id)
	if err != nil {
		return err
	}
	return s.dataRepo.DeleteDatasetAssay(ctx, id)
}

func (s *dataService) ListDatasetAssay(ctx context.Context) ([]*types.DatasetAssay, error) {
	return s.dataRepo.ListDatasetAssay(ctx)
}

// importAssayColumns maps a TSV column name to the Assay field it fills. Note
// that sample_name + assay_role is the assay's natural key inside a dataset.
// assay_desc is optional; omitting the column leaves Assay.Description as-is.
var importAssayColumns = map[string]func(*types.Assay, string){
	"sample_name": func(a *types.Assay, v string) { a.SampleName = v },
	"assay_type":  func(a *types.Assay, v string) { a.AssayType = v },
	"assay_role":  func(a *types.Assay, v string) { a.Role = types.NormalizeRole(v) },
	"platform":    func(a *types.Assay, v string) { a.Platform = v },
	"library_id":  func(a *types.Assay, v string) { a.LibraryID = v },
	"metadata":    func(a *types.Assay, v string) { a.Metadata = v },
	"assay_desc":  func(a *types.Assay, v string) { a.Description = v },
}

// importIgnoredColumns lists TSV columns that used to configure the removed
// Sample entity. They are neither Assay fields nor files, so they are skipped
// instead of silently becoming file columns.
var importIgnoredColumns = map[string]struct{}{
	"sample_desc": {},
	"tissue":      {},
	"cell_type":   {},
}

// ImportAssayTSV imports a TSV table into one dataset, upserting the whole
// Assay -> File tree per row:
//
//	dataset + sample_name + assay_role -> Assay (create+bind, or update)
//	assay_id + <file column>           -> File  (create, or update; FileKey = column)
//
// The header names the columns; columns not mapped to an Assay field are File
// columns, so new file keys need no code change. The run is transactional: any
// invalid row rolls the whole import back.
func (s *dataService) ImportAssayTSV(ctx context.Context, req *types.ImportAssayTSVRequest) (*types.ImportAssayTSVResult, error) {
	if req == nil {
		return nil, apperrors.NewValidationError("request is required")
	}
	if req.DatasetID == 0 {
		return nil, apperrors.NewValidationError("dataset_id is required")
	}
	if strings.TrimSpace(req.Content) == "" {
		return nil, apperrors.NewValidationError("content is required")
	}

	importDataset, err := s.dataRepo.GetDatasetByID(ctx, req.DatasetID)
	if err != nil {
		return nil, err
	}

	header, rows := parseTSV(req.Content)
	if len(header) == 0 {
		return nil, apperrors.NewValidationError("tsv header is empty")
	}

	colIndex := make(map[string]int, len(header))
	for i, name := range header {
		if name = strings.TrimSpace(name); name != "" {
			colIndex[name] = i
		}
	}
	for _, required := range []string{"sample_name"} {
		if _, ok := colIndex[required]; !ok {
			return nil, apperrors.NewValidationError("tsv is missing required column: " + required)
		}
	}

	// Every column that is not an Assay field is a File column
	// whose key is the column name (kept in header order for stable results).
	fileColumns := make([]string, 0, len(header))
	for _, name := range header {
		name = strings.TrimSpace(name)
		if name == "" || isImportEntityColumn(name) {
			continue
		}
		fileColumns = append(fileColumns, name)
	}

	// Organize the dataset workspace so imported files have a home even though
	// the TSV paths themselves are referenced in place (not copied).
	if req.ProjectID != 0 && strings.TrimSpace(s.baseDir) != "" && importDataset != nil {
		if absBaseDir, err := utils.ResolveExternalPath(s.baseDir); err == nil && absBaseDir != "" {
			if err := os.MkdirAll(importDataset.WorkspaceDir(absBaseDir, req.ProjectID), 0755); err != nil {
				return nil, fmt.Errorf("failed to create dataset directory: %w", err)
			}
		}
	}

	result := &types.ImportAssayTSVResult{}
	err = s.dataRepo.WithTransaction(ctx, func(tx interfaces.DataRepository) error {
		for i, fields := range rows {
			row := importRowMap(colIndex, fields)
			sampleName := strings.TrimSpace(row["sample_name"])
			if sampleName == "" {
				return apperrors.NewValidationError(
					fmt.Sprintf("tsv row %d: sample_name is required", i+2))
			}

			assay, err := upsertImportAssay(ctx, tx, req.DatasetID, sampleName, row["assay_role"], row, result)
			if err != nil {
				return err
			}
			for _, fileKey := range fileColumns {
				if err := upsertImportFile(ctx, tx, assay.ID, fileKey, strings.TrimSpace(row[fileKey]), result); err != nil {
					return err
				}
			}
			result.Rows++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// isImportEntityColumn reports whether a TSV column is consumed by the Assay
// setter map (and is therefore not a File column). Legacy Sample columns are
// treated the same way so they never turn into files.
func isImportEntityColumn(name string) bool {
	if _, ok := importAssayColumns[name]; ok {
		return true
	}
	if _, ok := importIgnoredColumns[name]; ok {
		return true
	}
	return false
}

// parseTSV splits TSV text into its header and data rows. CRLF is normalised to
// LF and blank lines are ignored; the separator stays a tab so values containing
// spaces survive.
func parseTSV(content string) (header []string, rows [][]string) {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if header == nil {
			header = fields
			continue
		}
		rows = append(rows, fields)
	}
	return header, rows
}

// importRowMap projects one data row onto the header column names, padding
// missing trailing cells with empty strings.
func importRowMap(colIndex map[string]int, fields []string) map[string]string {
	row := make(map[string]string, len(colIndex))
	for name, idx := range colIndex {
		if idx < len(fields) {
			row[name] = fields[idx]
		} else {
			row[name] = ""
		}
	}
	return row
}

// applyImportColumns applies every column present in row onto the entity via the
// setter map, so importing another field is just adding it to that map.
func applyImportColumns[T any](entity *T, row map[string]string, setters map[string]func(*T, string)) {
	for column, set := range setters {
		if value, ok := row[column]; ok {
			set(entity, strings.TrimSpace(value))
		}
	}
}

// upsertImportAssay resolves an assay by dataset + sample_name + role, creating
// it (plus its go_dataset_assay binding) when missing and updating it otherwise.
func upsertImportAssay(ctx context.Context, repo interfaces.DataRepository, datasetID int64, sampleName string, rawRole string, row map[string]string, result *types.ImportAssayTSVResult) (*types.Assay, error) {
	role := types.NormalizeRole(rawRole)
	if role == "" {
		role = types.RoleDefault
	}
	assay, err := repo.GetAssayByNameAndDatasetID(ctx, datasetID, sampleName, role)
	switch {
	case err == nil:
		applyImportColumns(assay, row, importAssayColumns)
		assay.SampleName = sampleName
		assay.Role = role
		if err := repo.UpdateAssay(ctx, assay); err != nil {
			return nil, err
		}
		result.AssaysUpdated++
		return assay, nil
	case stderrs.Is(err, gorm.ErrRecordNotFound):
		// sample_name + role is unique inside a dataset, so another assay in the
		// same dataset cannot already hold it.
		exists, err := repo.ExistsAssayNameInDataset(ctx, datasetID, sampleName, role, 0)
		if err != nil {
			return nil, err
		}
		if exists {
			return nil, apperrors.NewConflictError(
				fmt.Sprintf("sample_name already exists in dataset %d: %s", datasetID, sampleName))
		}

		assay = &types.Assay{}
		applyImportColumns(assay, row, importAssayColumns)
		assay.SampleName = sampleName
		assay.Role = role
		if err := repo.CreateAssay(ctx, assay); err != nil {
			return nil, err
		}
		if err := repo.CreateDatasetAssay(ctx, &types.DatasetAssay{
			DatasetID: datasetID,
			AssayID:   assay.ID,
		}); err != nil {
			return nil, err
		}
		result.AssaysCreated++
		return assay, nil
	default:
		return nil, err
	}
}

// upsertImportFile resolves a file by assay + fileKey (the TSV column name),
// creating it when missing and re-pointing it when the path changed. The stored
// path is the value from the TSV (referenced in place, not copied); file_name and
// format are derived from it so the file table stays self-describing.
func upsertImportFile(ctx context.Context, repo interfaces.DataRepository, assayID int64, fileKey, path string, result *types.ImportAssayTSVResult) error {
	if path == "" {
		return nil
	}

	file, err := repo.GetFileByAssayIDAndFileKey(ctx, assayID, fileKey)
	switch {
	case err == nil:
		file.Path = path
		file.FileName = filepath.Base(path)
		file.Format = strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		if err := repo.UpdateFile(ctx, file); err != nil {
			return err
		}
		result.FilesUpdated++
		return nil
	case stderrs.Is(err, gorm.ErrRecordNotFound):
		file = &types.File{
			FileName: filepath.Base(path),
			Path:     path,
			Format:   strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."),
			AssayID:  assayID,
			FileKey:  fileKey,
			Storage:  "LOCAL",
		}
		if err := repo.CreateFile(ctx, file); err != nil {
			return err
		}
		result.FilesCreated++
		return nil
	default:
		return err
	}
}

// copyFile copies src to dst, preserving permissions but not timestamps.
func copyFile(src, dst string) error {
	srcFile, err := os.Open(src)
	if err != nil {
		return err
	}
	defer srcFile.Close()

	srcInfo, err := srcFile.Stat()
	if err != nil {
		return err
	}

	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, srcInfo.Mode())
	if err != nil {
		return err
	}
	defer dstFile.Close()

	if _, err := io.Copy(dstFile, srcFile); err != nil {
		return err
	}
	return nil
}
