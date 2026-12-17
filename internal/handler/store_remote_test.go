package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	appservice "github.com/biox-dev/gobrave/internal/application/service"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/middleware"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	git "github.com/go-git/go-git/v5"
	"gorm.io/gorm"
)

// assertOnlyOriginRemote 断言 store 仓库只有一个名为 origin 的 remote。
func assertOnlyOriginRemote(t *testing.T, dir, wantURL string) {
	t.Helper()
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	remotes, err := repo.Remotes()
	if err != nil {
		t.Fatalf("remotes %s: %v", dir, err)
	}
	if len(remotes) != 1 {
		t.Fatalf("remotes = %d, want 1 (origin)", len(remotes))
	}
	cfg := remotes[0].Config()
	if cfg.Name != "origin" || len(cfg.URLs) != 1 || cfg.URLs[0] != wantURL {
		t.Fatalf("remote = %+v, want origin -> %s", cfg, wantURL)
	}
}

// stubStoreRemoteRepository 是仓储层最小 fake：供真实 storeService 在 handler 测试中使用。
type stubStoreRemoteRepository struct {
	interfaces.StoreRepository
	store    *types.Store
	baseDir  string
	getCalls int
}

func (s *stubStoreRemoteRepository) GetStoreByID(_ context.Context, id int64) (*types.Store, error) {
	s.getCalls++
	if s.store == nil || s.store.ID != id {
		return nil, gorm.ErrRecordNotFound
	}
	s.store.SetBaseDir(s.baseDir)
	return s.store, nil
}

func (s *stubStoreRemoteRepository) GetStoreByStoreID(_ context.Context, storeID string) (*types.Store, error) {
	s.getCalls++
	if s.store == nil || s.store.StoreID != storeID {
		return nil, gorm.ErrRecordNotFound
	}
	s.store.SetBaseDir(s.baseDir)
	return s.store, nil
}

// newPublishStoreRemoteFixture 在临时 base_dir 下准备发布到远程所需的两个仓库：
//
//   - storeDir：store 裸仓库（生产布局 base_dir/store/<store_id>），且已经有一个提交，
//     模拟「组件已发布到 store」；
//   - 返回的 remoteDir：一个空的裸仓库目录，充当本次发布的「远程仓库」。地址用本地路径，
//     go-git 的 file 协议由进程内 server 实现，所以测试执行的是真实 push，不走网络。
//
// 返回 handler、仓储 fake、store 目录与远程裸仓库目录。
func newPublishStoreRemoteFixture(t *testing.T) (*StoreHandler, *stubStoreRemoteRepository, string, string) {
	t.Helper()

	baseDir := t.TempDir()
	store := &types.Store{ID: 12, StoreType: "script", Name: "demo", StoreID: "test-store"}
	storeDir := utils.GetWorkflowOrScriptStoreDir(baseDir, store.StoreID)
	seedStoreBareRepo(t, storeDir)

	remoteDir := newRemoteBareRepo(t)

	repo := &stubStoreRemoteRepository{store: store, baseDir: baseDir}
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}
	handler := &StoreHandler{
		storeService: appservice.NewStoreService(repo, nil, cfg),
		cfg:          cfg,
	}
	return handler, repo, storeDir, remoteDir
}

// seedStoreBareRepo 让 storeDir 成为一个「已发布过内容」的裸仓库：建一个带提交的普通仓库，
// 再 force push 到 storeDir（与 PublishScript 的路径一致），使 store 的 HEAD 指向真实提交，
// 这样它才能被推送到远程。
func seedStoreBareRepo(t *testing.T, storeDir string) {
	t.Helper()

	if _, err := utils.EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo(store): %v", err)
	}

	srcDir := t.TempDir()
	repo, err := utils.EnsureGitRepo(srcDir)
	if err != nil {
		t.Fatalf("EnsureGitRepo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "README.md"), []byte("demo store"), 0o644); err != nil {
		t.Fatalf("write README.md: %v", err)
	}
	identity := utils.GitIdentity{Name: "test", Email: "test@example.com"}
	if _, err := utils.CommitAll(repo, "seed store", identity); err != nil {
		t.Fatalf("CommitAll: %v", err)
	}
	if _, err := utils.PushDirToRepo(context.Background(), srcDir, storeDir); err != nil {
		t.Fatalf("PushDirToRepo: %v", err)
	}
}

