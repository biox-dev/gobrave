package handler

import (
	"context"
	"net/http"
	"strings"
	"time"

	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	agentinterfaces "github.com/biox-dev/gobrave/internal/agent/types/interface"
	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/gin-gonic/gin"
)

// SessionResourceHandler 提供会话结果（脚本 / 工作流 / 分析节点 / 分析运行 / 项目报告 / 计划）的查询接口。
//
// 脚本 / 工作流 / 分析节点 / 分析运行 / 项目报告 / 计划来自 agent_session_resources 关联表。资源名称在返回时
// 按主键补全；资源已被删除时名称留空，但记录仍返回，便于前端提示「资源已不存在」而不是静默丢失。
type SessionResourceHandler struct {
	sessions     agentinterfaces.SessionService
	resources    agentinterfaces.SessionResourceService
	workflowSvc  interfaces.WorkflowService
	analysisRepo interfaces.AnalysisRepository
	// plans 补全计划（agent_plans）的展示名。
	plans agentinterfaces.PlanService
	// projects 用于会话可见性判断：会话按项目隔离，项目成员都能查看。
	projects interfaces.ProjectService
	// cfg 提供 storage.base_dir，用于定位会话工作目录与报告正文文件。
	cfg *config.Config
}

// NewSessionResourceHandler 创建会话资源处理器。
func NewSessionResourceHandler(
	sessions agentinterfaces.SessionService,
	resources agentinterfaces.SessionResourceService,
	workflowSvc interfaces.WorkflowService,
	analysisRepo interfaces.AnalysisRepository,
	plans agentinterfaces.PlanService,
	projects interfaces.ProjectService,
	cfg *config.Config,
) *SessionResourceHandler {
	return &SessionResourceHandler{
		sessions:     sessions,
		resources:    resources,
		workflowSvc:  workflowSvc,
		analysisRepo: analysisRepo,
		plans:        plans,
		projects:     projects,
		cfg:          cfg,
	}
}

