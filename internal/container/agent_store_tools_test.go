package container

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	appservice "github.com/biox-dev/gobrave/internal/application/service"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	git "github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"gorm.io/datatypes"
)

// fakeStoreService 是 storeTools 测试用的最小 StoreService 实现。
// 内嵌 interfaces.StoreService 后只需实现被用到的方法。
type fakeStoreService struct {
	interfaces.StoreService

	pageResult *types.PageResult
	pageErr    error
	gotUserID  int64
	gotQuery   *types.StorePageQuery

	stores     map[int64]*types.Store
	listStores []*types.Store
}

func (f *fakeStoreService) ListStore(_ context.Context) ([]*types.Store, error) {
	return f.listStores, nil
}

func (f *fakeStoreService) PageStore(_ context.Context, userID int64, _ *types.Pagination, query *types.StorePageQuery) (*types.PageResult, error) {
	f.gotUserID = userID
	f.gotQuery = query
	if f.pageErr != nil {
		return nil, f.pageErr
	}
	return f.pageResult, nil
}

func (f *fakeStoreService) GetStoreByID(_ context.Context, id int64) (*types.Store, error) {
	if f.stores == nil {
		return nil, errFakeNotFound
	}
	item, ok := f.stores[id]
	if !ok {
		return nil, errFakeNotFound
	}
	cloned := *item
	return &cloned, nil
}

func (f *fakeStoreService) GetStoreByStoreID(_ context.Context, storeID string) (*types.Store, error) {
	for _, item := range f.stores {
		if item != nil && item.StoreID == storeID {
			cloned := *item
			return &cloned, nil
		}
	}
	return nil, errFakeNotFound
}

// fakeDownloadStoreRepository 是仓储层最小 fake：供真实 storeService 在工具层测试中使用。
type fakeDownloadStoreRepository struct {
	interfaces.StoreRepository
	stores map[int64]*types.Store
}

func (f *fakeDownloadStoreRepository) CreateStore(_ context.Context, item *types.Store) error {
	if item.ID == 0 {
		item.ID = 77
	}
	return nil
}

func (f *fakeDownloadStoreRepository) GetStoreByID(_ context.Context, id int64) (*types.Store, error) {
	if f.stores == nil {
		return nil, errFakeNotFound
	}
	item, ok := f.stores[id]
	if !ok {
		return nil, errFakeNotFound
	}
	cloned := *item
	return &cloned, nil
}

func (f *fakeDownloadStoreRepository) UpdateStore(_ context.Context, item *types.Store) error {
	if f.stores == nil {
		f.stores = make(map[int64]*types.Store)
	}
	cloned := *item
	f.stores[item.ID] = &cloned
	return nil
}

func newStoreToolsForTest(storeSvc interfaces.StoreService) *storeTools {
	return newStoreTools(storeSvc, nil, nil, nil, &config.Config{
		Storage: &config.StorageConfig{BaseDir: "/data"},
	})
}

func TestStoreToolsPageStoreMapsItems(t *testing.T) {
	svc := &fakeStoreService{pageResult: types.NewPageResult(1, &types.Pagination{Page: 1, PageSize: 20}, []*types.StoreDTO{
		{
			Store: types.Store{
				ID:        11,
				StoreID:   "abc",
				StoreType: "workflow",
				Name:      "qc",
				Origin:    "local",
				Category:  "qc",
				Tags:      datatypes.JSON([]byte(`["a","b"]`)),
			},
			Installed:   true,
			InstalledID: "5",
		},
	})}

	out, err := newStoreToolsForTest(svc).PageStore(context.Background(), 9, runtimecontext.StorePageInput{
		StoreType: " WORKFLOW ",
		Keywords:  "  qc ",
	})
	if err != nil {
		t.Fatalf("page store: %v", err)
	}
	if svc.gotUserID != 9 {
		t.Fatalf("user id = %d, want 9", svc.gotUserID)
	}
	if svc.gotQuery == nil || svc.gotQuery.StoreType != "workflow" || svc.gotQuery.Keywords != "qc" {
		t.Fatalf("query = %+v", svc.gotQuery)
	}
	if out.Total != 1 || len(out.Stores) != 1 {
		t.Fatalf("output = %+v", out)
	}
	item := out.Stores[0]
	if item.StoreID != 11 || item.StorePath != "/data/store/abc" || !item.Installed || item.InstalledID != "5" {
		t.Fatalf("item = %+v", item)
	}
	if len(item.Tags) != 2 || item.Tags[0] != "a" || item.Tags[1] != "b" {
		t.Fatalf("tags = %+v", item.Tags)
	}
}

