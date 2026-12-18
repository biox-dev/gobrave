package handler

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	stderrs "errors"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// AnalysisNodeFingerprintResponse 对比数据库中的节点指纹与新渲染出来的指纹。
// 三个摘要分别对应一个文件，便于准确定位哪个文件发生了变化。
type AnalysisNodeFingerprintResponse struct {
	AnalysisNodeID string `json:"analysis_node_id"`

	DBScriptMD5       string `json:"db_script_md5"`
	ComputedScriptMD5 string `json:"computed_script_md5"`
	ScriptChanged     bool   `json:"script_changed"`

	DBParamsMD5       string `json:"db_params_md5"`
	ComputedParamsMD5 string `json:"computed_params_md5"`
	ParamsChanged     bool   `json:"params_changed"`

	DBIOSchemaMD5       string `json:"db_io_schema_md5"`
	ComputedIOSchemaMD5 string `json:"computed_io_schema_md5"`
	IOSchemaChanged     bool   `json:"io_schema_changed"`
}

// GetAnalysisNodeFingerprint godoc
// @Summary      查看分析节点指纹
// @Description  调用 PreparerFingerprinter 重新计算 script_md5 / params_md5 / io_schema_md5，与数据库值对比
// @Tags         分析
// @Produce      json
// @Param        analysisNodeId  path      string  true  "分析节点 ID"
// @Success      200             {object}  handler.AnalysisNodeFingerprintResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/{analysisNodeId}/fingerprint [get]
func (h *AnalysisHandler) GetAnalysisNodeFingerprint(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}
	if h.preparer == nil {
		c.Error(errors.NewInternalServerError("node runtime preparer is not configured"))
		return
	}

	dbScriptMD5 := analysisNode.ScriptMD5
	dbParamsMD5 := analysisNode.ParamsMD5
	dbIOSchemaMD5 := analysisNode.IOSchemaMD5

	// Fingerprint 只做内存渲染并回填 node.ScriptMD5 / node.ParamsMD5 / node.IOSchemaMD5，不触碰工作目录。
	fingerprinter := dagruntime.NewPreparerFingerprinter(h.preparer)
	if err := fingerprinter.Fingerprint(c.Request.Context(), analysisNode); err != nil {
		c.Error(errors.NewInternalServerError("failed to fingerprint analysis node").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, AnalysisNodeFingerprintResponse{
		AnalysisNodeID:      strconv.FormatInt(analysisNode.ID, 10),
		DBScriptMD5:         dbScriptMD5,
		ComputedScriptMD5:   analysisNode.ScriptMD5,
		ScriptChanged:       dbScriptMD5 != analysisNode.ScriptMD5,
		DBParamsMD5:         dbParamsMD5,
		ComputedParamsMD5:   analysisNode.ParamsMD5,
		ParamsChanged:       dbParamsMD5 != analysisNode.ParamsMD5,
		DBIOSchemaMD5:       dbIOSchemaMD5,
		ComputedIOSchemaMD5: analysisNode.IOSchemaMD5,
		IOSchemaChanged:     dbIOSchemaMD5 != analysisNode.IOSchemaMD5,
	})
}

type setAnalysisNodeCacheRequest struct {
	// Cache 为 true 时用当前渲染结果更新 script_md5 / params_md5 / io_schema_md5；
	// 为 false 时清空三个摘要，使节点缓存失效。
	Cache *bool `json:"cache"`
}

// AnalysisNodeCacheResponse 是单个节点手动缓存 / 缓存失效的结果。
type AnalysisNodeCacheResponse struct {
	AnalysisNodeID string `json:"analysis_node_id"`
	Cached         bool   `json:"cached"`
	ScriptMD5      string `json:"script_md5"`
	ParamsMD5      string `json:"params_md5"`
	IOSchemaMD5    string `json:"io_schema_md5"`
}

// AnalysisNodesCacheResponse 是分析流程下全部节点手动缓存 / 缓存失效的结果。
type AnalysisNodesCacheResponse struct {
	AnalysisID string                      `json:"analysis_id"`
	Cached     bool                        `json:"cached"`
	Total      int                         `json:"total"`
	Updated    int                         `json:"updated"`
	Nodes      []AnalysisNodeCacheResponse `json:"nodes"`
}

