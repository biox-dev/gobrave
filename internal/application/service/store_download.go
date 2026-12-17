package service

import (
	"context"
	"encoding/json"
	stderrs "errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/biox-dev/gobrave/internal/config"
	apperrors "github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/exportcodec"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

// storeService 的下载 / 更新能力：
//
// HTTP handler（internal/handler/store.go）与 Agent 工具
// （internal/container/agent_store_tools.go）共用这里的实现，避免两处逻辑漂移。

// DownloadStore 从远程 git 仓库下载一个 store。
//
// 流程：clone 到临时目录 →（目录页地址时只保留 tree/<ref>/<subpath> 子目录内容）→
// 校验 workflow.json / script.json 得到 workflow_id / script_id →
// 按 `<baseDir>/store/<store_id>` 目录 push 进 store 裸仓库并落库。
//
// 支持普通仓库地址，也支持 GitHub / Gitee / GitLab 的目录页地址
// （例如 https://github.com/owner/repo/tree/main/script/<script_id>）：
// 后者只安装该子目录，其余仓库内容与临时目录都会被丢弃。
func (s *storeService) DownloadStore(ctx context.Context, in types.StoreDownloadInput) (*types.StoreDownloadResult, error) {
	repoURL := strings.TrimSpace(in.URL)
	if repoURL == "" {
		return nil, apperrors.NewValidationError("url is required")
	}
	baseDir := s.storeStorageBaseDir()
	if baseDir == "" {
		return nil, apperrors.NewInternalServerError("storage base dir is not configured")
	}

	source, err := utils.ParseRemoteSourceURL(repoURL)
	if err != nil {
		return nil, apperrors.NewValidationError("invalid git url").WithDetails(err.Error())
	}

	storeRoot := utils.GetStoreDir(baseDir)
	if err := os.MkdirAll(storeRoot, 0o755); err != nil {
		return nil, apperrors.NewInternalServerError("failed to prepare store directory").WithDetails(err.Error())
	}

	// 先 clone 到临时工作目录，读导出文件得到 workflow_id / script_id 后再确定 store 目录。
	tmpRoot, err := os.MkdirTemp(storeRoot, ".download-")
	if err != nil {
		return nil, apperrors.NewInternalServerError("failed to prepare temporary directory").WithDetails(err.Error())
	}
	defer os.RemoveAll(tmpRoot)

	workspaceDir, err := s.materializeRemoteSource(ctx, tmpRoot, source, "clone "+repoURL)
	if err != nil {
		return nil, err
	}

	// 根据导出文件内容自动识别 store_type：
	// 存在合法的 workflow.json 判定为 workflow，否则按合法的 script.json 判定为 script。
	storeType, detectErr := detectStoreType(workspaceDir)
	if detectErr != nil {
		return nil, apperrors.NewValidationError("repository content is neither a workflow nor a script store").WithDetails(detectErr.Error())
	}

	item := &types.Store{
		StoreType: storeType,
		Name:      source.RepoPath,
		Tags:      datatypes.JSON([]byte("[]")),
	}

	// 校验仓库内容是否符合 store_type 的规范，并回填 StoreID 等元数据。
	if err := hydrateStoreMetadata(workspaceDir, item); err != nil {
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
	if _, pushErr := utils.PushDirToRepo(ctx, workspaceDir, storePath); pushErr != nil {
		_ = os.RemoveAll(storePath)
		return nil, apperrors.NewInternalServerError("failed to publish repository to store").WithDetails(pushErr.Error())
	}
	// 唯一远程源 origin 指向原始下载源，供 ReDownloadStore 检查更新。
	// 目录页地址也原样保留：ReDownloadStore 会再次解析出 ref / subpath 后重新抽取。
	if _, err := utils.SetStoreRemoteURL(storePath, source.OriginalURL); err != nil {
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

// ReDownloadStore 从 store 裸仓库的唯一远程源 origin 拉取最新提交并刷新元数据。
func (s *storeService) ReDownloadStore(ctx context.Context, storeID int64) (*types.StoreReDownloadResult, error) {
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

	// 系统只操作唯一远程源 origin；未配置时直接返回 400，而不是让 go-git 报底层错误。
	remoteURL := utils.ReadStoreRemoteURL(targetPath)
	if remoteURL == "" {
		return nil, apperrors.NewValidationError("store repository has no origin remote: nothing to update from")
	}

	// 目录页地址（/tree/<ref>[/<subpath>]）不能直接 fetch，需要重新 clone 并只抽取对应子目录。
	if source, parseErr := utils.ParseRemoteSourceURL(remoteURL); parseErr == nil && source.IsTreeSource() {
		return s.reDownloadStoreFromTreeSource(ctx, item, targetPath, source)
	}

	pullErr := utils.FetchBareRepoFromRemote(ctx, targetPath, s.proxySettings(), s.gitCredentials())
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
		UpToDate: upToDate,
	}, nil
}

// materializeRemoteSource 把远程来源整理成一个「只有一个提交」的临时工作区：
//
//   - clone source.CloneURL 到 tmpRoot/repo；
//   - 按 source.Ref 检出分支 / tag / 提交（为空则用默认分支）；
//   - source.SubPath 非空时只取该子目录内容（其余仓库内容不进入工作区）；
//   - 把内容复制到 tmpRoot/workspace（丢弃上游 .git 与历史）后重新 init + commit。
//
// 这样无论是仓库根还是 tree 子目录，产出的工作区都与本地 publish 的 store 同形态。
func (s *storeService) materializeRemoteSource(ctx context.Context, tmpRoot string, source *utils.RemoteSource, commitMessage string) (string, error) {
	if source == nil {
		return "", apperrors.NewValidationError("url is required")
	}

	// ssh 地址必须显式带凭据（go-git 不会像 OpenSSH 那样自动读默认私钥）；https 地址
	// 未内嵌凭据时回退到配置的 Personal Access Token。
	auth, err := utils.ResolveGitAuthWithCredentials(source.CloneURL, s.gitCredentials())
	if err != nil {
		return "", apperrors.NewInternalServerError("failed to resolve git credentials").WithDetails(err.Error())
	}

	clonePath := filepath.Join(tmpRoot, "repo")
	if _, cloneErr := git.PlainCloneContext(ctx, clonePath, false, &git.CloneOptions{
		URL:          source.CloneURL,
		Auth:         auth,
		ProxyOptions: s.proxySettings().GitProxyOptions(source.CloneURL),
	}); cloneErr != nil {
		return "", apperrors.NewInternalServerError("git clone failed").WithDetails(cloneErr.Error())
	}

	if checkoutErr := checkoutGitRef(clonePath, source.Ref); checkoutErr != nil {
		return "", apperrors.NewValidationError("failed to checkout reference").WithDetails(checkoutErr.Error())
	}

	contentDir := clonePath
	if source.SubPath != "" {
		subDir, pathErr := utils.SafePathUnderBase(clonePath, filepath.Join(clonePath, filepath.FromSlash(source.SubPath)))
		if pathErr != nil {
			return "", apperrors.NewValidationError("invalid repository sub path").WithDetails(pathErr.Error())
		}
		info, statErr := os.Stat(subDir)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				return "", apperrors.NewValidationError("path not found in repository").WithDetails(source.SubPath)
			}
			return "", apperrors.NewInternalServerError("failed to inspect repository path").WithDetails(statErr.Error())
		}
		if !info.IsDir() {
			return "", apperrors.NewValidationError("repository path is not a directory").WithDetails(source.SubPath)
		}
		contentDir = subDir
	}

	workspaceDir := filepath.Join(tmpRoot, "workspace")
	if copyErr := copyStoreDirContents(contentDir, workspaceDir); copyErr != nil {
		return "", apperrors.NewInternalServerError("failed to prepare workspace").WithDetails(copyErr.Error())
	}

	repo, repoErr := utils.EnsureGitRepo(workspaceDir)
	if repoErr != nil {
		return "", apperrors.NewInternalServerError("failed to init workspace repository").WithDetails(repoErr.Error())
	}
	name, email := config.ResolveGitIdentity(s.cfg)
	if _, commitErr := utils.CommitAll(repo, commitMessage, utils.GitIdentity{Name: name, Email: email}); commitErr != nil {
		return "", apperrors.NewInternalServerError("failed to commit workspace").WithDetails(commitErr.Error())
	}

	return workspaceDir, nil
}

// reDownloadStoreFromTreeSource 从目录页来源重新抽取内容并更新 store 裸仓库。
//
// 与普通 fetch 路径的区别：来源带 ref / subpath，不能直接拉分支，需要重新 clone 上游、
// 抽取子目录、生成快照提交后再 force push 回 store；内容与 store 当前 HEAD 一致时
// 返回 up_to_date=true 且不产生新提交。
func (s *storeService) reDownloadStoreFromTreeSource(ctx context.Context, item *types.Store, targetPath string, source *utils.RemoteSource) (*types.StoreReDownloadResult, error) {
	tmpRoot, err := os.MkdirTemp(filepath.Dir(targetPath), ".redownload-")
	if err != nil {
		return nil, apperrors.NewInternalServerError("failed to prepare temporary directory").WithDetails(err.Error())
	}
	defer os.RemoveAll(tmpRoot)

	workspaceDir, err := s.materializeRemoteSource(ctx, tmpRoot, source, "sync "+source.OriginalURL)
	if err != nil {
		item.Log = err.Error()
		if updateErr := s.UpdateStore(ctx, item); updateErr != nil {
			return nil, apperrors.NewInternalServerError("failed to download store source and failed to update store info").WithDetails(fmt.Sprintf("download err: %v; update err: %v", err, updateErr))
		}
		return nil, err
	}

	upToDate, cmpErr := sameRepoTree(workspaceDir, targetPath)
	if cmpErr != nil {
		return nil, apperrors.NewInternalServerError("failed to compare store content").WithDetails(cmpErr.Error())
	}
	if !upToDate {
		if _, pushErr := utils.PushDirToRepo(ctx, workspaceDir, targetPath); pushErr != nil {
			item.Log = pushErr.Error()
			if updateErr := s.UpdateStore(ctx, item); updateErr != nil {
				return nil, apperrors.NewInternalServerError("failed to publish repository to store and failed to update store info").WithDetails(fmt.Sprintf("push err: %v; update err: %v", pushErr, updateErr))
			}
			return nil, apperrors.NewInternalServerError("failed to publish repository to store").WithDetails(pushErr.Error())
		}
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
		UpToDate: upToDate,
	}, nil
}

// checkoutGitRef 把工作区检出到指定分支 / tag / 提交；ref 为空时保持默认分支。
func checkoutGitRef(repoPath, ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil
	}

	repo, err := git.PlainOpen(repoPath)
	if err != nil {
		return err
	}
	wt, err := repo.Worktree()
	if err != nil {
		return err
	}

	if _, err := repo.Reference(plumbing.NewBranchReferenceName(ref), true); err == nil {
		return wt.Checkout(&git.CheckoutOptions{
			Branch: plumbing.NewBranchReferenceName(ref),
			Force:  true,
		})
	}
	if tagRef, err := repo.Reference(plumbing.NewTagReferenceName(ref), true); err == nil {
		hash := tagRef.Hash()
		if tagObj, tagErr := repo.TagObject(hash); tagErr == nil {
			hash = tagObj.Target
		}
		return wt.Checkout(&git.CheckoutOptions{Hash: hash, Force: true})
	}

	hash, revErr := repo.ResolveRevision(plumbing.Revision(ref))
	if revErr != nil {
		return fmt.Errorf("reference %q not found: %w", ref, revErr)
	}
	return wt.Checkout(&git.CheckoutOptions{Hash: *hash, Force: true})
}