func TestStoreToolsPageStoreRejectsUnknownType(t *testing.T) {
	svc := &fakeStoreService{}
	if _, err := newStoreToolsForTest(svc).PageStore(context.Background(), 9, runtimecontext.StorePageInput{StoreType: "docker"}); err == nil {
		t.Fatalf("expected store_type validation error")
	}
}

func TestStoreToolsPageStoreRequiresUser(t *testing.T) {
	svc := &fakeStoreService{}
	if _, err := newStoreToolsForTest(svc).PageStore(context.Background(), 0, runtimecontext.StorePageInput{StoreType: "script"}); err == nil {
		t.Fatalf("expected user_id required error")
	}
}

// TestStoreToolsPageStoreFillsDescription 校验 page_store 的 description 口径：
// 从 store 裸仓库 HEAD 的 workflow.json / script.json 读取，与 handler.PageStore 一致。
func TestStoreToolsPageStoreFillsDescription(t *testing.T) {
	baseDir := t.TempDir()
	storePath := utils.GetWorkflowOrScriptStoreDir(baseDir, "wf-desc")

	src := t.TempDir()
	repo, err := utils.EnsureGitRepo(src)
	if err != nil {
		t.Fatalf("utils.EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, exportcodec.WorkflowJSONFileName),
		[]byte(`{"version":"v1","workflow_id":"wf-1","workflow":{"name":"wf","description":"仓库里的工作流描述"}}`), 0o644); err != nil {
		t.Fatalf("write workflow.json: %v", err)
	}
	if _, err := utils.CommitAll(repo, "test", utils.GitIdentity{Name: "test", Email: "test@example.com"}); err != nil {
		t.Fatalf("utils.CommitAll: %v", err)
	}
	if _, err := utils.EnsureBareGitRepo(storePath); err != nil {
		t.Fatalf("utils.EnsureBareGitRepo: %v", err)
	}
	if _, err := utils.PushDirToRepo(context.Background(), src, storePath); err != nil {
		t.Fatalf("utils.PushDirToRepo: %v", err)
	}

	svc := &fakeStoreService{pageResult: types.NewPageResult(1, &types.Pagination{Page: 1, PageSize: 20}, []*types.StoreDTO{
		{Store: types.Store{ID: 11, StoreID: "wf-desc", StoreType: "workflow", Name: "wf"}},
	})}
	tools := newStoreTools(svc, nil, nil, nil, &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}})

	out, err := tools.PageStore(context.Background(), 9, runtimecontext.StorePageInput{StoreType: "workflow"})
	if err != nil {
		t.Fatalf("page store: %v", err)
	}
	if len(out.Stores) != 1 || out.Stores[0].Description != "仓库里的工作流描述" {
		t.Fatalf("stores = %+v", out.Stores)
	}
}

func TestDecodeStoreTagsFallsBackToSprint(t *testing.T) {
	tags := decodeStoreTags(datatypes.JSON([]byte(`["a",1]`)))
	if len(tags) != 2 || tags[0] != "a" || tags[1] != "1" {
		t.Fatalf("tags = %+v", tags)
	}
	if got := decodeStoreTags(nil); got != nil {
		t.Fatalf("nil tags = %+v", got)
	}
}

// newRemoteStoreBareRepoForTest 建一个空的裸仓库目录作为远程仓库（本地路径是合法 git 地址）。
func newRemoteStoreBareRepoForTest(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "remote.git")
	if _, err := utils.EnsureBareGitRepo(dir); err != nil {
		t.Fatalf("utils.EnsureBareGitRepo(remote): %v", err)
	}
	return dir
}