// sessionResourceItem 是会话结果列表项。
//
// ID 是 agent_session_resources 关联行的主键（不是资源 ID）：前端「取消关联」时
// 按它删除关联行，ResourceID 仍然用于打开对应资源。
//
// CreatedAt 是「会话 ↔ 资源」关联建立的时间（后端按它升序排序）；
// UpdatedAt 是资源自身的最后修改时间（资源已删除时回退为关联行的更新时间），
// 前端据此展示「更新于 x 分钟前」，资源不存在时省略该字段。
type sessionResourceItem struct {
	ID           int64      `json:"id,string"`
	ResourceID   int64      `json:"resource_id,string"`
	ResourceType string     `json:"resource_type"`
	Name         string     `json:"name"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
}

// ListSessionResources godoc
// @Summary      查询会话关联的资源
// @Description  按资源类型返回当前用户的某个会话产生 / 修改过的结果（脚本 / 工作流 / 分析节点 / 分析运行 / 项目报告）
// @Tags         Agent
// @Produce      json
// @Param        session_id     query     string  true  "会话 ID"
// @Param        resource_type  query     string  true  "资源类型：script / workflow / analysis_node / analysis / project_report / plan"
// @Success      200  {object}  map[string]interface{}
// @Failure      400  {object}  errors.AppError
// @Failure      401  {object}  errors.AppError
// @Failure      403  {object}  errors.AppError
// @Failure      404  {object}  errors.AppError
// @Security     Bearer
// @Router       /agent/session/resources [get]
func (h *SessionResourceHandler) ListSessionResources(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	sessionID, err := parseAgentID(c.Query("session_id"))
	if err != nil || sessionID <= 0 {
		c.Error(errors.NewValidationError("invalid session_id"))
		return
	}
	resourceType := agenttypes.SessionResourceType(strings.TrimSpace(c.Query("resource_type")))
	if !resourceType.Valid() {
		c.Error(errors.NewValidationError("invalid resource_type; expected script / workflow / analysis_node / analysis / project_report / plan"))
		return
	}

	ctx := c.Request.Context()
	session, err := h.sessions.Get(ctx, sessionID)
	if err != nil {
		handleAgentError(c, err, "failed to get session")
		return
	}
	// 可见性校验：会话按项目共享，项目成员都能查看；非项目成员返回 403。
	if err := ensureProjectAccessible(ctx, h.projects, session.ProjectID, userID); err != nil {
		c.Error(err)
		return
	}

	rows, err := h.resources.List(ctx, sessionID, resourceType)
	if err != nil {
		handleAgentError(c, err, "failed to list session resources")
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": h.buildItems(ctx, rows)})
}

// sessionResourceGroups 是按资源类型分组的会话结果。
//
// 每个分组始终返回数组（无结果时为 `[]`），前端一次请求即可拿到全部分区的内容。
type sessionResourceGroups struct {
	Script        []sessionResourceItem `json:"script"`
	Workflow      []sessionResourceItem `json:"workflow"`
	AnalysisNode  []sessionResourceItem `json:"analysis_node"`
	Analysis      []sessionResourceItem `json:"analysis"`
	ProjectReport []sessionResourceItem `json:"project_report"`
	Plan          []sessionResourceItem `json:"plan"`
}

// ListAllSessionResources godoc
// @Summary      一次查询会话关联的全部资源（按类型分组）
// @Description  返回当前用户的某个会话产生 / 修改过的全部结果，并按资源类型分组
// @Tags         Agent
// @Produce      json
// @Param        session_id  query     string  true  "会话 ID"
// @Success      200  {object}  map[string]interface{}
// @Failure      400  {object}  errors.AppError
// @Failure      401  {object}  errors.AppError
// @Failure      403  {object}  errors.AppError
// @Failure      404  {object}  errors.AppError
// @Security     Bearer
// @Router       /agent/session/resources/all [get]
func (h *SessionResourceHandler) ListAllSessionResources(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	sessionID, err := parseAgentID(c.Query("session_id"))
	if err != nil || sessionID <= 0 {
		c.Error(errors.NewValidationError("invalid session_id"))
		return
	}

	ctx := c.Request.Context()
	session, err := h.sessions.Get(ctx, sessionID)
	if err != nil {
		handleAgentError(c, err, "failed to get session")
		return
	}
	// 可见性校验：会话按项目共享，项目成员都能查看；非项目成员返回 403。
	if err := ensureProjectAccessible(ctx, h.projects, session.ProjectID, userID); err != nil {
		c.Error(err)
		return
	}

	groups := sessionResourceGroups{
		Script:        []sessionResourceItem{},
		Workflow:      []sessionResourceItem{},
		AnalysisNode:  []sessionResourceItem{},
		Analysis:      []sessionResourceItem{},
		ProjectReport: []sessionResourceItem{},
		Plan:          []sessionResourceItem{},
	}

	// 关联表一次查出所有类型，避免前端按类型发多次请求。
	rows, err := h.resources.ListBySession(ctx, sessionID)
	if err != nil {
		handleAgentError(c, err, "failed to list session resources")
		return
	}
	for _, item := range h.buildItems(ctx, rows) {
		switch agenttypes.SessionResourceType(item.ResourceType) {
		case agenttypes.SessionResourceTypeScript:
			groups.Script = append(groups.Script, item)
		case agenttypes.SessionResourceTypeWorkflow:
			groups.Workflow = append(groups.Workflow, item)
		case agenttypes.SessionResourceTypeAnalysisNode:
			groups.AnalysisNode = append(groups.AnalysisNode, item)
		case agenttypes.SessionResourceTypeAnalysis:
			groups.Analysis = append(groups.Analysis, item)
		case agenttypes.SessionResourceTypeProjectReport:
			groups.ProjectReport = append(groups.ProjectReport, item)
		case agenttypes.SessionResourceTypePlan:
			groups.Plan = append(groups.Plan, item)
		}
	}

	c.JSON(http.StatusOK, gin.H{"data": groups})
}

// buildItems 把关联记录转换成返回项，并按资源主键补全展示名与资源更新时间。
func (h *SessionResourceHandler) buildItems(ctx context.Context, rows []agenttypes.SessionResource) []sessionResourceItem {
	items := make([]sessionResourceItem, 0, len(rows))
	for _, row := range rows {
		name, updatedAt := h.resolveMeta(ctx, row.ResourceType, row.ResourceID)
		if updatedAt == nil && !row.UpdatedAt.IsZero() {
			// 资源已被删除（或读取失败）时，退回关联行自己的更新时间，
			// 至少还能给前端一个可展示的时间。
			rowUpdated := row.UpdatedAt
			updatedAt = &rowUpdated
		}
		items = append(items, sessionResourceItem{
			ID:           row.ID,
			ResourceID:   row.ResourceID,
			ResourceType: string(row.ResourceType),
			Name:         name,
			CreatedAt:    row.CreatedAt,
			UpdatedAt:    updatedAt,
		})
	}
	return items
}

// resolveMeta 按资源类型补全展示名与资源自身的最后修改时间。
// 资源已删除或读取失败时返回 "" / nil，由调用方决定回退值。
func (h *SessionResourceHandler) resolveMeta(ctx context.Context, resourceType agenttypes.SessionResourceType, resourceID int64) (string, *time.Time) {
	switch resourceType {
	case agenttypes.SessionResourceTypeScript:
		if h.workflowSvc == nil {
			return "", nil
		}
		if script, err := h.workflowSvc.GetScriptByID(ctx, resourceID); err == nil && script != nil {
			return script.Name, nonZeroTime(script.UpdatedAt)
		}
	case agenttypes.SessionResourceTypeWorkflow:
		if h.workflowSvc == nil {
			return "", nil
		}
		if workflow, err := h.workflowSvc.GetWorkflowByID(ctx, resourceID); err == nil && workflow != nil {
			return workflow.Name, nonZeroTime(workflow.UpdatedAt)
		}
	case agenttypes.SessionResourceTypeAnalysisNode:
		if h.analysisRepo == nil {
			return "", nil
		}
		if node, err := h.analysisRepo.GetAnalysisNodeByID(ctx, resourceID); err == nil && node != nil {
			return node.Name, nonZeroTime(node.UpdatedAt)
		}
	case agenttypes.SessionResourceTypeAnalysis:
		if h.analysisRepo == nil {
			return "", nil
		}
		if analysis, err := h.analysisRepo.GetAnalysisByID(ctx, resourceID); err == nil && analysis != nil {
			return strings.TrimSpace(analysis.Name), nonZeroTime(analysis.UpdatedAt)
		}
	case agenttypes.SessionResourceTypeProjectReport:
		if h.projects == nil {
			return "", nil
		}
		if report, err := h.projects.GetProjectReportByID(ctx, resourceID); err == nil && report != nil {
			return strings.TrimSpace(report.Title), nonZeroTime(report.UpdatedAt)
		}
	case agenttypes.SessionResourceTypePlan:
		if h.plans == nil {
			return "", nil
		}
		if plan, err := h.plans.Get(ctx, resourceID); err == nil && plan != nil {
			return strings.TrimSpace(plan.Title), nonZeroTime(plan.UpdatedAt)
		}
	}
	return "", nil
}

// nonZeroTime 把零值时间转成 nil，配合 `json:"updated_at,omitempty"` 省略空时间。
func nonZeroTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// sessionResourceUnlinkBody 是「取消会话资源关联」的请求体。
//
// ID 是 agent_session_resources 关联行主键（列表返回项里的 id），不是资源 ID。
type sessionResourceUnlinkBody struct {
	ID string `json:"id" binding:"required"`
}

// UnlinkSessionResource godoc
// @Summary      删除一条会话资源关联
// @Description  按关联行 ID 删除「会话 ↔ 资源」关联；只删关联，不删除脚本 / 工作流 / 分析等资源本身。
// @Description  关联所属会话须对当前用户可见（项目成员）。
// @Tags         Agent
// @Accept       json
// @Produce      json
// @Param        request  body      handler.sessionResourceUnlinkBody  true  "关联行 ID"
// @Success      200      {object}  gin.H
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      403      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Security     Bearer
// @Router       /agent/session/resources/unlink [post]
func (h *SessionResourceHandler) UnlinkSessionResource(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var body sessionResourceUnlinkBody
	if err := c.ShouldBindJSON(&body); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}
	id, err := parseAgentID(body.ID)
	if err != nil || id <= 0 {
		c.Error(errors.NewValidationError("invalid id"))
		return
	}

	ctx := c.Request.Context()
	// 先按关联行拿到会话，再做项目可见性校验，避免越权删除其它项目的会话结果。
	row, err := h.resources.Get(ctx, id)
	if err != nil {
		handleAgentError(c, err, "failed to load session resource")
		return
	}
	if row == nil {
		c.Error(errors.NewNotFoundError("record not found"))
		return
	}
	session, err := h.sessions.Get(ctx, row.SessionID)
	if err != nil {
		handleAgentError(c, err, "failed to get session")
		return
	}
	if err := ensureProjectAccessible(ctx, h.projects, session.ProjectID, userID); err != nil {
		c.Error(err)
		return
	}

	if err := h.resources.Unlink(ctx, id); err != nil {
		handleAgentError(c, err, "failed to unlink session resource")
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "id": body.ID})
}
