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
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	git "github.com/go-git/go-git/v5"
	"gorm.io/gorm"
)

const downloadStoreID = 77

// stubStoreRepository 是仓储层最小 fake：供真实 storeService
// （DownloadStore / ReDownloadStore）在 handler 测试中直接使用。
type stubStoreRepository struct {
	interfaces.StoreRepository
	store       *types.Store
	createCalls int
	updateCalls int
}

func (s *stubStoreRepository) CreateStore(_ context.Context, item *types.Store) error {
	s.createCalls++
	item.ID = downloadStoreID
	s.store = item
	return nil
}

func (s *stubStoreRepository) GetStoreByID(_ context.Context, id int64) (*types.Store, error) {
	if s.store == nil || s.store.ID != id {
		return nil, gorm.ErrRecordNotFound
	}
	return s.store, nil
}

func (s *stubStoreRepository) GetStoreByStoreID(_ context.Context, storeID string) (*types.Store, error) {
	if s.store == nil || s.store.StoreID != storeID {
		return nil, gorm.ErrRecordNotFound
	}
	return s.store, nil
}

func (s *stubStoreRepository) UpdateStore(_ context.Context, item *types.Store) error {
	s.updateCalls++
	s.store = item
	return nil
}

func postDownloadStore(t *testing.T, h *StoreHandler, body string) *httptest.ResponseRecorder {
	t.Helper()

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(middleware.ErrorHandler())
	engine.POST("/api/v1/store/download", func(c *gin.Context) {
		c.Set(types.UserIDContextKey.String(), int64(1))
		h.DownloadStore(c)
	})

	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/store/download", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	engine.ServeHTTP(recorder, req)
	return recorder
}

func newDownloadStoreFixture(t *testing.T, files map[string]string) (*StoreHandler, *stubStoreRepository, string, string) {
	t.Helper()

	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	baseDir := filepath.Join(root, "storage")
	upstreamDir := newBareRepoWithFile(t, root, "upstream", files, "upstream v1")
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}
	repo := &stubStoreRepository{}
	handler := &StoreHandler{
		storeService: appservice.NewStoreService(repo, nil, cfg),
		cfg:          cfg,
	}
	return handler, repo, baseDir, upstreamDir
}

func TestDownloadStoreClonesToTempAndPublishesBareStore(t *testing.T) {
	handler, storeRepo, baseDir, upstreamDir := newDownloadStoreFixture(t, map[string]string{
		"main.R":      "print('demo')\n",
		"script.json": `{"version":"v1","script_id":"demo-script","script":{"component_name":"demo"}}`,
	})

	recorder := postDownloadStore(t, handler, `{"url":"`+upstreamDir+`","store_type":"script"}`)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var resp struct {
		ID      int64  `json:"id"`
		StoreID string `json:"store_id"`
		Path    string `json:"path"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	wantStoreID := "demo-script"
	wantStorePath := utils.GetWorkflowOrScriptStoreDir(baseDir, wantStoreID)
	if resp.ID != downloadStoreID || resp.StoreID != wantStoreID || resp.Path != wantStorePath {
		t.Fatalf("resp = %+v, want id=%d store_id=%q path=%q", resp, downloadStoreID, wantStoreID, wantStorePath)
	}
	if storeRepo.createCalls != 1 || storeRepo.store == nil || storeRepo.store.StoreID != wantStoreID || storeRepo.store.Name != "demo" {
		t.Fatalf("created store = %+v, calls = %d", storeRepo.store, storeRepo.createCalls)
	}

	// store 必须与 publish 产物一致：裸仓库 + 工作区内容已提交。
	gitRepo, err := git.PlainOpen(wantStorePath)
	if err != nil {
		t.Fatalf("open store repo: %v", err)
	}
	if cfg, err := gitRepo.Config(); err != nil || !cfg.Core.IsBare {
		t.Fatalf("store repo config = %+v, err = %v, want bare", cfg, err)
	}
	content, err := utils.ReadFileFromGitRepo(wantStorePath, "main.R")
	if err != nil {
		t.Fatalf("ReadFileFromGitRepo: %v", err)
	}
	if string(content) != "print('demo')\n" {
		t.Fatalf("main.R = %q", string(content))
	}

	// store 上保留指向上游的 origin，供 ReDownloadStore 更新。
	remotes := utils.ReadGitRemotes(wantStorePath)
	if len(remotes) != 1 || remotes[0].Name != git.DefaultRemoteName || len(remotes[0].URLs) != 1 || remotes[0].URLs[0] != upstreamDir {
		t.Fatalf("store remotes = %+v, want origin -> %s", remotes, upstreamDir)
	}

	// 临时目录在结束后应被清理。
	entries, err := os.ReadDir(utils.GetStoreDir(baseDir))
	if err != nil {
		t.Fatalf("ReadDir store root: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != wantStoreID {
		t.Fatalf("store root entries = %+v, want only %q", entries, wantStoreID)
	}
}

func TestDownloadStoreRejectsExistingStoreDirectory(t *testing.T) {
	handler, storeRepo, baseDir, upstreamDir := newDownloadStoreFixture(t, map[string]string{
		"main.R":      "print('demo')\n",
		"script.json": `{"version":"v1","script_id":"demo-script","script":{"component_name":"demo"}}`,
	})

	storePath := utils.GetWorkflowOrScriptStoreDir(baseDir, "demo-script")
	if err := os.MkdirAll(storePath, 0o755); err != nil {
		t.Fatalf("prepare existing store dir: %v", err)
	}

	recorder := postDownloadStore(t, handler, `{"url":"`+upstreamDir+`","store_type":"script"}`)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body = %s", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "ReDownloadStore") {
		t.Fatalf("body = %s, want ReDownloadStore hint", recorder.Body.String())
	}
	if storeRepo.createCalls != 0 {
		t.Fatalf("CreateStore calls = %d, want 0", storeRepo.createCalls)
	}
}

func TestDownloadStoreRejectsInvalidContentAndCleansUp(t *testing.T) {
	handler, storeRepo, baseDir, upstreamDir := newDownloadStoreFixture(t, map[string]string{
		"README.md": "not a store\n",
	})

	recorder := postDownloadStore(t, handler, `{"url":"`+upstreamDir+`","store_type":"script"}`)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400, body = %s", recorder.Code, recorder.Body.String())
	}
	if storeRepo.createCalls != 0 {
		t.Fatalf("CreateStore calls = %d, want 0", storeRepo.createCalls)
	}

	entries, err := os.ReadDir(utils.GetStoreDir(baseDir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("ReadDir store root: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("store root entries = %+v, want empty after failed download", entries)
	}
}
