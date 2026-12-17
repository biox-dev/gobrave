package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appservice "github.com/biox-dev/gobrave/internal/application/service"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/middleware"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	git "github.com/go-git/go-git/v5"
)

const reDownloadStoreID = 12

// repoHeadOf 返回仓库 HEAD 的 commit hash。
func repoHeadOf(t *testing.T, dir string) string {
	t.Helper()
	repo, err := git.PlainOpen(dir)
	if err != nil {
		t.Fatalf("open %s: %v", dir, err)
	}
	head, err := repo.Head()
	if err != nil {
		t.Fatalf("head %s: %v", dir, err)
	}
	return head.Hash().String()
}

// newBareRepoWithFile 造一个含单个提交的裸仓库：临时工作区里写入 files 提交后推送进去。
func newBareRepoWithFile(t *testing.T, root, bareName string, files map[string]string, message string) string {
	t.Helper()

	ctx := context.Background()
	bareDir := filepath.Join(root, bareName)
	if _, err := utils.EnsureBareGitRepo(bareDir); err != nil {
		t.Fatalf("EnsureBareGitRepo %s: %v", bareDir, err)
	}

	workDir := filepath.Join(root, bareName+"-work")
	if _, err := utils.EnsureGitRepo(workDir); err != nil {
		t.Fatalf("EnsureGitRepo %s: %v", workDir, err)
	}
	for name, content := range files {
		target := filepath.Join(workDir, name)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", name, err)
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	workRepo, err := git.PlainOpen(workDir)
	if err != nil {
		t.Fatalf("open %s: %v", workDir, err)
	}
	if _, err := utils.CommitAll(workRepo, message, utils.GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}); err != nil {
		t.Fatalf("CommitAll %s: %v", message, err)
	}
	// PushDirToRepo 会调用 ensureLocalGitTransport，裸仓库之间的同步不依赖外部 git 可执行文件。
	if _, err := utils.PushDirToRepo(ctx, workDir, bareDir); err != nil {
		t.Fatalf("PushDirToRepo %s: %v", bareDir, err)
	}
	return bareDir
}

// newReDownloadFixture 准备一个「远程下载」形态的 store：
// store 裸仓库从 upstream clone 而来（唯一远程源 origin = upstream）。
func newReDownloadFixture(t *testing.T) (handler *StoreHandler, storeDir, upstreamDir string) {
	t.Helper()

	// file 协议走进程内 go-git server：测试环境不依赖外部 git 可执行文件。
	t.Setenv("PATH", t.TempDir())

	root := t.TempDir()
	baseDir := filepath.Join(root, "storage")
	// 上游要带上 script.json：ReDownloadStore 拉取后会用它回填 store 元数据（hydrateStoreMetadataFromStoreFiles）。
	upstreamDir = newBareRepoWithFile(t, root, "upstream", map[string]string{
		"main.R":      "print('upstream')\n",
		"script.json": `{"version":"v1","script_id":"upstream-demo","script":{"component_name":"upstream-demo"}}`,
	}, "upstream v1")

	store := &types.Store{ID: reDownloadStoreID, StoreType: "script", Name: "demo", StoreID: "test-store"}
	storeDir = utils.GetWorkflowOrScriptStoreDir(baseDir, store.StoreID)
	if _, err := git.PlainCloneContext(context.Background(), storeDir, true, &git.CloneOptions{URL: upstreamDir}); err != nil {
		t.Fatalf("bare clone store: %v", err)
	}

	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}
	storeRecordRepo := &stubStoreRepository{store: store, baseDir: baseDir}
	handler = &StoreHandler{
		storeService: appservice.NewStoreService(storeRecordRepo, nil, cfg),
		cfg:          cfg,
	}
	return handler, storeDir, upstreamDir
}

// postReDownloadStore 直接挂载 handler（绕过认证中间件），返回响应记录器。
func postReDownloadStore(t *testing.T, h *StoreHandler, body string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.POST("/api/v1/store/redownload", func(c *gin.Context) {
		c.Set(types.UserIDContextKey.String(), int64(1))
		h.ReDownloadStore(c)
	})

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/store/redownload", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)
	return recorder
}