func (h *AnalysisHandler) applyAnalysisNodeCache(ctx context.Context, node *types.AnalysisNode, cache bool) (*AnalysisNodeCacheResponse, error) {
	if node == nil {
		return nil, fmt.Errorf("analysis node is nil")
	}

	values := map[string]any{
		"script_md5":    "",
		"params_md5":    "",
		"io_schema_md5": "",
	}
	if cache {
		if h.preparer == nil {
			return nil, fmt.Errorf("node runtime preparer is not configured")
		}
		// 与 GetAnalysisNodeFingerprint 同一口径：只在内存渲染并计算三个摘要。
		fingerprinter := dagruntime.NewPreparerFingerprinter(h.preparer)
		if err := fingerprinter.Fingerprint(ctx, node); err != nil {
			return nil, fmt.Errorf("failed to fingerprint analysis node %d: %w", node.ID, err)
		}
		values["script_md5"] = node.ScriptMD5
		values["params_md5"] = node.ParamsMD5
		values["io_schema_md5"] = node.IOSchemaMD5
	} else {
		node.ScriptMD5 = ""
		node.ParamsMD5 = ""
		node.IOSchemaMD5 = ""
	}

	if err := h.analysisRepo.UpdateAnalysisNodeByID(ctx, node.ID, values); err != nil {
		return nil, fmt.Errorf("failed to update analysis node %d: %w", node.ID, err)
	}

	return &AnalysisNodeCacheResponse{
		AnalysisNodeID: strconv.FormatInt(node.ID, 10),
		Cached:         cache,
		ScriptMD5:      node.ScriptMD5,
		ParamsMD5:      node.ParamsMD5,
		IOSchemaMD5:    node.IOSchemaMD5,
	}, nil
}

// SetAnalysisNodeCache godoc
// @Summary      手动设置分析节点缓存
// @Description  cache=true 时重新计算并写入 script_md5 / params_md5 / io_schema_md5；cache=false 时清空三个摘要使缓存失效
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        analysisNodeId  path      string                         true  "分析节点 ID"
// @Param        request         body      handler.setAnalysisNodeCacheRequest  true  "缓存开关"
// @Success      200             {object}  handler.AnalysisNodeCacheResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/{analysisNodeId}/cache [post]
func (h *AnalysisHandler) SetAnalysisNodeCache(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}

	var req setAnalysisNodeCacheRequest
	if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}
	if req.Cache == nil {
		c.Error(errors.NewValidationError("cache (true or false) is required"))
		return
	}

	result, err := h.applyAnalysisNodeCache(c.Request.Context(), analysisNode, *req.Cache)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to update analysis node cache").WithDetails(err.Error()))
		return
	}
	c.JSON(http.StatusOK, result)
}

// SetAnalysisNodesCache godoc
// @Summary      手动设置分析流程全部节点缓存
// @Description  cache=true（默认）时重新计算并写入分析流程下所有节点的三个摘要；cache=false 时清空摘要使缓存失效
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        analysisId  path      string                         true  "分析流程 ID（AnalysisWorkflow 主键）"
// @Param        request     body      handler.setAnalysisNodeCacheRequest  false "缓存开关，默认 true"
// @Success      200         {object}  handler.AnalysisNodesCacheResponse
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/workflow/{analysisId}/cache [post]
func (h *AnalysisHandler) SetAnalysisNodesCache(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisIDParam := strings.TrimSpace(c.Param("analysisId"))
	if analysisIDParam == "" {
		c.Error(errors.NewValidationError("analysisId is required"))
		return
	}
	analysisID, err := strconv.ParseInt(analysisIDParam, 10, 64)
	if err != nil || analysisID <= 0 {
		c.Error(errors.NewValidationError("analysisId must be a positive integer"))
		return
	}

	var req setAnalysisNodeCacheRequest
	if err := c.ShouldBindJSON(&req); err != nil && err != io.EOF {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}
	cache := true
	if req.Cache != nil {
		cache = *req.Cache
	}

	analysisItem, err := h.analysisService.GetAnalysisByID(c.Request.Context(), analysisID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get analysis").WithDetails(err.Error()))
		return
	}

	nodes, err := h.analysisRepo.ListAnalysisNodesByAnalysisID(c.Request.Context(), analysisItem.ID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to list analysis nodes").WithDetails(err.Error()))
		return
	}

	resp := AnalysisNodesCacheResponse{
		AnalysisID: strconv.FormatInt(analysisItem.ID, 10),
		Cached:     cache,
		Total:      len(nodes),
		Nodes:      make([]AnalysisNodeCacheResponse, 0, len(nodes)),
	}
	for _, node := range nodes {
		result, err := h.applyAnalysisNodeCache(c.Request.Context(), node, cache)
		if err != nil {
			c.Error(errors.NewInternalServerError("failed to update analysis node cache").WithDetails(err.Error()))
			return
		}
		resp.Nodes = append(resp.Nodes, *result)
		resp.Updated++
	}

	c.JSON(http.StatusOK, resp)
}

