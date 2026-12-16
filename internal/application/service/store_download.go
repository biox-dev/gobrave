package service

import (
	"context"
	"encoding/json"
	stderrs "errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	apperrors "github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	git "github.com/go-git/go-git/v5"
	gitconfig "github.com/go-git/go-git/v5/config"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// storeService 的下载 / 更新能力：
//
// HTTP handler（internal/handler/store.go）与 Agent 工具
// （internal/container/agent_store_tools.go）共用这里的实现，避免两处逻辑漂移。

// DownloadStore 从远程 git 仓库下载一个 store。
//
// 流程：clone 到临时目录 → 校验 workflow.json / script.json 得到 workflow_id / script_id →
// 按 `<baseDir>/store/<store_id>` 目录 push 进 store 裸仓库并落库。
func (s *storeService) DownloadStore(ctx context.Context, in types.StoreDownloadInput) (*types.StoreDownloadResult, error) {
	repoURL := strings.TrimSpace(in.URL)
	if repoURL == "" {
		return nil, apperrors.NewValidationError("url is required")
	}
	baseDir := s.storeStorageBaseDir()
	if baseDir == "" {
		return nil, apperrors.NewInternalServerError("storage base dir is not configured")
	}

	repoPath, err := utils.RepoPathFromGitURL(repoURL)
	if err != nil {
		return nil, apperrors.NewValidationError("invalid git url").WithDetails(err.Error())
	}

	storeRoot := utils.GetStoreDir(baseDir)
	if err := os.MkdirAll(storeRoot, 0o755); err != nil {
		return nil, apperrors.NewInternalServerError("failed to prepare store directory").WithDetails(err.Error())
	}

	// ssh 地址必须显式带凭据（go-git 不会像 OpenSSH 那样自动读默认私钥）。
	auth, err := utils.ResolveGitAuth(repoURL)
	if err != nil {
		return nil, apperrors.NewInternalServerError("failed to resolve git credentials").WithDetails(err.Error())
	}

	// 先 clone 到临时工作目录，读导出文件得到 workflow_id / script_id 后再确定 store 目录。
	tmpRoot, err := os.MkdirTemp(storeRoot, ".download-")
	if err != nil {
		return nil, apperrors.NewInternalServerError("failed to prepare temporary directory").WithDetails(err.Error())
	}
	defer os.RemoveAll(tmpRoot)
	tmpPath := filepath.Join(tmpRoot, "repo")

	if _, cloneErr := git.PlainCloneContext(ctx, tmpPath, false, &git.CloneOptions{
		URL:          repoURL,
		Auth:         auth,
		ProxyOptions: s.proxySettings().GitProxyOptions(repoURL),
	}); cloneErr != nil {
		return nil, apperrors.NewInternalServerError("git clone failed").WithDetails(cloneErr.Error())
	}

	// 根据 clone 出来的仓库内容自动识别 store_type：
	// 存在合法的 workflow.json 判定为 workflow，否则按合法的 script.json 判定为 script。
	storeType, detectErr := detectStoreType(tmpPath)
	if detectErr != nil {
		return nil, apperrors.NewValidationError("repository content is neither a workflow nor a script store").WithDetails(detectErr.Error())
	}

	item := &types.Store{
		StoreType: storeType,
		Name:      repoPath,
		Origin:    "remote",
		Tags:      datatypes.JSON([]byte("[]")),
	}

	// 校验仓库内容是否符合 store_type 的规范，并回填 StoreID 等元数据。
	if err := hydrateStoreMetadata(tmpPath, item); err != nil {
		return nil, apperrors.NewValidationError("repository content does not match store_type").WithDetails(err.Error())
	}
	storeID := strings.TrimSpace(item.StoreID)
	if storeID == "" {
		return nil, apperrors.NewValidationError("workflow_id or script_id is required in store files")
	}
	storePath := utils.GetWorkflowOrScriptStoreDir(baseDir, storeID)
	storePath, err = utils.SafePathUnderBase(storeRoot, storePath)
	if err != nil {
		return nil, apperrors.NewValidationError("invalid store path").WithDetails(err.Error())
	}
	if exists, statErr := storeDirExists(storePath); statErr != nil {
		return nil, apperrors.NewInternalServerError("failed to inspect store directory").WithDetails(statErr.Error())
	} else if exists {
		return nil, apperrors.NewConflictError("store directory already exists, use ReDownloadStore to update it")
	}

	item.Log = fmt.Sprintf("clone %s %s", repoURL, storePath)
	// 与 PublishWorkflow / PublishScript 保持同一种形态：目标目录是裸仓库，
	// 临时工作区内容 push 进去后再落库，失败时清理目录、不留半成品。
	if _, repoErr := utils.EnsureBareGitRepo(storePath); repoErr != nil {
		return nil, apperrors.NewInternalServerError("failed to prepare store git repository").WithDetails(repoErr.Error())
	}
	if _, pushErr := utils.PushDirToRepo(ctx, tmpPath, storePath); pushErr != nil {
		_ = os.RemoveAll(storePath)
		return nil, apperrors.NewInternalServerError("failed to publish repository to store").WithDetails(pushErr.Error())
	}
	// 保留指向上游的 origin，供 ReDownloadStore 检查更新。
	if err := setStoreOriginRemote(storePath, repoURL); err != nil {
		_ = os.RemoveAll(storePath)
		return nil, apperrors.NewInternalServerError("failed to configure store remote").WithDetails(err.Error())
	}

	item.Log = "clone completed"
	if err := s.storeRepo.CreateStore(ctx, item); err != nil {
		_ = os.RemoveAll(storePath)
		return nil, storeOpDataError(err, "failed to create store record")
	}

	return &types.StoreDownloadResult{
		ID:      item.ID,
		StoreID: item.StoreID,
		Path:    storePath,
	}, nil
}

// ReDownloadStore 从 store 裸仓库已配置的 remote 拉取最新提交并刷新元数据。
func (s *storeService) ReDownloadStore(ctx context.Context, storeID int64, requestedRemote string) (*types.StoreReDownloadResult, error) {
	if storeID <= 0 {
		return nil, apperrors.NewValidationError("store_id is required")
	}

	item, err := s.storeRepo.GetStoreByID(ctx, storeID)
	if err != nil {
		return nil, storeOpDataError(err, "failed to get store")
	}

	baseDir := s.storeStorageBaseDir()
	targetPath := resolveStoreDir(baseDir, item)
	if targetPath == "" {
		return nil, apperrors.NewValidationError("store path is empty")
	}
	if stat, statErr := os.Stat(targetPath); statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, apperrors.NewNotFoundError("store directory not found")
		}
		return nil, apperrors.NewInternalServerError("failed to inspect store directory").WithDetails(statErr.Error())
	} else if !stat.IsDir() {
		return nil, apperrors.NewValidationError("store path is not a directory")
	}

	// 指定从哪个 remote 拉取：store 仓库上可能配置了多个远端（origin / github / gitee ...），
	// 请求未指定时回退 origin；remote 不存在直接返回 400，而不是让 go-git 报底层错误。
	remoteName, err := resolveStoreRemoteName(targetPath, requestedRemote)
	if err != nil {
		return nil, apperrors.NewValidationError(err.Error())
	}

	pullErr := utils.FetchBareRepoFromRemote(ctx, targetPath, remoteName, s.proxySettings())
	upToDate := stderrs.Is(pullErr, git.NoErrAlreadyUpToDate)
	if pullErr != nil && !upToDate {
		item.Log = pullErr.Error()
		if updateErr := s.UpdateStore(ctx, item); updateErr != nil {
			return nil, apperrors.NewInternalServerError("git pull failed and failed to update store info").WithDetails(fmt.Sprintf("pull err: %v; update err: %v", pullErr, updateErr))
		}
		return nil, apperrors.NewInternalServerError("git pull failed").WithDetails(pullErr.Error())
	}

	if metadataErr := hydrateStoreMetadata(targetPath, item); metadataErr != nil {
		item.Log = metadataErr.Error()
		if updateErr := s.UpdateStore(ctx, item); updateErr != nil {
			return nil, apperrors.NewInternalServerError("failed to parse store metadata and failed to update store info").WithDetails(fmt.Sprintf("metadata err: %v; update err: %v", metadataErr, updateErr))
		}
		return nil, apperrors.NewInternalServerError("failed to parse store metadata").WithDetails(metadataErr.Error())
	}

	if upToDate {
		item.Log = "already up to date"
	} else {
		item.Log = "pull completed"
	}
	if err := s.UpdateStore(ctx, item); err != nil {
		return nil, storeOpDataError(err, "failed to update store")
	}

	return &types.StoreReDownloadResult{
		StoreID:  item.ID,
		Remote:   remoteName,
		UpToDate: upToDate,
	}, nil
}

