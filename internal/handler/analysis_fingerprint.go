package handler

import (
	"net/http"
	"strconv"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/gin-gonic/gin"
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
