package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	appservice "github.com/biox-dev/gobrave/internal/application/service"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/utils"
	git "github.com/go-git/go-git/v5"
)

// newTreeDownloadFixture 造一个包含多个 script 子目录的上游仓库，
// 并返回指向其中 script/<scriptID> 的目录页地址（file:///.../tree/main/script/<id>）。
func newTreeDownloadFixture(t *testing.T, scriptID string) (handler *StoreHandler, storeRepo *stubStoreRepository, baseDir, upstreamDir, treeURL string) {
	t.Helper()

	t.Setenv("PATH", t.TempDir())
	root := t.TempDir()
	baseDir = filepath.Join(root, "storage")
	upstreamDir = newBareRepoWithFile(t, root, "upstream", map[string]string{
		"README.md":                           "root only\n",
		"script/" + scriptID + "/main.R":      "print('" + scriptID + "')\n",
		"script/" + scriptID + "/script.json": `{"version":"v1","script_id":"` + scriptID + `","script":{"component_name":"` + scriptID + `-demo"}}`,
		"script/other/main.R":                 "print('other')\n",
		"script/other/script.json":            `{"version":"v1","script_id":"other","script":{"component_name":"other-demo"}}`,
	}, "upstream v1")

	treeURL = "file://" + upstreamDir + "/tree/main/script/" + scriptID
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: baseDir}}
	storeRepo = &stubStoreRepository{baseDir: baseDir}
	handler = &StoreHandler{
		storeService: appservice.NewStoreService(storeRepo, nil, cfg),
		cfg:          cfg,
	}
	return handler, storeRepo, baseDir, upstreamDir, treeURL
}