// proxySettings 返回配置中的出站代理设置；cfg 或 proxy 段缺失时为直连。
func (s *storeService) proxySettings() utils.ProxySettings {
	if s.cfg == nil {
		return utils.ProxySettings{}
	}
	return utils.ProxySettings{}.FromConfig(s.cfg.Proxy)
}

// storeStorageBaseDir 返回去除首尾空白后的 storage.base_dir，未配置时返回空串。
func (s *storeService) storeStorageBaseDir() string {
	if s.cfg == nil || s.cfg.Storage == nil {
		return ""
	}
	return strings.TrimSpace(s.cfg.Storage.BaseDir)
}

// resolveStoreDir 推导 store 的绝对目录：storage.base_dir/store/<store_id>。
func resolveStoreDir(baseDir string, item *types.Store) string {
	if item == nil {
		return ""
	}
	return item.Dir(baseDir)
}

// storeDirExists 判断路径是否已经存在。
func storeDirExists(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return true, nil
	} else if os.IsNotExist(err) {
		return false, nil
	} else {
		return false, err
	}
}

// setStoreOriginRemote 在 store 裸仓库上记录下载源（origin），供 ReDownloadStore 更新。
func setStoreOriginRemote(storePath, remoteURL string) error {
	repo, err := git.PlainOpen(storePath)
	if err != nil {
		return err
	}
	if err := repo.DeleteRemote(git.DefaultRemoteName); err != nil && !stderrs.Is(err, git.ErrRemoteNotFound) {
		return err
	}
	_, err = repo.CreateRemote(&gitconfig.RemoteConfig{
		Name:  git.DefaultRemoteName,
		URLs:  []string{remoteURL},
		Fetch: []gitconfig.RefSpec{gitconfig.RefSpec("+refs/heads/*:refs/remotes/" + git.DefaultRemoteName + "/*")},
	})
	return err
}

