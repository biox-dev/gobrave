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

// storeTmpSuffix 是下载仓库时临时工作目录的后缀（<owner>_<repo>_tmp）。
const storeTmpSuffix = "_tmp"

// DownloadStore 从远程 git 仓库下载一个 store。
//
// 流程：clone 到临时目录（<owner>_<repo>_tmp）→ 校验 workflow.json / script.json →
// 按 publish 的方式 push 进 store 裸仓库并落库。目录已存在时返回冲突错误，提示走 ReDownloadStore。
func (s *storeService) DownloadStore(ctx context.Context, in types.StoreDownloadInput) (*types.StoreDownloadResult, error) {
	repoURL := strings.TrimSpace(in.URL)
	if repoURL == "" {
		return nil, apperrors.NewValidationError("url is required")
	}
	baseDir := s.storeStorageBaseDir()
	if baseDir == "" {
		return nil, apperrors.NewInternalServerError("storage base dir is not configured")
	}

	storeType := strings.ToLower(strings.TrimSpace(in.StoreType))
	if storeType != "workflow" && storeType != "script" {
		return nil, apperrors.NewValidationError("store_type must be workflow or script")
	}

	repoPath, err := utils.RepoPathFromGitURL(repoURL)
	if err != nil {
		return nil, apperrors.NewValidationError("invalid git url").WithDetails(err.Error())
	}
	tagsJSON, err := buildStoreTagsJSON(in.Tags)
	if err != nil {
		return nil, apperrors.NewValidationError("invalid tags").WithDetails(err.Error())
	}

	// 下载源固定对应一个单层 store 目录（<owner>_<repo>）：目录已存在说明该仓库已下载过，
	// 直接返回冲突并提示用 ReDownloadStore 更新。
	pathName := storePathNameFromRepoPath(repoPath)
	storeRoot := utils.GetStoreDir(baseDir)
	storePath := utils.GetWorkflowOrScriptStoreDir(baseDir, pathName)
	storePath, err = utils.SafePathUnderBase(storeRoot, storePath)
	if err != nil {
		return nil, apperrors.NewValidationError("invalid store path").WithDetails(err.Error())
	}
	if exists, statErr := storeDirExists(storePath); statErr != nil {
		return nil, apperrors.NewInternalServerError("failed to inspect store directory").WithDetails(statErr.Error())
	} else if exists {
		return nil, apperrors.NewConflictError("store directory already exists, use ReDownloadStore to update it")
	}

	// ssh 地址必须显式带凭据（go-git 不会像 OpenSSH 那样自动读默认私钥）。
	auth, err := utils.ResolveGitAuth(repoURL)
	if err != nil {
		return nil, apperrors.NewInternalServerError("failed to resolve git credentials").WithDetails(err.Error())
	}

	// 先 clone 到临时工作目录（<owner>_<repo>_tmp），校验通过后再按 publish 的方式发布为 store 裸仓库。
	tmpPath := storePath + storeTmpSuffix
	if err := os.MkdirAll(filepath.Dir(tmpPath), 0o755); err != nil {
		return nil, apperrors.NewInternalServerError("failed to prepare store directory").WithDetails(err.Error())
	}
	if err := os.RemoveAll(tmpPath); err != nil {
		return nil, apperrors.NewInternalServerError("failed to clean temporary directory").WithDetails(err.Error())
	}
	defer os.RemoveAll(tmpPath)

	if _, cloneErr := git.PlainCloneContext(ctx, tmpPath, false, &git.CloneOptions{
		URL:          repoURL,
		Auth:         auth,
		ProxyOptions: s.proxySettings().GitProxyOptions(repoURL),
	}); cloneErr != nil {
		return nil, apperrors.NewInternalServerError("git clone failed").WithDetails(cloneErr.Error())
	}

	storeName := strings.TrimSpace(in.Name)
	if storeName == "" {
		storeName = repoPath
	}
	origin := strings.TrimSpace(in.Origin)
	if origin == "" {
		origin = "remote"
	}
	item := &types.Store{
		StoreType: storeType,
		Name:      storeName,
		Origin:    origin,
		PathName:  pathName,
		Category:  strings.TrimSpace(in.Category),
		Tags:      tagsJSON,
		Img:       strings.TrimSpace(in.Img),
		Log:       fmt.Sprintf("clone %s %s", repoURL, storePath),
	}

	// 校验仓库内容是否符合所选 store_type 的规范，并回填元数据。
	if err := hydrateStoreMetadata(tmpPath, item); err != nil {
		return nil, apperrors.NewValidationError("repository content does not match store_type").WithDetails(err.Error())
	}

	if exists, statErr := storeDirExists(storePath); statErr != nil {
		return nil, apperrors.NewInternalServerError("failed to inspect store directory").WithDetails(statErr.Error())
	} else if exists {
		return nil, apperrors.NewConflictError("store directory already exists, use ReDownloadStore to update it")
	}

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
		StoreID:  item.ID,
		Path:     storePath,
		PathName: item.PathName,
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

// resolveStoreDir 推导 store 的绝对目录：storage.base_dir/store/<path_name>。
func resolveStoreDir(baseDir string, item *types.Store) string {
	if item == nil {
		return ""
	}
	baseDir = strings.TrimSpace(baseDir)
	pathName := strings.TrimSpace(item.PathName)
	if baseDir == "" || pathName == "" {
		return ""
	}
	return utils.GetWorkflowOrScriptStoreDir(baseDir, pathName)
}

// storePathNameFromRepoPath 把 "<owner>/<repo>" 转为单层目录名 "<owner>_<repo>"。
func storePathNameFromRepoPath(repoPath string) string {
	return strings.ReplaceAll(filepath.ToSlash(strings.TrimSpace(repoPath)), "/", "_")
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

func buildStoreTagsJSON(v any) (datatypes.JSON, error) {
	if v == nil {
		return datatypes.JSON([]byte("[]")), nil
	}
	if tags, ok := v.([]string); ok {
		cleaned := make([]string, 0, len(tags))
		for _, tag := range tags {
			if trimmed := strings.TrimSpace(tag); trimmed != "" {
				cleaned = append(cleaned, trimmed)
			}
		}
		v = cleaned
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimSpace(string(b))
	if trimmed == "" || trimmed == "null" {
		return datatypes.JSON([]byte("[]")), nil
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("tags is not valid json")
	}
	return datatypes.JSON(b), nil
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