// decodeReDownloadResponse 解析 /store/redownload 的成功响应。
func decodeReDownloadResponse(t *testing.T, recorder *httptest.ResponseRecorder) (storeID int64, upToDate bool) {
	t.Helper()

	var resp struct {
		StoreID  int64 `json:"store_id"`
		UpToDate bool  `json:"up_to_date"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response %s: %v", recorder.Body.String(), err)
	}
	return resp.StoreID, resp.UpToDate
}

// ReDownloadStore 只从唯一远程源 origin 拉取，并如实报告 up_to_date。
func TestReDownloadStoreUsesOrigin(t *testing.T) {
	handler, storeDir, upstreamDir := newReDownloadFixture(t)

	recorder := postReDownloadStore(t, handler, `{"store_id":"test-store"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", recorder.Code, recorder.Body.String())
	}
	storeID, upToDate := decodeReDownloadResponse(t, recorder)
	if storeID != reDownloadStoreID {
		t.Fatalf("resp store_id = %d, want %d", storeID, reDownloadStoreID)
	}
	if !upToDate {
		t.Fatal("resp up_to_date = false, want true (store is already at upstream head)")
	}
	if got, want := repoHeadOf(t, storeDir), repoHeadOf(t, upstreamDir); got != want {
		t.Fatalf("store head = %s, want upstream head %s", got, want)
	}
}

// 上游更新后，ReDownloadStore 从 origin 拉取并把 store 分支推前；再次拉取报告已是最新。
func TestReDownloadStorePullsFromOrigin(t *testing.T) {
	handler, storeDir, upstreamDir := newReDownloadFixture(t)

	// 往 upstream 追加一个提交（通过同一个 bare 仓库先 clone 再 push 较繁琐，
	// 直接复用 newBareRepoWithFile 重新构造会丢旧历史，因此这里在 upstream 上建新文件并推送）。
	workDir := filepath.Join(t.TempDir(), "work")
	if _, err := git.PlainClone(workDir, false, &git.CloneOptions{URL: upstreamDir}); err != nil {
		t.Fatalf("clone upstream: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "main.R"), []byte("print('upstream v2')\n"), 0o644); err != nil {
		t.Fatalf("write main.R: %v", err)
	}
	workRepo, err := git.PlainOpen(workDir)
	if err != nil {
		t.Fatalf("open work repo: %v", err)
	}
	if _, err := utils.CommitAll(workRepo, "upstream v2", utils.GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}); err != nil {
		t.Fatalf("CommitAll: %v", err)
	}
	if _, err := utils.PushDirToRepo(context.Background(), workDir, upstreamDir); err != nil {
		t.Fatalf("PushDirToRepo: %v", err)
	}

	recorder := postReDownloadStore(t, handler, `{"store_id":"test-store"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200, body = %s", recorder.Code, recorder.Body.String())
	}
	_, upToDate := decodeReDownloadResponse(t, recorder)
	if upToDate {
		t.Fatal("resp up_to_date = true, want false (upstream has a new commit)")
	}
	if got, want := repoHeadOf(t, storeDir), repoHeadOf(t, upstreamDir); got != want {
		t.Fatalf("store head = %s, want upstream head %s", got, want)
	}
	content, err := utils.ReadFileFromGitRepo(storeDir, "main.R")
	if err != nil {
		t.Fatalf("ReadFileFromGitRepo: %v", err)
	}
	if string(content) != "print('upstream v2')\n" {
		t.Fatalf("main.R after fetch = %q, want updated content", string(content))
	}

	// 再拉一次：已是最新。
	recorder = postReDownloadStore(t, handler, `{"store_id":"test-store"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("second status = %d, want 200, body = %s", recorder.Code, recorder.Body.String())
	}
	if _, upToDate = decodeReDownloadResponse(t, recorder); !upToDate {
		t.Fatalf("second resp up_to_date = %v, want true", upToDate)
	}
}

// 仓库上没有 origin（例如只在本地发布过）：返回 400 并给出可读提示。
func TestReDownloadStoreWithoutOrigin(t *testing.T) {
	t.Setenv("PATH", t.TempDir())

	baseDir := t.TempDir()
	store := &types.Store{ID: reDownloadStoreID, StoreType: "script", StoreID: "local-store"}
	storeDir := utils.GetWorkflowOrScriptStoreDir(baseDir, store.StoreID)
	if _, err := utils.EnsureBareGitRepo(storeDir); err != nil {
		t.Fatalf("EnsureBareGitRepo: %v", err)
	}
	handler := &StoreHandler{
		storeService: appservice.NewStoreService(&stubStoreRepository{store: store, baseDir: baseDir}, nil, &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}),
		cfg:          &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}},
	}

	recorder := postReDownloadStore(t, handler, `{"store_id":"local-store"}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "no origin remote") {
		t.Fatalf("body = %s, want a readable \"no origin remote\" message", recorder.Body.String())
	}
}
