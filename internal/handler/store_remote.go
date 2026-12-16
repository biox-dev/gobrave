package handler

import (
	stderrs "errors"
	"net/http"
	"os"
	"strings"

	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
)

// publishStoreRemoteRequest 是「发布到远程」的入参。
//
// StoreID 是 store 业务标识（workflow_id / script_id）；URL 会被写成 store 裸仓库
// 唯一远程源 origin 的地址（覆盖旧值），不写入数据库。
type publishStoreRemoteRequest struct {
	StoreID string `json:"store_id"`
	URL     string `json:"url"`
}

// PublishStoreRemote 把 store 发布到唯一远程源 origin。
//
// 约定每个 store 只有一个远程源：这里把 url 写成 origin（清理其它历史 remote），
// 再把 store 裸仓库当前分支 force push 到 origin。同一个地址再次发布仍会继续 push，
// 即「改了组件再发布一次」的主路径。
func (h *StoreHandler) PublishStoreRemote(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req publishStoreRemoteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}
	storeID := strings.TrimSpace(req.StoreID)
	if storeID == "" {
		c.Error(errors.NewValidationError("store_id is required"))
		return
	}

	remoteURL := strings.TrimSpace(req.URL)
	if remoteURL == "" {
		c.Error(errors.NewValidationError("url is required"))
		return
	}
	// 这里只用它做「地址形态必须是 <owner>/<repo>」的校验，不参与 store 目录命名。
	if _, err := repoPathFromGitURL(remoteURL); err != nil {
		c.Error(errors.NewValidationError("invalid git url").WithDetails(err.Error()))
		return
	}

	store, err := h.storeService.GetStoreByStoreID(c.Request.Context(), storeID)
	if err != nil {
		handleDataError(c, err, "failed to get store")
		return
	}

	storeDir := resolveStoreDir(h.cfg, store)
	if storeDir == "" {
		c.Error(errors.NewInternalServerError("store path is not configured"))
		return
	}
	if _, statErr := os.Stat(storeDir); statErr != nil {
		if os.IsNotExist(statErr) {
			// 还没有发布过（目录/裸仓库不存在），先发布组件再配置远程。
			c.Error(errors.NewConflictError("store git repository not found, publish the component first"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to inspect store directory").WithDetails(statErr.Error()))
		return
	}

	changed, err := utils.SetStoreRemoteURL(storeDir, remoteURL)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to configure store remote").WithDetails(err.Error()))
		return
	}

	proxy := utils.ProxySettings{}
	if h.cfg != nil {
		proxy = utils.ProxySettings{}.FromConfig(h.cfg.Proxy)
	}
	branch, pushed, pushErr := utils.PushBareRepoToRemote(c.Request.Context(), storeDir, proxy)
	if pushErr != nil {
		if stderrs.Is(pushErr, utils.ErrGitRepoHasNoCommit) {
			c.Error(errors.NewConflictError("store git repository has no commit, publish the component first"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to push store to remote").WithDetails(pushErr.Error()))
		return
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

	c.JSON(http.StatusOK, gin.H{
		"message":    message,
		"store_id":   store.StoreID,
		"url":        remoteURL,
		"branch":     branch,
		"published":  true,
		"pushed":     pushed,
		"up_to_date": upToDate,
	})
}