// sameRepoTree 判断两个仓库 HEAD 提交的 tree 是否完全一致（文件内容、路径与权限）。
func sameRepoTree(a, b string) (bool, error) {
	hashA, err := repoHeadTreeHash(a)
	if err != nil {
		return false, err
	}
	hashB, err := repoHeadTreeHash(b)
	if err != nil {
		return false, err
	}
	return hashA == hashB, nil
}

// repoHeadTreeHash 返回仓库 HEAD 提交的 tree hash。
func repoHeadTreeHash(repoPath string) (plumbing.Hash, error) {
	repo, err := git.PlainOpen(repoPath)
	if err != nil {
		return plumbing.ZeroHash, err
	}
	head, err := repo.Head()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		return plumbing.ZeroHash, err
	}
	tree, err := commit.Tree()
	if err != nil {
		return plumbing.ZeroHash, err
	}
	return tree.Hash, nil
}

// copyStoreDirContents 把 srcDir 下的内容递归复制到 dstDir（忽略任意层级的 .git 目录），
// 保留文件权限位与符号链接。
func copyStoreDirContents(srcDir, dstDir string) error {
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == ".git" {
			continue
		}
		srcPath := filepath.Join(srcDir, entry.Name())
		dstPath := filepath.Join(dstDir, entry.Name())
		info, infoErr := entry.Info()
		if infoErr != nil {
			return infoErr
		}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, linkErr := os.Readlink(srcPath)
			if linkErr != nil {
				return linkErr
			}
			if symlinkErr := os.Symlink(target, dstPath); symlinkErr != nil {
				return symlinkErr
			}
		case info.IsDir():
			if dirErr := copyStoreDirContents(srcPath, dstPath); dirErr != nil {
				return dirErr
			}
		default:
			if fileErr := copyStoreFile(srcPath, dstPath, info.Mode().Perm()); fileErr != nil {
				return fileErr
			}
		}
	}
	return nil
}

// copyStoreFile 复制单个普通文件并保留权限位。
func copyStoreFile(srcPath, dstPath string, perm os.FileMode) error {
	src, err := os.Open(srcPath)
	if err != nil {
		return err
	}
	defer src.Close()

	dst, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, copyErr := io.Copy(dst, src); copyErr != nil {
		_ = dst.Close()
		return copyErr
	}
	return dst.Close()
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
