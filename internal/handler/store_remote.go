package handler

import (
	"net/http"
	"strings"

	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/types"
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
// 具体流程（查 store、校验仓库、写 origin、带配置代理推送）在 service 层
// （internal/application/service/store_remote.go），与 Agent 工具共用同一实现。
func (h *StoreHandler) PublishStoreRemote(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req publishStoreRemoteRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	result, err := h.storeService.PublishStoreRemote(c.Request.Context(), types.StorePublishRemoteInput{
		StoreID: strings.TrimSpace(req.StoreID),
		URL:     req.URL,
	})
	if err != nil {
		c.Error(err)
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":    result.Message,
		"store_id":   result.StoreID,
		"url":        result.URL,
		"branch":     result.Branch,
		"published":  result.Published,
		"pushed":     result.Pushed,
		"up_to_date": result.UpToDate,
	})
}