// resolveStoreRemoteName 校验「检查更新」要用的 remote 名：
// 为空时回退 origin（git.DefaultRemoteName），并确认该 remote 确实配置在 store 仓库上。
func resolveStoreRemoteName(repoPath, requested string) (string, error) {
	name := strings.TrimSpace(requested)
	if name == "" {
		name = git.DefaultRemoteName
	}

	remotes := utils.ReadGitRemotes(repoPath)
	available := make([]string, 0, len(remotes))
	for _, remote := range remotes {
		if remote.Name == name {
			return name, nil
		}
		available = append(available, remote.Name)
	}

	if len(available) == 0 {
		return "", fmt.Errorf("store repository has no remote: nothing to update from")
	}
	return "", fmt.Errorf("remote %q is not configured on the store repository (available: %s)", name, strings.Join(available, ", "))
}

// detectStoreType 根据仓库 HEAD 提交里的导出文件识别 store_type。
//
// workflow 仓库可能包含嵌套的脚本快照 script.json，因此优先匹配 workflow.json；
// 只有两者都不合法时才返回错误。
func detectStoreType(storeDir string) (string, error) {
	if content, err := exportcodec.ReadStoreExportJSON(storeDir, exportcodec.WorkflowJSONFileName); err == nil {
		payload := &types.WorkflowJSONExportResponse{}
		if json.Unmarshal(content, payload) == nil && strings.TrimSpace(payload.WorkflowID) != "" && payload.Workflow != nil {
			return "workflow", nil
		}
	}
	if content, err := exportcodec.ReadStoreExportJSON(storeDir, exportcodec.ScriptJSONFileName); err == nil {
		payload := &types.ScriptJSONExportResponse{}
		if json.Unmarshal(content, payload) == nil && strings.TrimSpace(payload.ScriptID) != "" && payload.Script != nil {
			return "script", nil
		}
	}
	return "", fmt.Errorf("neither valid %s nor %s found in repository", exportcodec.WorkflowJSONFileName, exportcodec.ScriptJSONFileName)
}