// AnalysisNodeFingerprintListItem 是分析流程下单个节点的三个文件缓存状态。
type AnalysisNodeFingerprintListItem struct {
	AnalysisNodeID string `json:"analysis_node_id"`
	NodeID         string `json:"node_id"`
	Name           string `json:"name"`
	Status         string `json:"status"`

	DBScriptMD5       string `json:"db_script_md5"`
	ComputedScriptMD5 string `json:"computed_script_md5"`
	ScriptChanged     bool   `json:"script_changed"`

	DBParamsMD5       string `json:"db_params_md5"`
	ComputedParamsMD5 string `json:"computed_params_md5"`
	ParamsChanged     bool   `json:"params_changed"`

	DBIOSchemaMD5       string `json:"db_io_schema_md5"`
	ComputedIOSchemaMD5 string `json:"computed_io_schema_md5"`
	IOSchemaChanged     bool   `json:"io_schema_changed"`

	// Error 表示该节点指纹计算失败；单个节点失败不影响其余节点返回。
	Error string `json:"error,omitempty"`
}

// AnalysisNodesFingerprintResponse 是分析流程下全部节点的缓存状态列表。
type AnalysisNodesFingerprintResponse struct {
	AnalysisID string                            `json:"analysis_id"`
	Total      int                               `json:"total"`
	List       []AnalysisNodeFingerprintListItem `json:"list"`
}

// GetAnalysisNodesFingerprint godoc
// @Summary      查看分析流程全部节点缓存状态
// @Description  按 AnalysisWorkflow 主键查询其下所有节点，逐个计算三个摘要并与数据库对比，返回列表
// @Tags         分析
// @Produce      json
// @Param        analysisId  path      string  true  "分析流程 ID（AnalysisWorkflow 主键）"
// @Success      200         {object}  handler.AnalysisNodesFingerprintResponse
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/workflow/{analysisId}/fingerprint [get]
func (h *AnalysisHandler) GetAnalysisNodesFingerprint(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisIDParam := strings.TrimSpace(c.Param("analysisId"))
	if analysisIDParam == "" {
		c.Error(errors.NewValidationError("analysisId is required"))
		return
	}
	analysisID, err := strconv.ParseInt(analysisIDParam, 10, 64)
	if err != nil || analysisID <= 0 {
		c.Error(errors.NewValidationError("analysisId must be a positive integer"))
		return
	}

	analysisItem, err := h.analysisService.GetAnalysisByID(c.Request.Context(), analysisID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get analysis").WithDetails(err.Error()))
		return
	}

	nodes, err := h.analysisRepo.ListAnalysisNodesByAnalysisID(c.Request.Context(), analysisItem.ID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to list analysis nodes").WithDetails(err.Error()))
		return
	}
	if len(nodes) > 0 && h.preparer == nil {
		c.Error(errors.NewInternalServerError("node runtime preparer is not configured"))
		return
	}

	fingerprinter := dagruntime.NewPreparerFingerprinter(h.preparer)
	list := make([]AnalysisNodeFingerprintListItem, 0, len(nodes))
	for _, node := range nodes {
		item := AnalysisNodeFingerprintListItem{
			AnalysisNodeID: strconv.FormatInt(node.ID, 10),
			NodeID:         node.NodeID,
			Name:           node.Name,
			Status:         node.Status.String(),
			DBScriptMD5:    node.ScriptMD5,
			DBParamsMD5:    node.ParamsMD5,
			DBIOSchemaMD5:  node.IOSchemaMD5,
		}
		// Fingerprint 只做内存渲染并回填三个摘要，不触碰工作目录。
		if err := fingerprinter.Fingerprint(c.Request.Context(), node); err != nil {
			item.Error = err.Error()
		} else {
			item.ComputedScriptMD5 = node.ScriptMD5
			item.ComputedParamsMD5 = node.ParamsMD5
			item.ComputedIOSchemaMD5 = node.IOSchemaMD5
			item.ScriptChanged = item.DBScriptMD5 != item.ComputedScriptMD5
			item.ParamsChanged = item.DBParamsMD5 != item.ComputedParamsMD5
			item.IOSchemaChanged = item.DBIOSchemaMD5 != item.ComputedIOSchemaMD5
		}
		list = append(list, item)
	}

	c.JSON(http.StatusOK, AnalysisNodesFingerprintResponse{
		AnalysisID: strconv.FormatInt(analysisItem.ID, 10),
		Total:      len(list),
		List:       list,
	})
}
