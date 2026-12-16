package service

import (
	"context"
	stderrs "errors"
	"os"
	"strings"

	"github.com/biox-dev/gobrave/internal/config"
	apperrors "github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
	transport "github.com/go-git/go-git/v5/plumbing/transport"
)

// PublishStoreRemote 把 store 裸仓库发布到唯一远程源 origin。
//
// 口径与 DownloadStore / ReDownloadStore 一致：HTTP handler
// （internal/handler/store_remote.go）与 Agent 工具
// （internal/container/agent_store_tools.go）共用这里的实现。
//
// 流程：按 ID 或 StoreID 查 store → 校验 store 裸仓库存在 →
// 把 URL 写成唯一远程源 origin（清理其它历史 remote）→ 用配置的代理推送当前分支。
// 同一个地址再次发布仍会继续 push，即「改了组件再发布一次」的主路径。
func (s *storeService) PublishStoreRemote(ctx context.Context, in types.StorePublishRemoteInput) (*types.StorePublishRemoteResult, error) {
	remoteURL := strings.TrimSpace(in.URL)
	if remoteURL == "" {
		return nil, apperrors.NewValidationError("url is required")
	}
	// 只做「地址形态必须是 <owner>/<repo>」的校验，不参与 store 目录命名。
	if _, err := utils.RepoPathFromGitURL(remoteURL); err != nil {
		return nil, apperrors.NewValidationError("invalid git url").WithDetails(err.Error())
	}

	store, err := s.resolveStoreForPublishRemote(ctx, in)
	if err != nil {
		return nil, err
	}

	baseDir := s.storeStorageBaseDir()
	if baseDir == "" {
		return nil, apperrors.NewInternalServerError("storage base dir is not configured")
	}
	storeDir := resolveStoreDir(baseDir, store)
	if storeDir == "" {
		return nil, apperrors.NewInternalServerError("store path is not configured")
	}
	if _, statErr := os.Stat(storeDir); statErr != nil {
		if os.IsNotExist(statErr) {
			// 还没有发布过（目录 / 裸仓库不存在），先发布组件再配置远程。
			return nil, apperrors.NewConflictError("store git repository not found, publish the component first")
		}
		return nil, apperrors.NewInternalServerError("failed to inspect store directory").WithDetails(statErr.Error())
	}

	changed, err := utils.SetStoreRemoteURL(storeDir, remoteURL)
	if err != nil {
		return nil, apperrors.NewInternalServerError("failed to configure store remote").WithDetails(err.Error())
	}

	branch, pushed, pushErr := utils.PushBareRepoToRemote(ctx, storeDir, s.proxySettings(), s.gitCredentials())
	if pushErr != nil {
		if stderrs.Is(pushErr, utils.ErrGitRepoHasNoCommit) {
			return nil, apperrors.NewConflictError("store git repository has no commit, publish the component first")
		}
		if stderrs.Is(pushErr, transport.ErrAuthenticationRequired) || stderrs.Is(pushErr, transport.ErrAuthorizationFailed) {
			return nil, apperrors.NewInternalServerError("failed to push store to remote: remote requires authentication, configure git.access_token (Personal Access Token) in config.yml or set GOBRAVE_GIT_ACCESS_TOKEN").WithDetails(pushErr.Error())
		}
		return nil, apperrors.NewInternalServerError("failed to push store to remote").WithDetails(pushErr.Error())
	}

	upToDate := !pushed
	message := "store pushed to origin"
	switch {
	case changed && upToDate:
		message = "origin updated; store is already up to date"
	case changed:
		message = "origin updated and store pushed"
	case upToDate:
		message = "origin already configured and already up to date"
	}

	return &types.StorePublishRemoteResult{
		ID:        store.ID,
		StoreID:   store.StoreID,
		URL:       remoteURL,
		Branch:    branch,
		Published: true,
		Pushed:    pushed,
		UpToDate:  upToDate,
		Message:   message,
	}, nil
}

// gitCredentials 返回配置中的 https 远端凭据（Personal Access Token）；
// access_token（及环境变量 GOBRAVE_GIT_ACCESS_TOKEN）为空时返回零值，即匿名访问。
func (s *storeService) gitCredentials() utils.GitCredentials {
	token := config.ResolveGitAccessToken(s.cfg)
	if token == "" {
		return utils.GitCredentials{}
	}
	return utils.GitCredentials{
		Username: config.ResolveGitAccessTokenUsername(s.cfg),
		Token:    token,
	}
}

// resolveStoreForPublishRemote 按主键或业务 StoreID 查 store。
func (s *storeService) resolveStoreForPublishRemote(ctx context.Context, in types.StorePublishRemoteInput) (*types.Store, error) {
	if in.ID > 0 {
		store, err := s.storeRepo.GetStoreByID(ctx, in.ID)
		if err != nil {
			return nil, storeOpDataError(err, "failed to get store")
		}
		if store == nil {
			return nil, apperrors.NewNotFoundError("record not found")
		}
		return store, nil
	}

	storeID := strings.TrimSpace(in.StoreID)
	if storeID == "" {
		return nil, apperrors.NewValidationError("store_id is required")
	}
	store, err := s.storeRepo.GetStoreByStoreID(ctx, storeID)
	if err != nil {
		return nil, storeOpDataError(err, "failed to get store")
	}
	if store == nil {
		return nil, apperrors.NewNotFoundError("record not found")
	}
	return store, nil
}