// hydrateStoreMetadata 用仓库 HEAD 提交里的导出文件校验内容并回填 store 元数据。
func hydrateStoreMetadata(storeDir string, item *types.Store) error {
	if item == nil {
		return fmt.Errorf("store item is nil")
	}
	storeDir = strings.TrimSpace(storeDir)
	if storeDir == "" {
		return fmt.Errorf("store directory is empty")
	}

	switch strings.ToLower(strings.TrimSpace(item.StoreType)) {
	case "workflow":
		content, err := exportcodec.ReadStoreExportJSON(storeDir, exportcodec.WorkflowJSONFileName)
		if err != nil {
			return err
		}
		payload := &types.WorkflowJSONExportResponse{}
		if err := json.Unmarshal(content, payload); err != nil {
			return err
		}
		if strings.TrimSpace(payload.WorkflowID) == "" || payload.Workflow == nil {
			return fmt.Errorf("invalid workflow.json: workflow_id and workflow are required")
		}
		if strings.TrimSpace(item.StoreID) == "" {
			item.StoreID = strings.TrimSpace(payload.WorkflowID)
		}

		item.Name = firstNonEmptyStoreString(
			storeMapString(payload.Workflow, "name"),
			storeMapString(payload.Workflow, "component_name"),
			item.Name,
		)
		item.Category = firstNonEmptyStoreString(
			storeMapString(payload.Workflow, "category"),
			item.Category,
		)
		item.Img = firstNonEmptyStoreString(
			storeMapString(payload.Workflow, "img"),
			item.Img,
		)
		return nil

	case "script":
		content, err := exportcodec.ReadStoreExportJSON(storeDir, exportcodec.ScriptJSONFileName)
		if err != nil {
			return err
		}
		payload := &types.ScriptJSONExportResponse{}
		if err := json.Unmarshal(content, payload); err != nil {
			return err
		}
		if strings.TrimSpace(payload.ScriptID) == "" || payload.Script == nil {
			return fmt.Errorf("invalid script.json: script_id and script are required")
		}
		if strings.TrimSpace(item.StoreID) == "" {
			item.StoreID = strings.TrimSpace(payload.ScriptID)
		}
		item.Img = firstNonEmptyStoreString(
			storeMapString(payload.Script, "img"),
			item.Img,
		)
		item.Name = firstNonEmptyStoreString(
			storeMapString(payload.Script, "component_name"),
			storeMapString(payload.Script, "name"),
			item.Name,
		)
		item.Category = firstNonEmptyStoreString(
			storeMapString(payload.Script, "category"),
			item.Category,
		)
		return nil
	}

	return fmt.Errorf("unsupported store_type: %s", item.StoreType)
}

func storeMapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func firstNonEmptyStoreString(values ...string) string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" {
			return v
		}
	}
	return ""
}

// storeOpDataError 把 DB / service 错误映射成 AppError。
func storeOpDataError(err error, internalMsg string) error {
	if stderrs.Is(err, gorm.ErrRecordNotFound) {
		return apperrors.NewNotFoundError("record not found")
	}
	var appErr *apperrors.AppError
	if stderrs.As(err, &appErr) {
		return appErr
	}
	return apperrors.NewInternalServerError(internalMsg).WithDetails(err.Error())
}