func downloadTreeStore(t *testing.T, handler *StoreHandler, url string) (storeID, storePath string) {
	t.Helper()

	body, err := json.Marshal(map[string]string{"url": url})
	if err != nil {
		t.Fatalf("marshal body: %v", err)
	}
	recorder := postDownloadStore(t, handler, string(body))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", recorder.Code, recorder.Body.String())
	}

	var resp struct {
		StoreID string `json:"store_id"`
		Path    string `json:"path"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	return resp.StoreID, resp.Path
}

// 目录页地址下载：只把 script/<id> 子目录内容安装为 store，仓库其余内容被丢弃，
// origin 保留原始 tree 地址以便后续检查更新。
func TestDownloadStoreTreeURLInstallsOnlySubdirectory(t *testing.T) {
	const scriptID = "276b12f8-ad6e-4590-ad2c-f8abbcbf4045"
	handler, storeRepo, baseDir, _, treeURL := newTreeDownloadFixture(t, scriptID)

	gotStoreID, storePath := downloadTreeStore(t, handler, treeURL)
	wantStorePath := utils.GetWorkflowOrScriptStoreDir(baseDir, scriptID)
	if gotStoreID != scriptID || storePath != wantStorePath {
		t.Fatalf("store_id=%q path=%q, want %q / %q", gotStoreID, storePath, scriptID, wantStorePath)
	}
	if storeRepo.store == nil || storeRepo.store.Name != scriptID+"-demo" {
		t.Fatalf("created store = %+v, want name %q", storeRepo.store, scriptID+"-demo")
	}

	// 子目录内容位于 store 仓库根目录。
	content, err := utils.ReadFileFromGitRepo(storePath, "main.R")
	if err != nil {
		t.Fatalf("ReadFileFromGitRepo main.R: %v", err)
	}
	if string(content) != "print('"+scriptID+"')\n" {
		t.Fatalf("main.R = %q", string(content))
	}
	if _, err := utils.ReadFileFromGitRepo(storePath, "script.json"); err != nil {
		t.Fatalf("script.json should be at store root: %v", err)
	}

	// 仓库根目录与其他 script 子目录不应被安装进来。
	for _, unwanted := range []string{"README.md", "script/" + scriptID + "/main.R", "script/other/script.json"} {
		if _, err := utils.ReadFileFromGitRepo(storePath, unwanted); err == nil {
			t.Fatalf("store should not contain %q", unwanted)
		}
	}

	if got := utils.ReadStoreRemoteURL(storePath); got != treeURL {
		t.Fatalf("store remote url = %q, want %q", got, treeURL)
	}

	// 临时目录在结束后应被清理，store 根目录只剩安装的 store。
	entries, err := os.ReadDir(utils.GetStoreDir(baseDir))
	if err != nil {
		t.Fatalf("ReadDir store root: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != scriptID {
		t.Fatalf("store root entries = %+v, want only %q", entries, scriptID)
	}
}

// 目录页地址中的子目录不存在 / ref 不存在时返回 400，且不落库、不残留目录。
func TestDownloadStoreTreeURLRejectsMissingPathOrRef(t *testing.T) {
	const scriptID = "276b12f8-ad6e-4590-ad2c-f8abbcbf4045"
	cases := []struct {
		name string
		url  func(upstream string) string
	}{
		{
			name: "missing sub path",
			url:  func(upstream string) string { return "file://" + upstream + "/tree/main/script/no-such-script" },
		},
		{
			name: "missing ref",
			url:  func(upstream string) string { return "file://" + upstream + "/tree/no-such-ref/script/" + scriptID },
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			handler, storeRepo, baseDir, upstreamDir, _ := newTreeDownloadFixture(t, scriptID)
			body, err := json.Marshal(map[string]string{"url": tc.url(upstreamDir)})
			if err != nil {
				t.Fatalf("marshal body: %v", err)
			}

			recorder := postDownloadStore(t, handler, string(body))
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
				t.Fatalf("store root entries = %+v, want empty", entries)
			}
		})
	}
}

// updateUpstreamFile 在上游仓库中写入 / 更新文件并推送一个提交。
func updateUpstreamFile(t *testing.T, upstreamDir, relPath, content, message string) {
	t.Helper()

	workDir := filepath.Join(t.TempDir(), "work")
	if _, err := git.PlainClone(workDir, false, &git.CloneOptions{URL: upstreamDir}); err != nil {
		t.Fatalf("clone upstream: %v", err)
	}
	target := filepath.Join(workDir, filepath.FromSlash(relPath))
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatalf("mkdir for %s: %v", relPath, err)
	}
	if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", relPath, err)
	}
	repo, err := git.PlainOpen(workDir)
	if err != nil {
		t.Fatalf("open work repo: %v", err)
	}
	if _, err := utils.CommitAll(repo, message, utils.GitIdentity{Name: "gobrave", Email: "gobrave@123.com"}); err != nil {
		t.Fatalf("CommitAll: %v", err)
	}
	if _, err := utils.PushDirToRepo(context.Background(), workDir, upstreamDir); err != nil {
		t.Fatalf("PushDirToRepo: %v", err)
	}
}

// 目录页来源的检查更新：子目录内容有变化时重新抽取并更新 store；
// 无变化（或只有仓库其它路径变化）时报告已是最新。
func TestReDownloadStoreFromTreeSource(t *testing.T) {
	const scriptID = "276b12f8-ad6e-4590-ad2c-f8abbcbf4045"
	handler, _, _, upstreamDir, treeURL := newTreeDownloadFixture(t, scriptID)

	if gotStoreID, _ := downloadTreeStore(t, handler, treeURL); gotStoreID != scriptID {
		t.Fatalf("store_id = %q, want %q", gotStoreID, scriptID)
	}

	// 第一次检查更新：内容未变。
	recorder := postReDownloadStore(t, handler, fmt.Sprintf(`{"store_id":%q}`, scriptID))
	if recorder.Code != http.StatusOK {
		t.Fatalf("first redownload status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if _, upToDate := decodeReDownloadResponse(t, recorder); !upToDate {
		t.Fatal("first redownload up_to_date = false, want true")
	}

	// 上游只改根目录文件：子目录内容未变，仍应报告已是最新。
	updateUpstreamFile(t, upstreamDir, "README.md", "root changed\n", "update root")
	recorder = postReDownloadStore(t, handler, fmt.Sprintf(`{"store_id":%q}`, scriptID))
	if recorder.Code != http.StatusOK {
		t.Fatalf("root-only change status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if _, upToDate := decodeReDownloadResponse(t, recorder); !upToDate {
		t.Fatal("root-only change up_to_date = false, want true (subdirectory unchanged)")
	}

	// 上游修改子目录文件：需要重新抽取并更新 store。
	updateUpstreamFile(t, upstreamDir, "script/"+scriptID+"/main.R", "print('updated')\n", "update script")
	recorder = postReDownloadStore(t, handler, fmt.Sprintf(`{"store_id":%q}`, scriptID))
	if recorder.Code != http.StatusOK {
		t.Fatalf("subdir change status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if _, upToDate := decodeReDownloadResponse(t, recorder); upToDate {
		t.Fatal("subdir change up_to_date = true, want false")
	}

	content, err := utils.ReadFileFromGitRepo(handlerStorePath(t, handler, scriptID), "main.R")
	if err != nil {
		t.Fatalf("ReadFileFromGitRepo main.R: %v", err)
	}
	if string(content) != "print('updated')\n" {
		t.Fatalf("main.R after redownload = %q", string(content))
	}

	// 再检查一次：已是最新。
	recorder = postReDownloadStore(t, handler, fmt.Sprintf(`{"store_id":%q}`, scriptID))
	if recorder.Code != http.StatusOK {
		t.Fatalf("second redownload status = %d, body = %s", recorder.Code, recorder.Body.String())
	}
	if _, upToDate := decodeReDownloadResponse(t, recorder); !upToDate {
		t.Fatal("second redownload up_to_date = false, want true")
	}
}

// handlerStorePath 从 handler 的 store 记录推导 store 裸仓库路径。
func handlerStorePath(t *testing.T, handler *StoreHandler, storeID string) string {
	t.Helper()

	if handler.cfg == nil || handler.cfg.Storage == nil {
		t.Fatal("handler storage config is missing")
	}
	baseDir := strings.TrimSpace(handler.cfg.Storage.BaseDir)
	path := utils.GetWorkflowOrScriptStoreDir(baseDir, storeID)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("store path %s: %v", path, err)
	}
	return path
}