func TestStoreToolsPublishStoreRemoteAddsRemoteAndPushes(t *testing.T) {
	baseDir := t.TempDir()
	store := &types.Store{ID: 12, StoreID: "remote-store", StoreType: "script", Name: "demo"}
	storeDir := utils.GetWorkflowOrScriptStoreDir(baseDir, store.StoreID)

	src := t.TempDir()
	repo, err := utils.EnsureGitRepo(src)
	if err != nil {
		t.Fatalf("utils.EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "README.md"), []byte("demo store"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	if _, err := utils.CommitAll(repo, "seed store", utils.GitIdentity{Name: "test", Email: "test@example.com"}); err != nil {
		t.Fatalf("utils.CommitAll: %v", err)
	}
	if _, err := utils.EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("utils.EnsureBareGitRepo(store): %v", err)
	}
	if _, err := utils.PushDirToRepo(context.Background(), src, storeDir); err != nil {
		t.Fatalf("utils.PushDirToRepo: %v", err)
	}

	remoteDir := newRemoteStoreBareRepoForTest(t)
	svc := &fakeStoreService{stores: map[int64]*types.Store{12: store}}
	tools := newStoreTools(svc, nil, nil, nil, &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}})

	out, err := tools.PublishStoreRemote(context.Background(), runtimecontext.StorePublishRemoteInput{
		StoreID: 12,
		URL:     "  " + remoteDir + "  ",
	})
	if err != nil {
		t.Fatalf("publish store remote: %v", err)
	}
	if out.URL != remoteDir || out.Remote != "remote" || !out.RemoteAdded || !out.Published || !out.Pushed || out.UpToDate {
		t.Fatalf("output = %+v", out)
	}
	if out.Message == "" || len(out.Remotes) != 1 || out.Remotes[0].Name != "remote" {
		t.Fatalf("output = %+v", out)
	}
	content, err := utils.ReadFileFromGitRepo(remoteDir, "README.md")
	if err != nil {
		t.Fatalf("read pushed file from remote: %v", err)
	}
	if string(content) != "demo store" {
		t.Fatalf("remote README.md = %q, want %q", string(content), "demo store")
	}

	// 同一个 url 再次发布：复用 remote 并继续 push，已是最新属幂等成功。
	out, err = tools.PublishStoreRemote(context.Background(), runtimecontext.StorePublishRemoteInput{StoreID: 12, URL: remoteDir})
	if err != nil {
		t.Fatalf("republish store remote: %v", err)
	}
	if out.RemoteAdded || out.Pushed || !out.UpToDate || len(out.Remotes) != 1 {
		t.Fatalf("republish output = %+v", out)
	}
}

func TestStoreToolsPublishStoreRemoteValidatesInputAndRepo(t *testing.T) {
	svc := &fakeStoreService{stores: map[int64]*types.Store{
		12: {ID: 12, StoreID: "missing-repo", StoreType: "script"},
	}}
	tools := newStoreTools(svc, nil, nil, nil, &config.Config{Storage: &config.StorageConfig{BaseDir: t.TempDir()}})

	if _, err := tools.PublishStoreRemote(context.Background(), runtimecontext.StorePublishRemoteInput{StoreID: 12, URL: "not-a-git-url"}); err == nil {
		t.Fatalf("expected invalid url error")
	}
	if _, err := tools.PublishStoreRemote(context.Background(), runtimecontext.StorePublishRemoteInput{StoreID: 12, URL: "https://github.com/biox-dev/demo.git"}); err == nil {
		t.Fatalf("expected missing store repository error")
	}
}

func TestStoreToolsGetStoreMapsDetail(t *testing.T) {
	baseDir := t.TempDir()
	store := &types.Store{
		ID:        12,
		StoreID:   "abc",
		StoreType: "script",
		Name:      "demo",
		Origin:    "local",
		Category:  "qc",
		Img:       "img.png",
		Log:       "pull completed",
		Tags:      datatypes.JSON([]byte(`["a","b"]`)),
	}
	tools := newStoreTools(&fakeStoreService{stores: map[int64]*types.Store{12: store}}, nil, nil, nil,
		&config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}})

	out, err := tools.GetStore(context.Background(), 12)
	if err != nil {
		t.Fatalf("get store: %v", err)
	}
	wantPath := utils.GetWorkflowOrScriptStoreDir(baseDir, "abc")
	if out.StoreID != 12 || out.Name != "demo" || out.StorePath != wantPath || out.StoreType != "script" {
		t.Fatalf("output = %+v", out)
	}
	if len(out.Tags) != 2 || out.Tags[0] != "a" || out.Tags[1] != "b" {
		t.Fatalf("tags = %+v", out.Tags)
	}
	if out.Category != "qc" || out.Img != "img.png" || out.Log != "pull completed" {
		t.Fatalf("output = %+v", out)
	}

	if _, err := tools.GetStore(context.Background(), 99); err == nil {
		t.Fatalf("expected not found error")
	}
}