// newRemoteBareRepo 建一个空的裸仓库目录，作为「远程仓库」（本地路径本身就是合法 git 地址）。
func newRemoteBareRepo(t *testing.T) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "remote.git")
	if _, err := utils.EnsureBareGitRepo(dir); err != nil {
		t.Fatalf("EnsureBareGitRepo(remote): %v", err)
	}
	return dir
}

// postPublishStoreRemote 直接挂载 handler（绕过认证中间件），返回响应记录器。
func postPublishStoreRemote(t *testing.T, h *StoreHandler, body string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.POST("/api/v1/store/publish-remote", func(c *gin.Context) {
		c.Set(types.UserIDContextKey.String(), int64(1))
		h.PublishStoreRemote(c)
	})

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/store/publish-remote", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)
	return recorder
}

// 首次发布：url（trim 后）被写成 store 仓库唯一远程源 origin，
// 并把 store 当前分支 push 到 origin；published / pushed 如实反映推送结果。
func TestPublishStoreRemoteSetsOriginAndPushes(t *testing.T) {
	handler, repo, storeDir, remoteDir := newPublishStoreRemoteFixture(t)

	recorder := postPublishStoreRemote(t, handler, fmt.Sprintf(`{"store_id":"test-store","url":"  %s  "}`, remoteDir))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", recorder.Code, recorder.Body.String())
	}
	if repo.getCalls != 1 {
		t.Fatalf("GetStoreByStoreID calls = %d, want 1", repo.getCalls)
	}

	var resp struct {
		StoreID   string `json:"store_id"`
		URL       string `json:"url"`
		Branch    string `json:"branch"`
		Published bool   `json:"published"`
		Pushed    bool   `json:"pushed"`
		UpToDate  bool   `json:"up_to_date"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.StoreID != "test-store" {
		t.Fatalf("resp store_id = %q, want \"test-store\"", resp.StoreID)
	}
	if resp.URL != remoteDir {
		t.Fatalf("resp url = %q, want the trimmed url %q", resp.URL, remoteDir)
	}
	if resp.Branch != "main" {
		t.Fatalf("resp branch = %q, want main", resp.Branch)
	}
	if !resp.Published || !resp.Pushed || resp.UpToDate {
		t.Fatalf("resp published=%v pushed=%v up_to_date=%v, want true/true/false", resp.Published, resp.Pushed, resp.UpToDate)
	}

	assertOnlyOriginRemote(t, storeDir, remoteDir)
	if got := utils.ReadStoreRemoteURL(storeDir); got != remoteDir {
		t.Fatalf("store remote url = %q, want %q", got, remoteDir)
	}

	// 远程裸仓库真的收到了 store 的内容（README.md 来自 seedStoreBareRepo）。
	content, err := utils.ReadFileFromGitRepo(remoteDir, "README.md")
	if err != nil {
		t.Fatalf("read pushed file from remote: %v", err)
	}
	if string(content) != "demo store" {
		t.Fatalf("remote README.md = %q, want %q", content, "demo store")
	}
}

// 同一个 url 再次发布：继续 push，且已是最新（pushed=false、up_to_date=true）；
// 换成另一个地址则覆盖 origin（只保留 origin 这一个 remote）。
func TestPublishStoreRemoteRePublishAndRepointsOrigin(t *testing.T) {
	handler, _, storeDir, remoteDir := newPublishStoreRemoteFixture(t)
	body := fmt.Sprintf(`{"store_id":"test-store","url":%q}`, remoteDir)

	if recorder := postPublishStoreRemote(t, handler, body); recorder.Code != http.StatusOK {
		t.Fatalf("first publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	recorder := postPublishStoreRemote(t, handler, body)
	if recorder.Code != http.StatusOK {
		t.Fatalf("second publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var resp struct {
		Published bool `json:"published"`
		Pushed    bool `json:"pushed"`
		UpToDate  bool `json:"up_to_date"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if !resp.Published {
		t.Fatal("resp published = false, want true (push reuses the existing origin)")
	}
	if resp.Pushed || !resp.UpToDate {
		t.Fatalf("resp pushed=%v up_to_date=%v, want false/true when nothing changed", resp.Pushed, resp.UpToDate)
	}
	assertOnlyOriginRemote(t, storeDir, remoteDir)

	// 换成另一个本地裸仓库：origin 指向新地址，仓库仍只有 origin。
	second := newRemoteBareRepo(t)
	recorder = postPublishStoreRemote(t, handler, fmt.Sprintf(`{"store_id":"test-store","url":%q}`, second))
	if recorder.Code != http.StatusOK {
		t.Fatalf("second remote publish status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	assertOnlyOriginRemote(t, storeDir, second)

	// 两个远端都收到了内容。
	for _, dir := range []string{remoteDir, second} {
		if content, err := utils.ReadFileFromGitRepo(dir, "README.md"); err != nil {
			t.Fatalf("read pushed file from %q: %v", dir, err)
		} else if string(content) != "demo store" {
			t.Fatalf("remote %q README.md = %q, want %q", dir, content, "demo store")
		}
	}
}

// 入参不合法（缺 store_id / 缺 url / 不是 <owner>/<repo> 形态）时返回 400，且不查库、不建 remote。
func TestPublishStoreRemoteRejectsInvalidInput(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "missing store_id", body: `{"url":"https://github.com/owner/repo.git"}`},
		{name: "blank store_id", body: `{"store_id":"   ","url":"https://github.com/owner/repo.git"}`},
		{name: "missing url", body: `{"store_id":"test-store"}`},
		{name: "blank url", body: `{"store_id":"test-store","url":"   "}`},
		{name: "not a git url", body: `{"store_id":"test-store","url":"not-a-git-url"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, repo, storeDir, _ := newPublishStoreRemoteFixture(t)

			recorder := postPublishStoreRemote(t, handler, tc.body)

			if recorder.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400, body = %s", recorder.Code, recorder.Body.String())
			}
			if repo.getCalls != 0 {
				t.Fatalf("GetStoreByID calls = %d, want 0", repo.getCalls)
			}
			if got := utils.ReadStoreRemoteURL(storeDir); got != "" {
				t.Fatalf("store remote url = %q, want empty", got)
			}
		})
	}
}

// store 还没有对应裸仓库（尚未发布过）时返回 409，而不是默默建库。
func TestPublishStoreRemoteMissingRepository(t *testing.T) {
	store := &types.Store{ID: 12, StoreType: "script", StoreID: "missing-store"}
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: t.TempDir()}}
	handler := &StoreHandler{
		storeService: appservice.NewStoreService(&stubStoreRemoteRepository{store: store, baseDir: cfg.Storage.BaseDir}, nil, cfg),
		cfg:          cfg,
	}

	recorder := postPublishStoreRemote(t, handler, `{"store_id":"missing-store","url":"https://github.com/owner/repo.git"}`)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", recorder.Code, recorder.Body.String())
	}
}

// store 目录已存在但裸仓库里还没有任何提交（只建了 store、没发布过组件）时返回 409：
// 没有内容可推送，提示先发布组件。
func TestPublishStoreRemoteRepositoryWithoutCommit(t *testing.T) {
	baseDir := t.TempDir()
	store := &types.Store{ID: 12, StoreType: "script", StoreID: "empty-store"}
	storeDir := utils.GetWorkflowOrScriptStoreDir(baseDir, store.StoreID)
	if _, err := utils.EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}

	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}
	handler := &StoreHandler{
		storeService: appservice.NewStoreService(&stubStoreRemoteRepository{store: store, baseDir: baseDir}, nil, cfg),
		cfg:          cfg,
	}

	remoteDir := newRemoteBareRepo(t)
	recorder := postPublishStoreRemote(t, handler, fmt.Sprintf(`{"store_id":"empty-store","url":%q}`, remoteDir))
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", recorder.Code, recorder.Body.String())
	}
}

// store 不存在时按 404 返回（handleDataError 识别 gorm.ErrRecordNotFound）。
func TestPublishStoreRemoteStoreNotFound(t *testing.T) {
	handler, _, _, _ := newPublishStoreRemoteFixture(t)

	recorder := postPublishStoreRemote(t, handler, `{"store_id":"no-such-store","url":"https://github.com/owner/repo.git"}`)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404, body = %s", recorder.Code, recorder.Body.String())
	}
}