func TestStoreToolsDownloadStoreRejectsExistingDirectory(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	baseDir := t.TempDir()
	root := t.TempDir()
	upstreamDir := filepath.Join(root, "upstream.git")
	if _, err := utils.EnsureBareGitRepo(upstreamDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}
	src := filepath.Join(root, "src")
	repo, err := utils.EnsureGitRepo(src)
	if err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(src, "script.json"), []byte(`{"version":"v1","script_id":"local-store","script":{"name":"demo"}}`), 0o644); err != nil {
		t.Fatalf("write script.json: %v", err)
	}
	if _, err := utils.CommitAll(repo, "init", utils.GitIdentity{Name: "test", Email: "test@example.com"}); err != nil {
		t.Fatalf("CommitAll: %v", err)
	}
	if _, err := utils.PushDirToRepo(context.Background(), src, upstreamDir); err != nil {
		t.Fatalf("PushDirToRepo: %v", err)
	}
	storeDir := utils.GetWorkflowOrScriptStoreDir(baseDir, "local-store")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		t.Fatalf("prepare existing store dir: %v", err)
	}

	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}
	svc := appservice.NewStoreService(&fakeDownloadStoreRepository{}, nil, cfg)
	tools := newStoreTools(svc, nil, nil, nil, cfg)

	_, err = tools.DownloadStore(context.Background(), runtimecontext.StoreDownloadInput{
		URL:       "  " + upstreamDir + "  ",
		StoreType: "script",
	})
	if err == nil || !strings.Contains(err.Error(), "ReDownloadStore") {
		t.Fatalf("err = %v, want existing directory error with ReDownloadStore hint", err)
	}
}

func TestStoreToolsDownloadStoreValidatesInput(t *testing.T) {
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: t.TempDir()}}
	svc := appservice.NewStoreService(&fakeDownloadStoreRepository{}, nil, cfg)
	tools := newStoreTools(svc, nil, nil, nil, cfg)

	if _, err := tools.DownloadStore(context.Background(), runtimecontext.StoreDownloadInput{}); err == nil {
		t.Fatalf("expected url required error")
	}
	if _, err := tools.DownloadStore(context.Background(), runtimecontext.StoreDownloadInput{
		URL: "not-a-git-url", StoreType: "script",
	}); err == nil {
		t.Fatalf("expected invalid url error")
	}
	if _, err := tools.DownloadStore(context.Background(), runtimecontext.StoreDownloadInput{
		URL: "https://github.com/biox-dev/demo.git", StoreType: "docker",
	}); err == nil {
		t.Fatalf("expected invalid store_type error")
	}
}

func TestStoreToolsReDownloadStoreWithoutRemote(t *testing.T) {
	baseDir := t.TempDir()
	store := &types.Store{ID: 12, StoreID: "local-store", StoreType: "script"}
	storeDir := utils.GetWorkflowOrScriptStoreDir(baseDir, store.StoreID)
	if _, err := utils.EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}
	storeSvc := appservice.NewStoreService(&fakeDownloadStoreRepository{
		stores: map[int64]*types.Store{12: store},
	}, nil, cfg)
	tools := newStoreTools(storeSvc, nil, nil, nil, cfg)

	_, err := tools.ReDownloadStore(context.Background(), runtimecontext.StoreReDownloadInput{StoreID: 12})
	if err == nil || !strings.Contains(err.Error(), "no remote") {
		t.Fatalf("err = %v, want readable no remote error", err)
	}

	// 配置了 origin 但指定了不存在的 remote：报可读的 not configured 错误。
	repo, err := git.PlainOpen(storeDir)
	if err != nil {
		t.Fatalf("open store repo: %v", err)
	}
	if _, err := repo.CreateRemote(&gitconfig.RemoteConfig{Name: "origin", URLs: []string{"https://github.com/biox-dev/demo.git"}}); err != nil {
		t.Fatalf("CreateRemote: %v", err)
	}
	_, err = tools.ReDownloadStore(context.Background(), runtimecontext.StoreReDownloadInput{StoreID: 12, RemoteName: "nope"})
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("err = %v, want readable not configured error", err)
	}
}
