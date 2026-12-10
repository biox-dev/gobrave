package handler

import (
	"context"
	"encoding/csv"
	"encoding/json"
	stderrs "errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/biox-dev/gobrave/internal/analysisform"
	"github.com/biox-dev/gobrave/internal/compiler"
	"github.com/biox-dev/gobrave/internal/config"
	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/prepare"
	scheduler "github.com/biox-dev/gobrave/internal/dag/scheduler"
	"github.com/biox-dev/gobrave/internal/errors"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/manager"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

type AnalysisHandler struct {
	analysisService  interfaces.AnalysisService
	projectService   interfaces.ProjectService
	projectRepo      interfaces.ProjectRepository
	workflowService  interfaces.WorkflowService
	dataService      interfaces.DataService
	containerService interfaces.ContainerService
	containerRepo    interfaces.ContainerRepository
	containerManager *manager.ContainerManager
	analysisRepo     interfaces.AnalysisRepository
	// schedulers resolves the orchestrator that owns an analysis from its
	// persisted analysis.scheduler_mode, so save / stop / snapshot never hardcode a
	// specific scheduler.
	schedulers       *scheduler.Registry
	nodeOrchestrator interfaces.NodeOrchestrator
	aiSummaryRepo    interfaces.AISummaryRepository
	preparer         prepare.NodeRuntimePreparer
	config           *config.Config
}

type EditParamsV2Response struct {
	Name           string                 `json:"name"`
	IsReport       bool                   `json:"is_report"`
	CacheType      int                    `json:"cache_type"`
	AnalysisID     string                 `json:"analysis_id"`
	WorkflowID     int64                  `json:"workflow_id,string"`
	Status         string                 `json:"status"`
	ServerStatus   string                 `json:"server_status"`
	RequestParam   map[string]interface{} `json:"request_param"`
	AnalysisResult map[string]interface{} `json:"analysis_result"`
	FormJSON       []interface{}          `json:"formJson"`
}

type EditNodeParamsResponse struct {
	// AnalysisName 是节点所属分析运行的名称（nextflow.analysis_name）。
	AnalysisName string `json:"analysis_name"`
	// Name 是节点自身的名称（analysis_nodes.node_name）。
	Name           string                 `json:"name"`
	ScriptID       int64                  `json:"script_id,string"`
	IsReport       bool                   `json:"is_report"`
	CacheType      int                    `json:"cache_type"`
	AnalysisID     int64                  `json:"analysis_id,string"`
	AnalysisNodeID string                 `json:"analysis_node_id"`
	Status         string                 `json:"status"`
	ServerStatus   string                 `json:"server_status"`
	RequestParam   map[string]interface{} `json:"request_param"`
	AnalysisResult map[string]interface{} `json:"analysis_result"`
	FormJSON       []interface{}          `json:"formJson"`
}

type VisualizationResultResponse struct {
	Images []map[string]interface{} `json:"images"`
	Tables []map[string]interface{} `json:"tables"`
	HTMLs  []map[string]interface{} `json:"htmls"`
}

type VisualizationNodeFileResponse struct {
	Node         map[string]interface{}      `json:"node"`
	Result       VisualizationResultResponse `json:"result"`
	Status       string                      `json:"status"`
	ServerStatus string                      `json:"server_status"`
	Summaries    []*types.AISummary          `json:"summaries"`
}

type VisualizationNodeTreeItem struct {
	ScriptID   string                `json:"script_id,string"`
	ScriptName string                `json:"script_name"`
	Children   []*types.AnalysisNode `json:"children"`
}

type VisualizationNodeTreeResponse struct {
	AnalysisID string                      `json:"analysis_id"`
	Name       string                      `json:"name"`
	RelationID string                      `json:"workflow_id"`
	Result     []VisualizationNodeTreeItem `json:"result"`
}

// runtimeSnapshotRequest 兼容 Python RuntimeScheduleQuery，仅需 analysis_id。
// analysis_id 支持数字主键（analysis 表 ID）或 analysis_id(UUID) 字符串。
type runtimeSnapshotRequest struct {
	AnalysisID string `json:"analysis_id"`
}

// runtimeSnapshotResponse 兼容 Python POST /analysis-runtime/snapshot 返回结构。
type runtimeSnapshotResponse struct {
	AnalysisID        string                     `json:"analysis_id"`
	TotalNodes        int                        `json:"total_nodes"`
	StatusCount       map[string]int             `json:"status_count"`
	CompletedCount    int                        `json:"completed_count"`
	CompletionPercent int                        `json:"completion_percent"`
	ReadyCount        int                        `json:"ready_count"`
	RunningCount      int                        `json:"running_count"`
	IsFinished        bool                       `json:"is_finished"`
	RunningInfo       *interfaces.DagRunningInfo `json:"running_info"`
	Status            string                     `json:"status"`
	IsCache           bool                       `json:"is_cache"`
	ServerStatus      string                     `json:"server_status"`
	// WorkflowID / WorkflowName 便于前端把预览与工作流实体关联（概览页标题 / 跳转）。
	WorkflowID   string `json:"workflow_id"`
	WorkflowName string `json:"workflow_name"`
	// DagDefinition 是工作流可视化 DAG（同 /tools/get-workflow-vis 的结构），
	// 并按 analysis_nodes 的运行时状态为每个节点补充 runtime 字段
	// （job 列表 + 状态计数），供前端像 Galaxy 一样直接渲染运行态画布。
	DagDefinition map[string]any `json:"dag_definition"`
}

// workflowNodeRuntimeJob 是 DAG 节点下单个运行时 job（analysis_nodes 的一行）。
// 只挑选可视化需要的字段，避免把 resolved_inputs 等大对象带到快照接口。
type workflowNodeRuntimeJob struct {
	AnalysisNodeID string     `json:"analysis_node_id"`
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	SampleID       string     `json:"sample_id,omitempty"`
	Status         string     `json:"status"`
	ServerStatus   string     `json:"server_status,omitempty"`
	CacheHit       bool       `json:"cache_hit"`
	ExitCode       int        `json:"exit_code"`
	ErrorMessage   string     `json:"error_message,omitempty"`
	JobID          string     `json:"job_id,omitempty"`
	PID            int        `json:"pid,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
}

// workflowNodeRuntime 是 DAG 节点聚合后的运行态：一个 workflow 节点可能因 scatter
// 展开成多个 analysis_nodes，这里用 jobs + status_count 表达「正在运行 / 已完成 / 失败」等。
type workflowNodeRuntime struct {
	// Status 是聚合状态，取值同 analysis_nodes.status（running/done/failed/...）。
	Status         string                   `json:"status"`
	Total          int                      `json:"total"`
	CompletedCount int                      `json:"completed_count"`
	RunningCount   int                      `json:"running_count"`
	FailedCount    int                      `json:"failed_count"`
	StatusCount    map[string]int           `json:"status_count"`
	Jobs           []workflowNodeRuntimeJob `json:"jobs"`
}

// runtimeStatusKeys 对齐 Python RUNTIME_STATUS_KEYS，保证前端始终拿到固定的状态桶。
var runtimeStatusKeys = []string{
	dagruntime.StatusPending,
	dagruntime.StatusReady,
	dagruntime.StatusSubmitted,
	dagruntime.StatusRunning,
	dagruntime.StatusDone,
	dagruntime.StatusFailed,
	dagruntime.StatusCached,
}

type listAnalysisTreeRequest struct {
	types.AnalysisQuey
}

type listAnalysisTreeChild struct {
	Title              string `json:"title"`
	Type               string `json:"type"`
	Key                string `json:"key"`
	AnalysisID         string `json:"analysis_id"`
	RelationID         string `json:"workflow_id"`
	RelationName       string `json:"relation_name"`
	RelationType       string `json:"relation_type"`
	JobStatus          string `json:"job_status"`
	ServerStatus       string `json:"server_status"`
	RelationOrderIndex int    `json:"relation_order_index"`
}

type listAnalysisTreeParent struct {
	Title    string                  `json:"title"`
	Key      string                  `json:"key"`
	Type     string                  `json:"type"`
	Children []listAnalysisTreeChild `json:"children"`
}

// analysisControllerRequest 是流程分析 / 脚本节点保存入口的统一请求体。
//
// request_param 只承载分析参数；工作流、脚本、节点、名称、缓存策略等分析元数据
// 一律走顶层字段，避免污染落库的 request_param。
type analysisControllerRequest struct {
	RequestParam map[string]interface{} `json:"request_param" binding:"required"`
	// AnalysisID 是更新已有分析时的主键；为空表示新建（由后端生成）。
	AnalysisID int64ID `json:"analysis_id"`
	// WorkflowID 是工作流主键（pipeline_components_relation.id），仅流程分析需要。
	WorkflowID int64ID `json:"workflow_id"`
	// ScriptID 是脚本主键，仅脚本节点需要；更新已有节点时以节点记录为准。
	ScriptID int64ID `json:"script_id"`
	// AnalysisNodeID 是更新已有脚本节点时的节点主键。
	AnalysisNodeID int64ID `json:"analysis_node_id"`
	// Name 是分析 / 节点名称（落库到 analysis_name / node_name）。
	Name string `json:"name"`
	// CacheType 是缓存策略，仅流程分析使用（analysis.cache_type）。
	CacheType int `json:"cache_type"`
	// Executor 是脚本节点的执行器，为空时按 local 处理。
	Executor string `json:"executor"`
	// Scheduler selects which registered orchestrator advances this analysis. It
	// is persisted as analysis.scheduler_mode; empty falls back to
	// types.DefaultSchedulerMode (dynamic).
	Scheduler string `json:"scheduler"`
	Save      bool   `json:"save"`
	IsSubmit  bool   `json:"is_submit"`
	IsReport  bool   `json:"is_report"`
}

// compileParams 返回编译期参数：request_param 原样 + 分析名称。
//
// analysis_name 只用于编译期实例命名（见 compiler 的 expand 阶段），
// 不写回 request_param，保证落库的分析参数保持纯净。
func (r analysisControllerRequest) compileParams() map[string]any {
	params := cloneAnyMapForNode(r.RequestParam)
	if name := strings.TrimSpace(r.Name); name != "" {
		params["analysis_name"] = name
	}
	return params
}

type analysisNodeByProjectPageRequest struct {
	types.Pagination
	ScriptID   int64 `json:"script_id,string"`
	AnalysisID int64 `json:"analysis_id,string"`
	// SessionID 只返回指定 Agent 会话创建的节点（0 表示不过滤）。
	SessionID int64 `json:"session_id,string"`
}

type analysisByProjectPageRequest struct {
	types.Pagination
	Query types.AnalysisQuey `json:"query"`
}

func NewAnalysisHandler(
	analysisService interfaces.AnalysisService,
	projectService interfaces.ProjectService,
	projectRepo interfaces.ProjectRepository,
	workflowService interfaces.WorkflowService,
	dataService interfaces.DataService,
	containerService interfaces.ContainerService,
	containerRepo interfaces.ContainerRepository,
	containerManager *manager.ContainerManager,
	analysisRepo interfaces.AnalysisRepository,
	schedulers *scheduler.Registry,
	nodeOrchestrator interfaces.NodeOrchestrator,
	preparer prepare.NodeRuntimePreparer,
	aiSummaryRepo interfaces.AISummaryRepository,
	cfg *config.Config,
) *AnalysisHandler {
	return &AnalysisHandler{
		analysisService:  analysisService,
		projectService:   projectService,
		workflowService:  workflowService,
		dataService:      dataService,
		containerService: containerService,
		containerRepo:    containerRepo,
		containerManager: containerManager,
		analysisRepo:     analysisRepo,
		projectRepo:      projectRepo,
		schedulers:       schedulers,
		nodeOrchestrator: nodeOrchestrator,
		aiSummaryRepo:    aiSummaryRepo,
		preparer:         preparer,
		config:           cfg,
	}
}

func (h *AnalysisHandler) ParseParams(c *gin.Context) {
	var req analysisControllerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}
	if req.RequestParam == nil {
		c.Error(errors.NewValidationError("request_param is required and must be an object"))
		return
	}
	// workflow_id 是工作流 int64 主键（pipeline_components_relation.id）。
	workflowID := int64(req.WorkflowID)
	if workflowID <= 0 {
		c.Error(errors.NewValidationError("workflow_id is required and must be a positive integer"))
		return
	}
	analysisID := int64(req.AnalysisID)

	formJSONWrap, err := h.workflowService.GetFormJSONByWorkflowID(c.Request.Context(), workflowID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get form JSON").WithDetails(err.Error()))
		return
	}
	dagDefinition, err := h.workflowService.GetWorkflowVisByWorkflowID(c.Request.Context(), workflowID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get workflow visualization").WithDetails(err.Error()))
		return
	}
	parseAnalysisResult, err := analysisform.BuildParseAnalysisResult(c.Request.Context(), h.dataService, req.RequestParam, formJSONWrap, strings.TrimSpace(req.Name))
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to build parse analysis result").WithDetails(err.Error()))
		return
	}

	runtimeDAG, err := compiler.BuildRuntimeTasks(analysisID, parseAnalysisResult, req.compileParams(), dagDefinition)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to compile runtime dag").WithDetails(err.Error()))
		return
	}

	// 调试产物：把本次解析 / 编译的入参与结果落盘，便于排查参数解析问题。
	debugKey := "preview"
	if analysisID > 0 {
		debugKey = strconv.FormatInt(analysisID, 10)
	}
	parseDebugDir := filepath.Join("parse_analysis_result", debugKey)
	h.dumpDebugJSON(parseDebugDir, "input.json", map[string]interface{}{
		"request_param": req.RequestParam,
		"form_json":     formJSONWrap,
	})
	h.dumpDebugJSON(parseDebugDir, "result.json", parseAnalysisResult)
	h.dumpDebugJSON(parseDebugDir, "dag_definition.json", dagDefinition)
	dagDebugDir := filepath.Join("dag", debugKey)
	h.dumpDebugJSON(dagDebugDir, "params.json", map[string]interface{}{
		"parse_analysis_result": parseAnalysisResult,
		"dag_definition":        dagDefinition,
		"analysis_id":           analysisID,
	})
	h.dumpDebugJSON(dagDebugDir, "runtime_dag.json", runtimeDAG)

	c.JSON(http.StatusOK, gin.H{
		"form_json":             formJSONWrap,
		"dag_definition":        dagDefinition,
		"parse_analysis_result": parseAnalysisResult,
		"params":                parseAnalysisResult,
		"analysis_nodes":        runtimeDAG["analysis_nodes"],
		"analysis_edges":        runtimeDAG["analysis_edges"],
	})
}

// SaveAnalysisController is the single submit/save entry for every DAG scheduler.
//
// The scheduler is chosen per request through the orchestration registry
// (dag/scheduler.Registry) and persisted in analysis.scheduler_mode, so this one
// endpoint replaces the former controller / controllerV2 / controllerV3 trio. The
// resolved scheduler also decides whether the compiled graph is persisted at save
// time (static graph) or materialized at runtime.
func (h *AnalysisHandler) SaveAnalysisController(c *gin.Context) {
	userID, _ := getCurrentUserID(c)

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		c.Error(err)
		return
	}

	var req analysisControllerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}

	// 未显式指定 scheduler 时使用默认调度器（dynamic，见 types.DefaultSchedulerMode）。
	schedulerMode := strings.TrimSpace(req.Scheduler)
	if schedulerMode == "" {
		schedulerMode = types.DefaultSchedulerMode
	}
	orchestrator := h.schedulers.Resolve(schedulerMode)
	if orchestrator == nil {
		c.Error(errors.NewValidationError("unknown scheduler").WithDetails(req.Scheduler))
		return
	}

	// workflow_id 是工作流 int64 主键（pipeline_components_relation.id）。
	workflowID := int64(req.WorkflowID)
	if workflowID <= 0 {
		c.Error(errors.NewValidationError("workflow_id is required and must be a positive integer"))
		return
	}
	nodeName := strings.TrimSpace(req.Name)
	if nodeName == "" {
		c.Error(errors.NewValidationError("name is required"))
		return
	}

	formJSONWrap, err := h.workflowService.GetFormJSONByWorkflowID(c.Request.Context(), workflowID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get form JSON").WithDetails(err.Error()))
		return
	}

	parseAnalysisResult, err := analysisform.BuildParseAnalysisResult(c.Request.Context(), h.dataService, req.RequestParam, formJSONWrap, nodeName)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to build parse analysis result").WithDetails(err.Error()))
		return
	}
	findWorkflow, err := h.workflowService.GetWorkflowByID(c.Request.Context(), workflowID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get workflow").WithDetails(err.Error()))
		return
	}

	dagDefinition, err := h.workflowService.GetWorkflowVisByWorkflow(c.Request.Context(), findWorkflow)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get workflow visualization").WithDetails(err.Error()))
		return
	}

	analysisID := int64(req.AnalysisID)
	if analysisID == 0 && req.Save {
		analysisID = utils.GenerateID()
	}

	dagRuntime, err := compiler.BuildRuntimeTasks(analysisID, parseAnalysisResult, req.compileParams(), dagDefinition)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to compile runtime dag").WithDetails(err.Error()))
		return
	}

	if !req.Save {
		c.JSON(http.StatusOK, gin.H{
			"params":      parseAnalysisResult,
			"dag_runtime": dagRuntime,
			"scheduler":   orchestrator.Name(),
		})
		return
	}

	input := &types.AnalysisControllerSaveInput{
		RequestParam:        req.RequestParam,
		ParseAnalysisResult: parseAnalysisResult,
		IsRunNode:           req.IsSubmit,
		IsReport:            req.IsReport,
		Project:             project,
		SchedulerMode:       orchestrator.Name(),
		AnalysisID:          analysisID,
		WorkflowID:          workflowID,
		Name:                nodeName,
		CacheType:           req.CacheType,
	}
	// Static-graph schedulers need analysis_nodes/analysis_edges persisted with the
	// analysis; runtime-materializing schedulers ignore the graph.
	if orchestrator.PersistsGraphOnSave() {
		input.DagRuntime = dagRuntime
	}

	saved, err := h.analysisService.SaveAnalysisController(c.Request.Context(), input)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to save analysis").WithDetails(err.Error()))
		return
	}

	if req.IsSubmit {
		if h.config.DebugConfig.EnableDagOrchestrator {
			// debugDir := utils.GetAnalysisDebugDir(h.config.Storage.BaseDir, fmt.Sprint(saved.ID), strings.ToUpper(orchestrator.Name()))
			debugDir := filepath.Join(saved.Dir(), orchestrator.Name())
			_ = os.MkdirAll(debugDir, os.ModePerm)

			debugPath := filepath.Join(debugDir, "input.json")
			f, err := os.Create(debugPath)
			if err != nil {
				c.Error(errors.NewInternalServerError("failed to create debug input file").WithDetails(err.Error()))
				return
			}
			defer f.Close()
			encoder := json.NewEncoder(f)
			if err := encoder.Encode(map[string]interface{}{
				"analysis_id":           fmt.Sprint(saved.ID),
				"parse_analysis_result": parseAnalysisResult,
				"dag_definition_file":   findWorkflow.DagDefinitionFile(h.config.Storage.BaseDir),
				"dag_definition":        dagDefinition,
				"scheduler":             orchestrator.Name(),
				"dag_runtime":           dagRuntime,
			}); err != nil {
				c.Error(errors.NewInternalServerError("failed to write debug input file").WithDetails(err.Error()))
				return
			}

		}
		if err := orchestrator.StartAsync(c.Request.Context(), saved.ID, parseAnalysisResult, dagDefinition); err != nil {
			c.Error(errors.NewInternalServerError("failed to start scheduler").WithDetails(err.Error()))
			return
		}
	}

	c.JSON(http.StatusOK, gin.H{
		"analysis_id":           fmt.Sprint(saved.ID),
		"dag_definition":        dagDefinition,
		"parse_analysis_result": parseAnalysisResult,
		"params":                parseAnalysisResult,
		"dag_runtime":           dagRuntime,
		"submit_started":        req.IsSubmit,
		"scheduler":             orchestrator.Name(),
	})
}

func (h *AnalysisHandler) SaveAnalysisNodeControllerWithScript(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req analysisControllerRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}

	activeProject, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("active project not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get active project").WithDetails(err.Error()))
		return
	}
	if activeProject == nil || activeProject.ID == 0 {
		c.Error(errors.NewValidationError("active project is required"))
		return
	}
	projectID := activeProject.ID

	requestedNodeID := int64(req.AnalysisNodeID)

	var existing *types.AnalysisNode
	if requestedNodeID > 0 {
		existing, err = h.analysisRepo.GetAnalysisNodeByID(c.Request.Context(), requestedNodeID)
		if err != nil {
			if stderrs.Is(err, gorm.ErrRecordNotFound) {
				c.Error(errors.NewNotFoundError("analysis node not found"))
				return
			}
			c.Error(errors.NewInternalServerError("failed to query analysis node").WithDetails(err.Error()))
			return
		}
	}

	// script_id 的来源取决于节点是否已存在：更新已有节点时以节点记录的 ScriptID 为准，
	// 避免前端漏传/篡改 script_id 导致节点被改绑到其它脚本；新建节点时才使用请求中的 script_id。
	scriptIDInt := int64(req.ScriptID)
	if existing != nil {
		scriptIDInt = existing.ScriptID
	}
	if scriptIDInt <= 0 {
		c.Error(errors.NewValidationError("script_id is required"))
		return
	}

	// 构建节点需要脚本对象（名称 / 归属项目）：直接查一次，脚本表单由构建函数内部读取。
	script, err := h.workflowService.GetScriptByID(c.Request.Context(), scriptIDInt)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get script").WithDetails(err.Error()))
		return
	}

	// 未指定名称时沿用原逻辑：用脚本 ID 兜底。
	nodeName := strings.TrimSpace(req.Name)
	if nodeName == "" {
		nodeName = strconv.FormatInt(scriptIDInt, 10)
	}
	executorName := strings.TrimSpace(req.Executor)
	// 预览与保存共用同一次构建：request_param 为空时不解析参数，节点 ResolvedInputs 为空。
	built, err := analysisform.NewAnalysisNodeFromScript(c.Request.Context(), h.dataService, h.workflowService, script, analysisform.AnalysisNodeSpec{
		ProjectID:      projectID,
		Name:           nodeName,
		RequestParam:   req.RequestParam,
		Executor:       executorName,
		CreationSource: analysisform.NodeCreationSourceScript,
		BaseDir:        standaloneStorageBaseDir(h.config),
	})
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to build analysis node").WithDetails(err.Error()))
		return
	}
	parseAnalysisResult := map[string]any(built.Node.ResolvedInputs)
	if !req.Save {
		c.JSON(http.StatusOK, gin.H{
			"params": parseAnalysisResult,
		})
		return
	}

	node := built.Node
	// 保存既有节点时保持原主键 / 业务 ID，只覆盖面向上层的字段。
	// 目录由 base_dir + 项目 + 主键推导（见 types.AnalysisNode.Dir），无需保留旧路径。
	if existing != nil {
		node.ID = existing.ID
		node.AnalysisNodeID = strings.TrimSpace(existing.AnalysisNodeID)
		if node.AnalysisNodeID == "" {
			node.AnalysisNodeID = fmt.Sprintf("node-%d", node.ID)
		}
	}

	if existing != nil {
		if err := h.analysisRepo.UpdateAnalysisNodeByAnalysisNodeID(c.Request.Context(), node.AnalysisNodeID, map[string]any{
			"project_id": node.ProjectID,
			// "analysis_id":              node.AnalysisID,
			// "node_id":                  node.NodeID,
			"node_name":        node.Name,
			"script_id":        node.ScriptID,
			"inputs_patterns":  node.InputsPatterns,
			"resolved_inputs":  node.ResolvedInputs,
			"output_patterns":  node.OutputPatterns,
			"resolved_outputs": node.ResolvedOutputs,
			// "params":           node.Params,
			"request_param": node.RequestParam,
			"status":        node.Status,
			// "executor":         node.Executor,
			// "cache_dir":        node.CacheDir,
			"retry":     node.Retry,
			"max_retry": node.MaxRetry,
			"cache_hit": node.CacheHit,
			// "upstream_ids":             node.UpstreamIDs,
			// "downstream_ids":           node.DownstreamIDs,
			// "input_validation_errors":  node.InputValidationErrors,
			// "output_validation_errors": node.OutputValidationErrors,
			// 派生路径（log_path/cache_dir/output_dir/command_path/params_path）不落库，
			// 只需保存节点根目录，读取时会自动重建。
			// "workspace_dir":   node.WorkspaceDir,
			// "creation_source": node.CreationSource,
			"updated_at": time.Now().UTC(),
		}); err != nil {
			c.Error(errors.NewInternalServerError("failed to update analysis node").WithDetails(err.Error()))
			return
		}
	} else {
		if err := h.analysisRepo.CreateAnalysisNodes(c.Request.Context(), []*types.AnalysisNode{node}); err != nil {
			c.Error(errors.NewInternalServerError("failed to create analysis node").WithDetails(err.Error()))
			return
		}
	}

	// if err := h.initializeStandaloneNodeArtifacts(c.Request.Context(), scriptIDInt, artifacts, parseAnalysisResult); err != nil {
	// 	c.Error(errors.NewInternalServerError("failed to initialize node runtime files").WithDetails(err.Error()))
	// 	return
	// }

	// paramsPayload := cloneAnyMapForNode(parseAnalysisResult)
	// paramsPayload["output_dir"] = artifacts.OutputDir
	// paramsPayload["project_dir"] = artifacts.projectDir
	// paramsBytes, err := json.MarshalIndent(paramsPayload, "", "  ")
	// if err != nil {
	// 	// return errors.NewInternalServerError("failed to serialize params").WithDetails(err.Error())
	// 	c.Error(errors.NewInternalServerError("failed to serialize params").WithDetails(err.Error()))
	// 	return
	// }
	// paramsBytes = append(paramsBytes, '\n')
	// if err := os.WriteFile(artifacts.ParamsPath, paramsBytes, 0o644); err != nil {
	// 	// return errors.NewInternalServerError("failed to write params file").WithDetails(err.Error())
	// 	c.Error(errors.NewInternalServerError("failed to write params file").WithDetails(err.Error()))
	// 	return
	// }

	response := gin.H{
		// "analysis_id":           analysisID,
		"analysis_node_id":      strconv.FormatInt(node.ID, 10),
		"parse_analysis_result": parseAnalysisResult,
		"params":                parseAnalysisResult,
		"submit_started":        req.IsSubmit,
		"scheduler_mode":        "node_v1",
	}

	if req.IsSubmit {
		// if err := h.containerService.DeleteContainerInstancesByOwnerTypeAndOwnerIDs(
		// 	c.Request.Context(),
		// 	types.ContainerOwnerDagNode,
		// 	[]int64{int64(node.ID)},
		// ); err != nil {
		// 	c.Error(errors.NewInternalServerError("failed to cleanup previous container instances before submit").WithDetails(err.Error()))
		// 	return
		// }

		if err := h.nodeOrchestrator.StartAsync(c.Request.Context(), int64(node.ID)); err != nil {
			c.Error(errors.NewInternalServerError("failed to submit analysis node").WithDetails(err.Error()))
			return
		}
	} else {
		h.preparer.Prepare(prepare.WithSkipCleanOutput(c.Request.Context()), node)
	}
	c.JSON(http.StatusOK, response)
}

// RunAnalysisNodeByScriptID 批量运行 script 下所有 creation_source=script 的 analysis node
func (h *AnalysisHandler) RunAnalysisNodeByScriptID(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	scriptIDStr := strings.TrimSpace(c.Param("scriptId"))
	scriptID, err := strconv.ParseInt(scriptIDStr, 10, 64)
	if err != nil || scriptID <= 0 {
		c.Error(errors.NewValidationError("invalid script_id").WithDetails(err.Error()))
		return
	}

	project, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("active project not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get active project").WithDetails(err.Error()))
		return
	}

	nodes, err := h.analysisService.ListAnalysisNodesByProjectIDAndScriptID(c.Request.Context(), project.ID, scriptID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to list analysis nodes").WithDetails(err.Error()))
		return
	}

	standaloneNodes := make([]*types.AnalysisNode, 0)
	for _, node := range nodes {
		if strings.EqualFold(node.CreationSource, "standalone") {
			standaloneNodes = append(standaloneNodes, node)
		}
	}

	if len(standaloneNodes) == 0 {
		c.JSON(http.StatusOK, gin.H{
			"script_id":     scriptID,
			"total":         0,
			"submitted":     0,
			"submitted_ids": []int64{},
			"message":       "no standalone analysis nodes found for this script",
		})
		return
	}

	var submittedIDs []int64
	var errors []string

	for _, node := range standaloneNodes {
		// Skip nodes that are already in an active (non-terminal) state to prevent double-submission
		if node.Status == dagruntime.StatusRunning || node.Status == dagruntime.StatusSubmitted || node.Status == dagruntime.StatusStopping {
			errors = append(errors, fmt.Sprintf("node %d is already %s, skipped", node.ID, node.Status))
			continue
		}

		if err := h.analysisRepo.UpdateAnalysisNodeByAnalysisNodeID(c.Request.Context(), node.AnalysisNodeID, map[string]any{
			"status":                   dagruntime.StatusReady,
			"server_status":            "",
			"cache_hit":                false,
			"rerun_reason":             "batch rerun by script",
			"error_message":            "",
			"exit_code":                0,
			"pid":                      0,
			"job_id":                   "",
			"started_at":               nil,
			"finished_at":              nil,
			"output_validation_errors": types.JSONSlice{},
			"updated_at":               time.Now().UTC(),
		}); err != nil {
			errors = append(errors, fmt.Sprintf("failed to reset node %d: %v", node.ID, err))
			continue
		}

		// Regenerate the run script to reflect the latest parameters before re-submitting.
		// if err := h.regenerateNodeRunScript(c.Request.Context(), node); err != nil {
		// 	errors = append(errors, fmt.Sprintf("failed to regenerate run script for node %d: %v", node.ID, err))
		// 	continue
		// }

		if err := h.nodeOrchestrator.StartAsync(c.Request.Context(), node.ID); err != nil {
			errors = append(errors, fmt.Sprintf("failed to submit node %d: %v", node.ID, err))
			continue
		}
		submittedIDs = append(submittedIDs, node.ID)
	}

	c.JSON(http.StatusOK, gin.H{
		"script_id":     scriptID,
		"total":         len(standaloneNodes),
		"submitted":     len(submittedIDs),
		"submitted_ids": submittedIDs,
		"errors":        errors,
	})
}

func (h *AnalysisHandler) RunAnalysisNode(c *gin.Context) {
	analysisNodeID := strings.TrimSpace(c.Param("analysisNodeId"))
	analysisNodeIDInt, err := strconv.ParseInt(analysisNodeID, 10, 64)
	if err != nil {
		c.Error(errors.NewBadRequestError("invalid analysis node id").WithDetails(err.Error()))
		return
	}
	if err := h.RunAnalysisNodeWithID(c.Request.Context(), analysisNodeIDInt); err != nil {
		c.Error(errors.NewInternalServerError("failed to run analysis node!").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{"analysis_node_id": analysisNodeID})

}

func (h *AnalysisHandler) RunAnalysisNodeWithID(ctx context.Context, analsyisNodeId int64) error {
	if analsyisNodeId <= 0 {
		return errors.NewBadRequestError("invalid analysis node id")
	}

	node, err := h.analysisRepo.GetAnalysisNodeByID(ctx, analsyisNodeId)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			return errors.NewNotFoundError("analysis node not found")
		}
		return errors.NewInternalServerError("failed to query analysis node").WithDetails(err.Error())
	}

	// Guard against double-submission: skip if node is already in an active state
	if node.Status == dagruntime.StatusRunning || node.Status == dagruntime.StatusSubmitted || node.Status == dagruntime.StatusStopping {
		return errors.NewBadRequestError(fmt.Sprintf("analysis node is already %s, please wait for it to finish", node.Status))
	}

	// 命令节点（Agent 创建、无脚本）没有 io_schema：run.sh 由节点自身的 Command 生成，
	// 准备后直接提交即可，不需要刷新 patterns。
	if node.IsCommandNode() {
		if err := h.preparer.Prepare(prepare.WithSkipCleanOutput(ctx), node); err != nil {
			return errors.NewInternalServerError("failed to prepare command node").WithDetails(err.Error())
		}
		if err := h.analysisRepo.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
			"status":                   dagruntime.StatusReady,
			"server_status":            "",
			"cache_hit":                false,
			"rerun_reason":             "node rerun requested by user",
			"error_message":            "",
			"exit_code":                0,
			"pid":                      0,
			"job_id":                   "",
			"started_at":               nil,
			"finished_at":              nil,
			"output_validation_errors": types.JSONSlice{},
			"updated_at":               time.Now().UTC(),
		}); err != nil {
			return errors.NewInternalServerError("failed to reset analysis node status").WithDetails(err.Error())
		}
		if err := h.nodeOrchestrator.StartAsync(ctx, analsyisNodeId); err != nil {
			return errors.NewInternalServerError("failed to submit analysis node").WithDetails(err.Error())
		}
		return nil
	}

	// 与 SaveAnalysisNodeControllerWithScript 保持一致：提交前按脚本最新的 io_schema
	// 刷新节点的输入/输出模式，避免节点记录里的 patterns 落后于脚本定义。
	_, scriptIOSchema, err := h.workflowService.GetScriptFormJSONByID(ctx, node.ScriptID)
	if err != nil {
		return errors.NewInternalServerError("failed to get script io schema").WithDetails(err.Error())
	}

	if err := h.analysisRepo.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
		"status":                   dagruntime.StatusReady,
		"server_status":            "",
		"cache_hit":                false,
		"rerun_reason":             "node rerun requested by user",
		"error_message":            "",
		"exit_code":                0,
		"pid":                      0,
		"job_id":                   "",
		"started_at":               nil,
		"finished_at":              nil,
		"inputs_patterns":          types.JSONMap(utils.FormatIOSchemaItems(scriptIOSchema["inputs"])),
		"output_patterns":          types.JSONMap(utils.FormatIOSchemaItems(scriptIOSchema["outputs"])),
		"output_validation_errors": types.JSONSlice{},
		"updated_at":               time.Now().UTC(),
	}); err != nil {
		return errors.NewInternalServerError("failed to reset analysis node status").WithDetails(err.Error())
	}

	// Regenerate the run script to reflect the latest parameters before re-submitting.
	// if err := h.regenerateNodeRunScript(ctx, node); err != nil {
	// 	return errors.NewInternalServerError("failed to regenerate node run script").WithDetails(err.Error())
	// }

	if err := h.nodeOrchestrator.StartAsync(ctx, analsyisNodeId); err != nil {
		return errors.NewInternalServerError("failed to submit analysis node").WithDetails(err.Error())
	}
	return nil
}

// standaloneStorageBaseDir 返回存储根目录（供独立节点构建时推导工作目录）；未配置时为 "."。
func standaloneStorageBaseDir(cfg *config.Config) string {
	if cfg != nil && cfg.Storage != nil {
		if v := strings.TrimSpace(cfg.Storage.BaseDir); v != "" {
			return v
		}
	}
	return "."
}

// dumpDebugJSON 把调试数据写入 <base_dir>/debug/<dir>/<name>。
//
// 调试产物只用于排查参数解析 / DAG 编译问题，写入失败不影响主流程。
func (h *AnalysisHandler) dumpDebugJSON(dir, name string, payload any) {
	baseDir := standaloneStorageBaseDir(h.config)
	targetDir := filepath.Join(baseDir, "debug", dir)
	if err := os.MkdirAll(targetDir, os.ModePerm); err != nil {
		return
	}
	path := filepath.Join(targetDir, name)
	f, err := os.Create(path)
	if err != nil {
		return
	}
	defer f.Close()
	encoder := json.NewEncoder(f)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		logger.Warnf(context.Background(), "failed to write debug json %s: %v", path, err)
	}
}

// regenerateNodeRunScript rebuilds the run script for an existing analysis node
// and writes it to the node's command file. This is used when re-running a node
// to ensure the command reflects the latest parameters.
// func (h *AnalysisHandler) regenerateNodeRunScript(ctx context.Context, node *types.AnalysisNode) error {
// 	paramsBytes, err := os.ReadFile(node.ParamsPath)
// 	if err != nil {
// 		return fmt.Errorf("failed to read params file %s: %w", node.ParamsPath, err)
// 	}
// 	var params map[string]interface{}
// 	if err := json.Unmarshal(paramsBytes, &params); err != nil {
// 		return fmt.Errorf("failed to parse params file %s: %w", node.ParamsPath, err)
// 	}

// 	script, err := h.workflowService.GetScriptByID(ctx, node.ScriptID)
// 	if err != nil {
// 		return fmt.Errorf("failed to get script %d: %w", node.ScriptID, err)
// 	}
// 	if script == nil {
// 		return fmt.Errorf("script %d not found", node.ScriptID)
// 	}

// 	scriptDir, scriptMainFile, err := h.workflowService.GetScriptFileByScriptID(ctx, script.ID)
// 	if err != nil {
// 		return fmt.Errorf("failed to get script file path: %w", err)
// 	}

// 	scriptPath := filepath.Join(scriptDir, scriptMainFile)
// 	baseDir := "."
// 	if h.config != nil && h.config.Storage != nil {
// 		if v := strings.TrimSpace(h.config.Storage.BaseDir); v != "" {
// 			baseDir = v
// 		}
// 	}
// 	if !filepath.IsAbs(scriptPath) {
// 		scriptPath = filepath.Join(baseDir, scriptPath)
// 	}

// 	scriptContent, err := os.ReadFile(scriptPath)
// 	if err != nil {
// 		return fmt.Errorf("failed to read script file %s: %w", scriptPath, err)
// 	}

// 	runScript, err := buildStandaloneRunScript(node, script.ScriptType, scriptPath, string(scriptContent), params)
// 	if err != nil {
// 		return fmt.Errorf("failed to build run script: %w", err)
// 	}

// 	if err := os.WriteFile(node.CommandPath, []byte(runScript), 0o755); err != nil {
// 		return fmt.Errorf("failed to write command file %s: %w", node.CommandPath, err)
// 	}

// 	return nil
// }

func cloneAnyMapForNode(in map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func parsePositiveInt64(v interface{}) int64 {
	switch n := v.(type) {
	case int:
		if n > 0 {
			return int64(n)
		}
	case int64:
		if n > 0 {
			return n
		}
	case int32:
		if n > 0 {
			return int64(n)
		}
	case float64:
		if n > 0 {
			return int64(n)
		}
	case float32:
		if n > 0 {
			return int64(n)
		}
	case string:
		s := strings.TrimSpace(n)
		if s == "" || s == "<nil>" {
			return 0
		}
		parsed, err := strconv.ParseInt(s, 10, 64)
		if err == nil && parsed > 0 {
			return parsed
		}
	}
	return 0
}

func (h *AnalysisHandler) StopAnalysis(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisID := strings.TrimSpace(c.Param("analysisId"))

	analysisIDInt, err := strconv.ParseInt(analysisID, 10, 64)
	if err != nil || analysisIDInt <= 0 {
		c.Error(errors.NewValidationError("analysisId must be a positive integer"))
		return
	}

	// 停止请求必须交给当初推进该分析的调度器：各调度器的运行态只存在于自己的进程内，
	// 交给错误的调度器会漏停（原调度器继续推进）或让两个调度器同时接管同一次分析。
	// scheduler_mode 为空/未知时由 NormalizeSchedulerMode 回退到默认调度器。
	analysis, err := h.analysisRepo.GetAnalysisByID(c.Request.Context(), analysisIDInt)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get analysis").WithDetails(err.Error()))
		return
	}

	orchestrator := h.schedulers.Resolve(analysis.SchedulerMode)
	if orchestrator == nil {
		c.Error(errors.NewValidationError("unknown scheduler").WithDetails(analysis.SchedulerMode))
		return
	}

	if err := orchestrator.StopAsync(c.Request.Context(), analysisIDInt); err != nil {
		c.Error(errors.NewInternalServerError("failed to stop analysis").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusAccepted, gin.H{
		"analysis_id":  analysisID,
		"job_status":   "stopping",
		"stop_started": true,
	})
}

func (h *AnalysisHandler) StopAnalysisNode(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisNodeIDParam := strings.TrimSpace(c.Param("analysisNodeId"))
	if analysisNodeIDParam == "" {
		c.Error(errors.NewValidationError("analysisNodeId is required"))
		return
	}

	analysisNodeID, err := strconv.ParseInt(analysisNodeIDParam, 10, 64)
	if err != nil || analysisNodeID <= 0 {
		c.Error(errors.NewValidationError("analysisNodeId must be a positive integer"))
		return
	}

	if err := h.nodeOrchestrator.StopAsync(c.Request.Context(), analysisNodeID); err != nil {
		c.Error(errors.NewInternalServerError("failed to stop analysis node").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusAccepted, gin.H{
		"analysis_node_id": analysisNodeID,
		"job_status":       "stopping",
		"stop_started":     true,
	})
}

// DeleteAnalysisNode godoc
// @Summary      删除分析节点
// @Description  按 analysisNodeId 删除分析节点记录
// @Tags         分析
// @Produce      json
// @Param        analysisNodeId  path      string             true  "分析节点 ID"
// @Success      200             {object}  map[string]string
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/node/delete/{analysisNodeId} [post]
func (h *AnalysisHandler) DeleteAnalysisNode(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisNodeIDParam := strings.TrimSpace(c.Param("analysisNodeId"))
	if analysisNodeIDParam == "" {
		c.Error(errors.NewValidationError("analysisNodeId is required"))
		return
	}

	analysisNodeID, err := strconv.ParseInt(analysisNodeIDParam, 10, 64)
	if err != nil || analysisNodeID <= 0 {
		c.Error(errors.NewValidationError("analysisNodeId must be a positive integer"))
		return
	}

	if err := h.analysisService.DeleteAnalysisNode(c.Request.Context(), analysisNodeID); err != nil {
		c.Error(errors.NewInternalServerError("failed to delete analysis node").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"analysis_node_id": analysisNodeID,
		"message":          "analysis node deleted successfully",
	})
}

// DeleteAnalysis godoc
// @Summary      删除分析任务
// @Description  按 analysisId 删除分析任务，同时清理关联的 analysis_nodes、analysis_edges、container_instances 及工作目录
// @Tags         分析
// @Produce      json
// @Param        analysisId  path      string             true  "分析 ID"
// @Success      200         {object}  map[string]string
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/delete/{analysisId} [post]
func (h *AnalysisHandler) DeleteAnalysis(c *gin.Context) {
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

	if err := h.analysisService.DeleteAnalysis(c.Request.Context(), analysisID); err != nil {
		c.Error(errors.NewInternalServerError("failed to delete analysis").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"analysis_id": analysisID,
		"message":     "analysis deleted successfully",
	})
}

// ToggleAnalysisReport godoc
// @Summary      切换分析任务的 is_report 状态
// @Description  按 analysisId 切换 is_report 字段的 true/false 值
// @Tags         分析
// @Produce      json
// @Param        analysisId  path      string             true  "分析 ID"
// @Success      200         {object}  map[string]interface{}
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/toggle-report/{analysisId} [post]
func (h *AnalysisHandler) ToggleAnalysisReport(c *gin.Context) {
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

	analysis, err := h.analysisService.GetAnalysisByID(c.Request.Context(), analysisID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get analysis").WithDetails(err.Error()))
		return
	}

	newValue := !analysis.IsReport
	if err := h.analysisService.UpdateAnalysisByID(c.Request.Context(), analysisID, map[string]any{
		"is_report": newValue,
	}); err != nil {
		c.Error(errors.NewInternalServerError("failed to update is_report").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"analysis_id": analysisID,
		"is_report":   newValue,
		"message":     "is_report toggled successfully",
	})
}

// PageAnalysisByProject godoc
// @Summary      按当前项目分页查询分析任务
// @Description  默认按当前用户 active project 的 project_id 过滤，支持可选 query 条件
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        request  body      handler.analysisByProjectPageRequest  true  "分页请求参数"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/list-by-project-page [post]
func (h *AnalysisHandler) PageAnalysisByProject(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req analysisByProjectPageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	activeProject, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("active project not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get active project").WithDetails(err.Error()))
		return
	}
	if activeProject == nil || activeProject.ID == 0 {
		c.Error(errors.NewValidationError("active project is required"))
		return
	}

	projectID := activeProject.ID
	req.Query.ProjectID = projectID
	items, total, err := h.analysisService.PageAnalysisByProjectID(c.Request.Context(), &req.Pagination, projectID, &req.Query)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to page analyses by project").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"data":       items,
		"total":      total,
		"page":       req.GetPage(),
		"page_size":  req.GetPageSize(),
		"project_id": projectID,
		"query":      req.Query,
	})
}

// PageAnalysisNodeByProject godoc
// @Summary      按当前项目分页查询分析节点
// @Description  默认按当前用户 active project 的 project_id 过滤，支持可选 script_id / analysis_id / session_id
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        request  body      handler.analysisNodeByProjectPageRequest  true  "分页请求参数"
// @Success      200      {object}  map[string]interface{}
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/node/list-by-project-page [post]
func (h *AnalysisHandler) PageAnalysisNodeByProject(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req analysisNodeByProjectPageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request parameters").WithDetails(err.Error()))
		return
	}

	activeProject, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("active project not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get active project").WithDetails(err.Error()))
		return
	}
	if activeProject == nil || activeProject.ID == 0 {
		c.Error(errors.NewValidationError("active project is required"))
		return
	}

	projectID := activeProject.ID
	scriptID := req.ScriptID
	analysisID := req.AnalysisID
	sessionID := req.SessionID
	items, total, err := h.analysisRepo.PageAnalysisNodesByProjectID(c.Request.Context(), &req.Pagination, projectID, scriptID, analysisID, sessionID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to page analysis nodes by project").WithDetails(err.Error()))
		return
	}

	if req.Page < 1 {
		req.Page = 1
	}
	if req.PageSize < 1 {
		req.PageSize = 20
	}
	if req.PageSize > 10 {
		req.PageSize = 10
	}

	c.JSON(http.StatusOK, gin.H{
		"data":       items,
		"total":      total,
		"page":       req.Page,
		"page_size":  req.PageSize,
		"project_id": projectID,
	})
}

// EditParamsV2 godoc
// @Summary      编辑分析参数（V2）
// @Description  查询 analysis 基础信息，并按 workflowId 复用工作流表单逻辑返回 formJson 与 analysis_result
// @Tags         分析
// @Produce      json
// @Param        analysisId  path      string                       true  "分析 ID"
// @Success      200         {object}  handler.EditParamsV2Response
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/edit-params-v2/{analysisId} [post]
func (h *AnalysisHandler) EditParamsV2(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisIDStr := c.Param("analysisId")
	analysisID, err := strconv.ParseInt(strings.TrimSpace(analysisIDStr), 10, 64)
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

	requestParam := make(map[string]interface{})
	if analysisItem.RequestParam != "" {
		if err := json.Unmarshal([]byte(analysisItem.RequestParam), &requestParam); err != nil {
			c.Error(errors.NewInternalServerError("failed to parse request_param").WithDetails(err.Error()))
			return
		}
	}

	// TODO data的projectId 没有修改
	project, err := h.projectRepo.GetProjectByID(c.Request.Context(), analysisItem.ProjectID)
	if err != nil {
		c.Error(errors.NewNotFoundError("project not found"))
	}
	formJSONWrap, analysisResult, err := buildWorkflowFormData(
		c.Request.Context(),
		h.workflowService,
		h.dataService,
		analysisItem.WorkflowID,
		project.ID,
	)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("workflow not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to build workflow form data").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, EditParamsV2Response{
		Name:       analysisItem.Name,
		IsReport:   analysisItem.IsReport,
		CacheType:  analysisItem.CacheType,
		AnalysisID: analysisItem.AnalysisID,
		WorkflowID: analysisItem.WorkflowID,
		Status:     analysisItem.JobStatus,
		// ServerStatus:   analysisItem.ServerStatus,
		RequestParam:   requestParam,
		AnalysisResult: analysisResult,
		FormJSON:       formJSONWrap,
	})
}

// EditNodeParams godoc
// @Summary      编辑分析节点参数
// @Description  依次查询 AnalysisNode、Analysis、Workflow(dag_definition)、Module(io_schema) 后组装 formJson
// @Tags         分析
// @Produce      json
// @Param        analysisNodeId  path      string                             true  "分析节点 ID"
// @Success      200             {object}  handler.EditNodeParamsResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/edit-node-params/{analysisNodeId} [post]
func (h *AnalysisHandler) EditNodeParams(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisNodeIDParam := strings.TrimSpace(c.Param("analysisNodeId"))
	if analysisNodeIDParam == "" {
		c.Error(errors.NewValidationError("analysisNodeId is required"))
		return
	}

	analysisNodeID, err := strconv.ParseInt(analysisNodeIDParam, 10, 64)
	if err != nil || analysisNodeID <= 0 {
		c.Error(errors.NewValidationError("analysisNodeId must be a positive integer"))
		return
	}

	analysisNode, err := h.analysisService.GetAnalysisNodeByID(c.Request.Context(), analysisNodeID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis node not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get analysis node").WithDetails(err.Error()))
		return
	}

	script, err := h.workflowService.GetScriptByID(c.Request.Context(), analysisNode.ScriptID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("script not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get script").WithDetails(err.Error()))
		return
	}

	requestParam := make(map[string]interface{})
	if strings.TrimSpace(analysisNode.RequestParam) != "" {
		if err := json.Unmarshal([]byte(analysisNode.RequestParam), &requestParam); err != nil {
			c.Error(errors.NewInternalServerError("failed to parse analysis node request_param").WithDetails(err.Error()))
			return
		}
	}
	analysisName := analysisNode.Name
	isReport := false
	cacheType := types.CacheTypeRerunAll
	analysisIDValue := analysisNode.AnalysisID
	serverStatus := analysisNode.ServerStatus

	analysisItem, err := h.analysisService.GetAnalysisByID(c.Request.Context(), analysisNode.AnalysisID)
	if err != nil && !stderrs.Is(err, gorm.ErrRecordNotFound) {
		c.Error(errors.NewInternalServerError("failed to get analysis").WithDetails(err.Error()))
		return
	}

	if analysisItem != nil {
		if strings.TrimSpace(analysisItem.Name) != "" {
			analysisName = analysisItem.Name
		}
		isReport = analysisItem.IsReport
		cacheType = analysisItem.CacheType
		analysisIDValue = analysisItem.ID
		// if strings.TrimSpace(analysisItem.ServerStatus) != "" {
		// 	serverStatus = analysisItem.ServerStatus
		// }
		if len(requestParam) == 0 && strings.TrimSpace(analysisItem.RequestParam) != "" {
			if err := json.Unmarshal([]byte(analysisItem.RequestParam), &requestParam); err != nil {
				c.Error(errors.NewInternalServerError("failed to parse request_param").WithDetails(err.Error()))
				return
			}
		}
	}

	// formJSON := make([]interface{}, 0)
	analysisWorkflowID := int64(0)
	if analysisItem != nil {
		analysisWorkflowID = analysisItem.WorkflowID
	}
	if analysisWorkflowID > 0 {
		// workflowItem, err := h.workflowService.GetWorkflowByID(c.Request.Context(), analysisWorkflowID)
		// if err != nil {
		// 	if stderrs.Is(err, gorm.ErrRecordNotFound) {
		// 		c.Error(errors.NewNotFoundError("workflow not found"))
		// 		return
		// 	}
		// 	c.Error(errors.NewInternalServerError("failed to get workflow").WithDetails(err.Error()))
		// 	return
		// }
		// io_schema 以脚本目录下的 io_schema.json 为准（不再是 script 的数据库字段）；
		// dag_definition 以工作流目录下的 dag_definition.json 为准（不再是 workflow 的数据库字段）。
		// ioSchema := map[string]interface{}{}
		// dagDefinition := ""
		// if h.config != nil && h.config.Storage != nil {
		// 	if project, projectErr := h.projectRepo.GetProjectByID(c.Request.Context(), workflowItem.ProjectID); projectErr == nil && project != nil {
		// 		ioSchema, _ = utils.ReadScriptIOSchema(h.config.Storage.BaseDir, project.ProjectID, script.ScriptID)
		// 		if dagBytes, dagErr := utils.ReadWorkflowDagDefinitionFile(h.config.Storage.BaseDir, project.ProjectID, workflowItem.WorkflowID); dagErr == nil {
		// 			dagDefinition = string(dagBytes)
		// 		}
		// 	}
		// }
		// formJSON, err := h.workflowService.GetScriptFormJSONByID(c.Request.Context(), script.ID)

		project, err := h.projectRepo.GetProjectByID(c.Request.Context(), analysisNode.ProjectID)
		if err != nil {
			c.Error(errors.NewNotFoundError("project not found"))
		}
		formJSON, analysisResult, err := buildScriptFormData(c.Request.Context(), h.workflowService, h.dataService, script.ID, project.ID)

		// formJSON, err := analysisform.BuildNodeFormJSON(dagDefinition, ioSchema, scriptItem, scriptItem.ScriptID)
		if err != nil {
			c.Error(errors.NewInternalServerError("failed to build node form json").WithDetails(err.Error()))
			return
		}
		c.JSON(http.StatusOK, EditNodeParamsResponse{
			AnalysisName:   analysisName,
			Name:           analysisNode.Name,
			ScriptID:       script.ID,
			IsReport:       isReport,
			CacheType:      cacheType,
			AnalysisResult: analysisResult,
			AnalysisID:     analysisIDValue,
			AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
			Status:         analysisNode.Status,
			ServerStatus:   serverStatus,
			RequestParam:   requestParam,
			FormJSON:       formJSON,
		})
	} else {
		// TODO analysisNode 的 scriptID 后续变成 int64，直接使用 scriptID 查询 formJSON
		// script, err := h.workflowService.GetScriptByID(c.Request.Context(), analysisNode.ScriptID)
		// if err != nil {
		// 	if stderrs.Is(err, gorm.ErrRecordNotFound) {
		// 		c.Error(errors.NewNotFoundError("script not found"))
		// 		return
		// 	}
		// 	c.Error(errors.NewInternalServerError("failed to get script").WithDetails(err.Error()))
		// 	return
		// }
		// TODO data的projectId 没有修改
		project, err := h.projectRepo.GetProjectByID(c.Request.Context(), analysisNode.ProjectID)
		if err != nil {
			c.Error(errors.NewNotFoundError("project not found"))
		}
		formJSON, analysisResult, err := buildScriptFormData(c.Request.Context(), h.workflowService, h.dataService, script.ID, project.ID)

		// formJSON, err = h.workflowService.GetFormJSONByScriptID(c.Request.Context(), analysisNode.ScriptID)
		if err != nil {
			c.Error(errors.NewInternalServerError("failed to get form json by script").WithDetails(err.Error()))
			return
		}
		c.JSON(http.StatusOK, EditNodeParamsResponse{
			AnalysisName:   analysisName,
			Name:           analysisNode.Name,
			ScriptID:       script.ID,
			IsReport:       isReport,
			CacheType:      cacheType,
			AnalysisID:     analysisIDValue,
			AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
			Status:         analysisNode.Status,
			ServerStatus:   serverStatus,
			RequestParam:   requestParam,
			FormJSON:       formJSON,
			AnalysisResult: analysisResult,
		})
	}

}

// VisualizationNodeFile godoc
// @Summary      分析节点结果文件可视化
// @Description  查询 AnalysisNode 并补充容器模板与镜像信息，同时返回 output_dir 下可视化资源列表
// @Tags         分析
// @Produce      json
// @Param        analysisNodeId  path      string                                 true  "分析节点 ID"
// @Success      200             {object}  handler.VisualizationNodeFileResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/visualization-node-file/{analysisNodeId} [get]
func (h *AnalysisHandler) VisualizationNodeFile(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisNodeIDParam := strings.TrimSpace(c.Param("analysisNodeId"))
	if analysisNodeIDParam == "" {
		c.Error(errors.NewValidationError("analysisNodeId is required"))
		return
	}

	analysisNodeID, err := strconv.ParseInt(analysisNodeIDParam, 10, 64)
	if err != nil || analysisNodeID <= 0 {
		c.Error(errors.NewValidationError("analysisNodeId must be a positive integer"))
		return
	}

	analysisNode, err := h.analysisService.GetAnalysisNodeByID(c.Request.Context(), analysisNodeID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis node not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get analysis node").WithDetails(err.Error()))
		return
	}
	// 命令节点（Agent 创建、无脚本）没有 script / script_type：可视化按普通文件扫描，
	// 容器信息改从节点自带的 ContainerTemplateID 读取。
	scriptType := ""
	if !analysisNode.IsCommandNode() {
		script, err := h.workflowService.GetScriptByID(c.Request.Context(), analysisNode.ScriptID)
		if err != nil {
			c.Error(errors.NewInternalServerError("failed to get script").WithDetails(err.Error()))
			return
		}
		scriptType = script.ScriptType
	}

	nodePayload, err := h.buildVisualizationNodePayload(c, analysisNode)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to build visualization node payload").WithDetails(err.Error()))
		return
	}
	result, err := visualizationResultsPath(analysisNode.OutputDirectory(), scriptType, h.config)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to list visualization files").WithDetails(err.Error()))
		return
	}
	projectID := analysisNode.ProjectID
	if projectID == 0 {
		analysis, err := h.analysisService.GetAnalysisByID(c.Request.Context(), analysisNode.AnalysisID)
		if err != nil {
			c.Error(errors.NewInternalServerError("failed to find project").WithDetails(err.Error()))
			return
		}
		projectID = analysis.ProjectID

	}

	// project, err := h.projectRepo.GetProjectByID(c.Request.Context(), projectID)
	// if err != nil {
	// 	c.Error(errors.NewInternalServerError("failed to get project").WithDetails(err.Error()))
	// 	return
	// }

	// summaries, err := h.aiSummaryRepo.ListAISummariesByOwner(c.Request.Context(), types.SummaryOwnerAnalysisNode, analysisNode.ID)
	// if err != nil {
	// 	c.Error(errors.NewInternalServerError("failed to list ai summaries").WithDetails(err.Error()))
	// 	return
	// }

	c.JSON(http.StatusOK, VisualizationNodeFileResponse{
		Node:         nodePayload,
		Result:       result,
		Status:       analysisNode.Status,
		ServerStatus: analysisNode.ServerStatus,
		// Summaries:    summaries,
	})
}
func (h *AnalysisHandler) GetAnalysisNode(c *gin.Context) *types.AnalysisNode {
	if _, ok := getCurrentUserID(c); !ok {
		return nil
	}

	analysisNodeIDParam := strings.TrimSpace(c.Param("analysisNodeId"))
	if analysisNodeIDParam == "" {
		c.Error(errors.NewValidationError("analysisNodeId is required"))
		return nil
	}

	analysisNodeID, err := strconv.ParseInt(analysisNodeIDParam, 10, 64)
	if err != nil || analysisNodeID <= 0 {
		c.Error(errors.NewValidationError("analysisNodeId must be a positive integer"))
		return nil
	}

	analysisNode, err := h.analysisService.GetAnalysisNodeByID(c.Request.Context(), analysisNodeID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis node not found"))
			return nil
		}
		c.Error(errors.NewInternalServerError("failed to get analysis node").WithDetails(err.Error()))
		return nil
	}
	return analysisNode

}

func (h *AnalysisHandler) AnalysisNodeLogs(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}
	logPath := strings.TrimSpace(analysisNode.LogFile())
	if logPath == "" {
		c.Error(errors.NewNotFoundError("log_path is empty"))
		return
	}

	logBytes, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			c.Error(errors.NewNotFoundError("log file not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to read log file").WithDetails(err.Error()))
		return
	}

	c.Data(http.StatusOK, "text/plain; charset=utf-8", logBytes)
}

func (h *AnalysisHandler) AnalysisNodeParams(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}
	paramsPath := strings.TrimSpace(analysisNode.ParamsFile())
	if paramsPath == "" {
		c.Error(errors.NewNotFoundError("params_path is empty"))
		return
	}

	paramsBytes, err := os.ReadFile(paramsPath)
	if err != nil {
		if os.IsNotExist(err) {
			c.Error(errors.NewNotFoundError("params file not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to read params file").WithDetails(err.Error()))
		return
	}

	var params map[string]interface{}
	if err := json.Unmarshal(paramsBytes, &params); err != nil {
		c.Error(errors.NewInternalServerError("failed to parse params file").WithDetails(err.Error()))
		return
	}
	c.JSON(http.StatusOK, params)
}

// AnalysisNodeCommandResponse 是节点 run.sh（command_path）的读写响应。
type AnalysisNodeCommandResponse struct {
	AnalysisNodeID string `json:"analysis_node_id"`
	CommandPath    string `json:"command_path"`
	Content        string `json:"content"`
	// Exists 为 false 表示 run.sh 尚未生成（节点还没被 prepare 过）。
	Exists bool `json:"exists"`
}

type updateAnalysisNodeCommandRequest struct {
	Content string `json:"content"`
}

// GetAnalysisNodeCommand godoc
// @Summary      读取分析节点 run.sh
// @Description  返回 AnalysisNode.command_path 的绝对路径与内容；文件尚未生成时 exists=false
// @Tags         分析
// @Produce      json
// @Param        analysisNodeId  path      string  true  "分析节点 ID"
// @Success      200             {object}  handler.AnalysisNodeCommandResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/{analysisNodeId}/command [get]
func (h *AnalysisHandler) GetAnalysisNodeCommand(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}

	commandPath := strings.TrimSpace(analysisNode.CommandFile())
	if commandPath == "" {
		c.Error(errors.NewValidationError("command_path is empty"))
		return
	}

	content, err := os.ReadFile(commandPath)
	if err != nil {
		if os.IsNotExist(err) {
			c.JSON(http.StatusOK, AnalysisNodeCommandResponse{
				AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
				CommandPath:    commandPath,
				Content:        "",
				Exists:         false,
			})
			return
		}
		c.Error(errors.NewInternalServerError("failed to read command file").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, AnalysisNodeCommandResponse{
		AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
		CommandPath:    commandPath,
		Content:        string(content),
		Exists:         true,
	})
}

// UpdateAnalysisNodeCommand godoc
// @Summary      保存分析节点 run.sh
// @Description  把内容写入 AnalysisNode.command_path（run.sh）；命令节点直接以该文件作为运行脚本，因此无需回写数据库
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        analysisNodeId  path      string                              true  "分析节点 ID"
// @Param        request         body      handler.updateAnalysisNodeCommandRequest  true  "run.sh 内容"
// @Success      200             {object}  handler.AnalysisNodeCommandResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/{analysisNodeId}/command [post]
func (h *AnalysisHandler) UpdateAnalysisNodeCommand(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}

	var req updateAnalysisNodeCommandRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}

	commandPath := strings.TrimSpace(analysisNode.CommandFile())
	if commandPath == "" {
		c.Error(errors.NewValidationError("command_path is empty"))
		return
	}

	if err := os.MkdirAll(filepath.Dir(commandPath), 0o755); err != nil {
		c.Error(errors.NewInternalServerError("failed to create command dir").WithDetails(err.Error()))
		return
	}
	if err := os.WriteFile(commandPath, []byte(req.Content), 0o755); err != nil {
		c.Error(errors.NewInternalServerError("failed to write command file").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, AnalysisNodeCommandResponse{
		AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
		CommandPath:    commandPath,
		Content:        req.Content,
		Exists:         true,
	})
}

// AnalysisNodeScriptFileResponse 是节点脚本文件（ScriptFile：main.sh / main.R / main.py）的读写响应。
type AnalysisNodeScriptFileResponse struct {
	AnalysisNodeID string `json:"analysis_node_id"`
	// ScriptPath 是节点脚本文件的绝对路径（<Dir>/main.sh | main.R | main.py）。
	ScriptPath string `json:"script_path"`
	// Language 是节点脚本语言（shell / R / python），前端据此选择语法高亮。
	Language string `json:"language"`
	Content  string `json:"content"`
	// Exists 为 false 表示脚本文件尚未生成。
	Exists bool `json:"exists"`
}

type updateAnalysisNodeScriptFileRequest struct {
	Content string `json:"content"`
}

// GetAnalysisNodeScriptFile godoc
// @Summary      读取分析节点脚本文件
// @Description  返回 AnalysisNode.ScriptFile()（main.sh / main.R / main.py）的绝对路径与内容；文件尚未生成时 exists=false
// @Tags         分析
// @Produce      json
// @Param        analysisNodeId  path      string  true  "分析节点 ID"
// @Success      200             {object}  handler.AnalysisNodeScriptFileResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/{analysisNodeId}/script-file [get]
func (h *AnalysisHandler) GetAnalysisNodeScriptFile(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}

	scriptPath := strings.TrimSpace(analysisNode.ScriptFile())
	if scriptPath == "" {
		c.Error(errors.NewValidationError("script_path is empty: unsupported language " + strconv.Quote(string(analysisNode.Language))))
		return
	}

	content, err := os.ReadFile(scriptPath)
	if err != nil {
		if os.IsNotExist(err) {
			c.JSON(http.StatusOK, AnalysisNodeScriptFileResponse{
				AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
				ScriptPath:     scriptPath,
				Language:       string(analysisNode.Language),
				Content:        "",
				Exists:         false,
			})
			return
		}
		c.Error(errors.NewInternalServerError("failed to read script file").WithDetails(err.Error()))
		return
	}

	c.JSON(http.StatusOK, AnalysisNodeScriptFileResponse{
		AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
		ScriptPath:     scriptPath,
		Language:       string(analysisNode.Language),
		Content:        string(content),
		Exists:         true,
	})
}

// UpdateAnalysisNodeScriptFile godoc
// @Summary      保存分析节点脚本文件
// @Description  把内容写入 AnalysisNode.ScriptFile()（main.sh / main.R / main.py）；run.sh 由 Prepare 按语言重新生成
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        analysisNodeId  path      string                                   true  "分析节点 ID"
// @Param        request         body      handler.updateAnalysisNodeScriptFileRequest  true  "脚本文件内容"
// @Success      200             {object}  handler.AnalysisNodeScriptFileResponse
// @Failure      400             {object}  errors.AppError
// @Failure      401             {object}  errors.AppError
// @Failure      404             {object}  errors.AppError
// @Failure      500             {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/{analysisNodeId}/script-file [post]
func (h *AnalysisHandler) UpdateAnalysisNodeScriptFile(c *gin.Context) {
	analysisNode := h.GetAnalysisNode(c)
	if analysisNode == nil {
		return
	}

	var req updateAnalysisNodeScriptFileRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}

	// 只有命令节点把脚本正文写在自己的 ScriptFile 里；脚本节点的同名文件是指向绑定脚本
	// （script_id）的软链，直接覆盖会替换掉软链，且下一次 Prepare 会重新链接回来。
	// 脚本节点的正文请走脚本编辑入口，这里只允许命令节点。
	if !analysisNode.IsCommandNode() {
		c.Error(errors.NewValidationError("only command nodes have an editable script file; edit the bound script (script_id) instead"))
		return
	}

	scriptPath := strings.TrimSpace(analysisNode.ScriptFile())
	if scriptPath == "" {
		c.Error(errors.NewValidationError("script_path is empty: unsupported language " + strconv.Quote(string(analysisNode.Language))))
		return
	}

	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o755); err != nil {
		c.Error(errors.NewInternalServerError("failed to create script dir").WithDetails(err.Error()))
		return
	}
	// 与创建 / 更新命令节点共用同一口径：去首尾空白并补齐结尾换行（见 prepare.WriteNodeScript）。
	// 正文为空时返回校验错误，避免把节点脚本写成空文件。
	if err := prepare.WriteNodeScript(scriptPath, req.Content); err != nil {
		c.Error(errors.NewValidationError(err.Error()))
		return
	}

	c.JSON(http.StatusOK, AnalysisNodeScriptFileResponse{
		AnalysisNodeID: strconv.FormatInt(analysisNode.ID, 10),
		ScriptPath:     scriptPath,
		Language:       string(analysisNode.Language),
		Content:        prepare.ScriptContent(req.Content),
		Exists:         true,
	})
}

// ListAnalysisTree godoc
// @Summary      分析树列表
// @Description  兼容 Python /list-analysis-tree，按 workflow(relation) 分组返回分析树，子节点 key 使用 analysis_id
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        request  body      handler.listAnalysisTreeRequest  true  "查询参数"
// @Success      200      {array}   handler.listAnalysisTreeParent
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /list-analysis-tree [post]
func (h *AnalysisHandler) ListAnalysisTree(c *gin.Context) {
	userID, ok := getCurrentUserID(c)
	if !ok {
		return
	}

	var req listAnalysisTreeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}

	activeProject, err := h.projectService.GetActiveProjectByUserID(c.Request.Context(), userID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("active project not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get active project").WithDetails(err.Error()))
		return
	}

	analysisList, err := h.analysisService.ListAnalysisByProjectID(c.Request.Context(), activeProject.ID, &req.AnalysisQuey)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to list analyses").WithDetails(err.Error()))
		return
	}

	type relationMeta struct {
		Name       string
		Type       string
		OrderIndex int
	}

	relationMetaMap := make(map[string]relationMeta)
	for _, item := range analysisList {
		if item == nil {
			continue
		}
		if item.WorkflowID <= 0 {
			continue
		}
		relationID := strconv.FormatInt(item.WorkflowID, 10)
		if _, exists := relationMetaMap[relationID]; exists {
			continue
		}

		workflow, err := h.workflowService.GetWorkflowByID(c.Request.Context(), item.WorkflowID)
		if err != nil {
			if stderrs.Is(err, gorm.ErrRecordNotFound) {
				relationMetaMap[relationID] = relationMeta{Name: relationID, Type: "", OrderIndex: 0}
				continue
			}
			c.Error(errors.NewInternalServerError("failed to get workflow metadata").WithDetails(err.Error()))
			return
		}

		name := relationID
		relationType := ""
		orderIndex := 0
		if workflow != nil {
			if v := strings.TrimSpace(workflow.Name); v != "" {
				name = v
			}
			relationType = strings.TrimSpace(workflow.RelationType)
			orderIndex = workflow.OrderIndex
		}

		relationMetaMap[relationID] = relationMeta{Name: name, Type: relationType, OrderIndex: orderIndex}
	}

	sort.SliceStable(analysisList, func(i, j int) bool {
		left := relationMetaMap[strconv.FormatInt(analysisList[i].WorkflowID, 10)].OrderIndex
		right := relationMetaMap[strconv.FormatInt(analysisList[j].WorkflowID, 10)].OrderIndex

		leftHas := left > 0
		rightHas := right > 0
		if leftHas != rightHas {
			return leftHas
		}
		if left != right {
			return left > right
		}
		return analysisList[i].CreatedAt.After(analysisList[j].CreatedAt)
	})

	parentByRelation := make(map[string]*listAnalysisTreeParent)
	relationOrder := make([]string, 0)

	for _, item := range analysisList {
		if item == nil {
			continue
		}
		if item.WorkflowID <= 0 {
			continue
		}
		relationID := strconv.FormatInt(item.WorkflowID, 10)

		meta := relationMetaMap[relationID]
		parent, exists := parentByRelation[relationID]
		if !exists {
			parent = &listAnalysisTreeParent{
				Title:    meta.Name,
				Key:      relationID,
				Type:     "relation",
				Children: make([]listAnalysisTreeChild, 0),
			}
			parentByRelation[relationID] = parent
			relationOrder = append(relationOrder, relationID)
		}

		analysisKey := fmt.Sprintf("%d", item.ID)
		parent.Children = append(parent.Children, listAnalysisTreeChild{
			Title:        item.Name,
			Type:         "analysis",
			Key:          analysisKey,
			AnalysisID:   analysisKey,
			RelationID:   relationID,
			RelationName: meta.Name,
			RelationType: meta.Type,
			JobStatus:    item.JobStatus,
			// ServerStatus:       item.ServerStatus,
			RelationOrderIndex: meta.OrderIndex,
		})
	}

	result := make([]listAnalysisTreeParent, 0, len(relationOrder))
	for _, relationID := range relationOrder {
		if parent := parentByRelation[relationID]; parent != nil {
			result = append(result, *parent)
		}
	}

	c.JSON(http.StatusOK, result)
}

// VisualizationNodeTree godoc
// @Summary      分析节点树可视化
// @Description  按 workflow dag_definition 的脚本节点分组，返回 analysis nodes 树结构
// @Tags         分析
// @Produce      json
// @Param        analysisId  path      string                                 true  "分析 ID"
// @Success      200         {object}  handler.VisualizationNodeTreeResponse
// @Failure      400         {object}  errors.AppError
// @Failure      401         {object}  errors.AppError
// @Failure      404         {object}  errors.AppError
// @Failure      500         {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis/visualization-node-tree/{analysisId} [get]
func (h *AnalysisHandler) VisualizationNodeTree(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	analysisID := strings.TrimSpace(c.Param("analysisId"))
	analysisIDInt, err := strconv.ParseInt(analysisID, 10, 64)
	if err != nil || analysisIDInt <= 0 {
		c.Error(errors.NewValidationError("analysisId must be a positive integer"))
		return
	}

	analysisItem, err := h.analysisService.GetAnalysisByID(c.Request.Context(), analysisIDInt)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("analysis not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get analysis").WithDetails(err.Error()))
		return
	}

	dagDefinition, err := h.workflowService.GetWorkflowVisByWorkflowID(c.Request.Context(), analysisItem.WorkflowID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			c.Error(errors.NewNotFoundError("workflow not found"))
			return
		}
		c.Error(errors.NewInternalServerError("failed to get workflow visualization").WithDetails(err.Error()))
		return
	}

	nodesAny, _ := dagDefinition["nodes"].([]any)
	scriptOrder := make([]string, 0, len(nodesAny))
	scriptNames := make(map[string]string)
	scriptSet := make(map[string]struct{})
	for _, nodeAny := range nodesAny {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		scriptID := strings.TrimSpace(fmt.Sprintf("%v", node["script_id"]))
		if scriptID == "" {
			continue
		}
		if _, exists := scriptSet[scriptID]; !exists {
			scriptSet[scriptID] = struct{}{}
			scriptOrder = append(scriptOrder, scriptID)
		}

		scriptName := strings.TrimSpace(fmt.Sprintf("%v", node["name"]))
		if scriptName == "" || scriptName == "<nil>" {
			scriptName = strings.TrimSpace(fmt.Sprintf("%v", node["script_name"]))
		}
		if scriptName == "" || scriptName == "<nil>" {
			scriptName = scriptID
		}
		scriptNames[scriptID] = scriptName
	}

	analysisNodes, err := h.analysisService.ListAnalysisNodesByAnalysisID(c.Request.Context(), analysisIDInt)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to list analysis nodes").WithDetails(err.Error()))
		return
	}

	grouped := make(map[string][]*types.AnalysisNode)
	for _, node := range analysisNodes {
		script, err := h.workflowService.GetScriptByID(c.Request.Context(), node.ScriptID)
		if err != nil {
			return
		}
		if node == nil {
			continue
		}
		if len(scriptSet) > 0 {
			if _, ok := scriptSet[script.ScriptID]; !ok {
				continue
			}
		}
		grouped[script.ScriptID] = append(grouped[script.ScriptID], node)
		if _, exists := scriptNames[script.ScriptID]; !exists || strings.TrimSpace(scriptNames[script.ScriptID]) == "" {
			scriptNames[script.ScriptID] = script.ScriptID
		}
	}

	result := make([]VisualizationNodeTreeItem, 0)
	if len(scriptOrder) > 0 {
		for _, scriptID := range scriptOrder {
			result = append(result, VisualizationNodeTreeItem{
				ScriptID:   scriptID,
				ScriptName: scriptNames[scriptID],
				Children:   grouped[scriptID],
			})
		}
	} else {
		for scriptID, children := range grouped {
			result = append(result, VisualizationNodeTreeItem{
				ScriptID:   scriptID,
				ScriptName: scriptNames[scriptID],
				Children:   children,
			})
		}
		sort.Slice(result, func(i, j int) bool {
			return result[i].ScriptID < result[j].ScriptID
		})
	}

	c.JSON(http.StatusOK, VisualizationNodeTreeResponse{
		AnalysisID: analysisItem.AnalysisID,
		Name:       analysisItem.Name,
		RelationID: strconv.FormatInt(analysisItem.WorkflowID, 10),
		Result:     result,
	})
}

func (h *AnalysisHandler) buildVisualizationNodePayload(c *gin.Context, analysisNode *types.AnalysisNode) (map[string]interface{}, error) {
	b, err := json.Marshal(analysisNode)
	if err != nil {
		return nil, err
	}

	nodeMap := make(map[string]interface{})
	if err := json.Unmarshal(b, &nodeMap); err != nil {
		return nil, err
	}

	nodeMap["status"] = analysisNode.Status
	nodeMap["server_status"] = analysisNode.ServerStatus
	// int64 主键统一转字符串，避免前端 JS 精度丢失。
	nodeMap["analysis_id"] = strconv.FormatInt(analysisNode.AnalysisID, 10)
	// 命令节点没有脚本，前端据此隐藏「Edit Script / Code」等依赖 script_id 的入口。
	isCommandNode := analysisNode.IsCommandNode()
	nodeMap["is_command_node"] = isCommandNode

	// 命令节点没有脚本：容器信息直接取节点上的 ContainerTemplateID。
	if isCommandNode {
		nodeMap["script_id"] = ""
		return h.attachContainerTemplateInfoToNode(c, analysisNode.ContainerTemplateID, nodeMap), nil
	}

	// TODO
	script, err := h.workflowService.GetScriptByID(c.Request.Context(), analysisNode.ScriptID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.NewNotFoundError("script not found")
		}
		return nil, errors.NewInternalServerError("failed to get script").WithDetails(err.Error())
	}
	nodeMap["script_id"] = strconv.FormatInt(script.ID, 10)

	return h.attachContainerInfoToNode(c, script.ID, nodeMap)
}

func (h *AnalysisHandler) attachContainerTemplateInfoToNode(c *gin.Context, templateID int64, node map[string]interface{}) map[string]interface{} {
	if h.containerService == nil || templateID <= 0 {
		return node
	}

	tpl, err := h.containerService.GetContainerTemplateByID(c.Request.Context(), templateID)
	if err != nil || tpl == nil {
		// 模板缺失（历史节点可能已删除模板）时保持节点 payload 原样，避免详情页整体 500。
		return node
	}

	containerImage := strings.TrimSpace(tpl.ImageName)
	status := "pending"
	if containerImage != "" {
		status = "exist"
	}

	name := strings.TrimSpace(tpl.Name)

	node["container_id"] = strconv.FormatInt(templateID, 10)
	node["container_name"] = name
	node["container_image"] = containerImage
	node["image_status"] = status
	return node
}

func (h *AnalysisHandler) attachContainerInfoToNode(c *gin.Context, scriptID int64, node map[string]interface{}) (map[string]interface{}, error) {
	if scriptID == 0 {
		return node, nil
	}

	snapshot, err := h.workflowService.GetScriptContainerSnapshotByScriptID(c.Request.Context(), scriptID)
	if err != nil {
		if stderrs.Is(err, gorm.ErrRecordNotFound) {
			return node, nil
		}
		return nil, err
	}

	containerID := snapshot.ContainerID
	node["container_id"] = strconv.FormatInt(containerID, 10)
	node["container_name"] = ""
	node["container_image"] = ""
	node["image_status"] = "pending"

	node["container_name"] = strings.TrimSpace(snapshot.ContainerName)

	// 镜像名直接存在容器模板绑定行上：非空即视为模板已绑定镜像（"exist"），否则回落为 "pending"。
	containerImage := strings.TrimSpace(snapshot.ImageName)
	status := "pending"
	if containerImage != "" {
		status = "exist"
	}

	node["container_image"] = containerImage
	node["image_status"] = status

	return node, nil
}

func visualizationResultsPath(outputDir, scriptType string, cfg *config.Config) (VisualizationResultResponse, error) {
	result := VisualizationResultResponse{
		Images: make([]map[string]interface{}, 0),
		Tables: make([]map[string]interface{}, 0),
		HTMLs:  make([]map[string]interface{}, 0),
	}

	outputDir = strings.TrimSpace(outputDir)
	if outputDir == "" {
		return result, nil
	}
	// if scriptType == "qmd" {
	// 	fullPath := filepath.Join(path, "output.md")
	// 	if _, err := os.Stat(fullPath); os.IsNotExist(err) {
	// 		return result, nil
	// 	}
	// 	markdownItem, err := buildMarkdownOutput(fullPath, cfg)
	// 	if err != nil {
	// 		return result, err
	// 	}
	// 	result.Tables = append(result.Tables, markdownItem)
	// 	return result, nil
	// }

	outputEntries, err := os.ReadDir(outputDir)

	if err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return result, err
	}

	imageGroups := make(map[string][]map[string]interface{})
	for _, entry := range outputEntries {
		if entry.IsDir() {
			continue
		}

		filename := entry.Name()
		fullPath := filepath.Join(outputDir, filename)
		lowerName := strings.ToLower(filename)

		switch {
		case isImageFile(lowerName) && scriptType != "qmd":
			imageItem := buildImageOutput(fullPath, cfg)
			baseName := imageGroupName(filename)
			imageGroups[baseName] = append(imageGroups[baseName], imageItem)
		case strings.HasSuffix(lowerName, ".html") && scriptType != "qmd":
			htmlItem := buildHTMLOutput(fullPath, cfg)
			result.HTMLs = append(result.HTMLs, htmlItem)
		case isTableFile(lowerName) && scriptType != "qmd":
			tableItem, err := buildTableOutput(fullPath, cfg, 10)
			if err != nil {
				return result, err
			}
			result.Tables = append(result.Tables, tableItem)
		case strings.HasSuffix(lowerName, ".md"):
			markdownItem, err := buildMarkdownOutput(fullPath, cfg)
			if err != nil {
				return result, err
			}
			result.Tables = append(result.Tables, markdownItem)
		}

	}

	groupNames := make([]string, 0, len(imageGroups))
	for groupName := range imageGroups {
		groupNames = append(groupNames, groupName)
	}
	sort.Strings(groupNames)

	for _, groupName := range groupNames {
		group := imageGroups[groupName]
		if len(group) == 0 {
			continue
		}

		urls := make([]map[string]string, 0, len(group))
		for _, img := range group {
			url, _ := img["url"].(string)
			format := strings.TrimPrefix(strings.ToLower(filepath.Ext(url)), ".")
			if strings.HasSuffix(strings.ToLower(url), ".download.pdf") {
				format = "pdf"
			}
			urls = append(urls, map[string]string{
				"format": format,
				"url":    url,
			})
		}

		// 同一组内可能同时存在 plot.pdf 与 plot.png：主 url/data 优先取位图，
		// 否则前端会拿到 pdf 链接而去下载文件而不是内联预览。pdf 仍保留在 urls 中。
		primary := group[0]
		for _, img := range group {
			url, _ := img["url"].(string)
			if isPreferredImageURL(url) {
				primary = img
				break
			}
		}

		merged := map[string]interface{}{}
		for k, v := range primary {
			merged[k] = v
		}
		merged["urls"] = urls
		result.Images = append(result.Images, merged)
	}

	sort.Slice(result.Tables, func(i, j int) bool {
		a, _ := result.Tables[i]["order"].(int)
		b, _ := result.Tables[j]["order"].(int)
		return a > b
	})

	return result, nil
}

func isImageFile(name string) bool {
	return strings.HasSuffix(name, ".png") ||
		strings.HasSuffix(name, ".jpg") ||
		strings.HasSuffix(name, ".jpeg") ||
		strings.HasSuffix(name, ".pdf") ||
		strings.HasSuffix(name, ".download.pdf")
}

func isTableFile(name string) bool {
	return strings.HasSuffix(name, ".csv") ||
		// strings.HasSuffix(name, ".md") ||
		strings.HasSuffix(name, ".tsv") ||
		strings.HasSuffix(name, ".txt") ||
		strings.HasSuffix(name, ".xlsx") ||
		strings.HasSuffix(name, ".info") ||
		strings.HasSuffix(name, ".vis") ||
		strings.HasSuffix(name, ".feature.list") ||
		strings.HasSuffix(name, ".diff") ||
		strings.HasSuffix(name, ".log") ||
		strings.HasSuffix(name, ".download.tsv")
}

func imageGroupName(filename string) string {
	name := strings.TrimSuffix(filename, filepath.Ext(filename))
	if strings.HasSuffix(strings.ToLower(filename), ".download.pdf") {
		name = strings.TrimSuffix(filename, ".download.pdf")
	}
	return name
}

// isPreferredImageURL 判断 url 是否指向优先展示的位图（png/jpg/jpeg）。
//
// 同一图片组内同时存在 pdf 与位图时，主 url 使用位图；pdf 仅作为 urls 列表中的备选项。
func isPreferredImageURL(url string) bool {
	lower := strings.ToLower(url)
	if strings.HasSuffix(lower, ".download.pdf") || strings.HasSuffix(lower, ".pdf") {
		return false
	}
	return strings.HasSuffix(lower, ".png") ||
		strings.HasSuffix(lower, ".jpg") ||
		strings.HasSuffix(lower, ".jpeg")
}

func buildImageOutput(path string, cfg *config.Config) map[string]interface{} {
	url := buildAnalysisFileURL(path, cfg)
	filename := filepath.Base(path)
	data := url

	lowerName := strings.ToLower(path)
	if strings.HasSuffix(lowerName, ".download.pdf") {
		filename = strings.TrimSuffix(filename, ".download.pdf")
		data = strings.TrimSuffix(url, ".download.pdf") + ".png"
	} else if strings.HasSuffix(lowerName, ".pdf") {
		filename = strings.TrimSuffix(filename, ".pdf")
	} else {
		filename = strings.TrimSuffix(filename, filepath.Ext(filename))
	}

	return map[string]interface{}{
		"data":     data,
		"type":     "img",
		"filename": filename,
		"url":      url,
	}
}

func buildHTMLOutput(path string, cfg *config.Config) map[string]interface{} {
	url := buildAnalysisFileURL(path, cfg)
	return map[string]interface{}{
		"data":     url,
		"type":     "img",
		"filename": filepath.Base(path),
		"url":      url,
	}
}
func buildMarkdownOutput(path string, cfg *config.Config) (map[string]interface{}, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	item := map[string]interface{}{
		"data":     string(content),
		"type":     "md",
		"filename": filepath.Base(path),
		"url":      buildAnalysisFileURL(path, cfg),
	}
	return item, nil
}

func buildTableOutput(path string, cfg *config.Config, rowLimit int) (map[string]interface{}, error) {
	item := map[string]interface{}{
		"data":     "",
		"order":    0,
		"type":     "table",
		"filename": filepath.Base(path),
		"url":      buildAnalysisFileURL(path, cfg),
	}

	name := strings.ToLower(path)
	switch {
	case strings.HasSuffix(name, ".download.tsv"):
		item["data"] = []interface{}{}
		item["type"] = "download"
		return item, nil
	case strings.HasSuffix(name, ".csv"):
		tableData, err := readDelimitedTable(path, ',', rowLimit)
		if err != nil {
			return nil, err
		}
		item["data"] = tableData
		return item, nil
	case strings.HasSuffix(name, ".tsv"):
		tableData, err := readDelimitedTable(path, '\t', rowLimit)
		if err != nil {
			return nil, err
		}
		item["data"] = tableData
		return item, nil
	case strings.HasSuffix(name, ".vis"):
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var data interface{}
		if err := json.Unmarshal(raw, &data); err != nil {
			item["data"] = string(raw)
		} else {
			item["data"] = data
		}
		item["type"] = strings.TrimSuffix(filepath.Base(path), ".vis")
		return item, nil
	case strings.HasSuffix(name, ".diff"):
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var data interface{}
		if err := json.Unmarshal(raw, &data); err != nil {
			item["data"] = string(raw)
		} else {
			item["data"] = data
		}
		item["type"] = "diff"
		item["order"] = 11
		return item, nil
	case strings.HasSuffix(name, ".feature.list"):
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		item["data"] = string(content)
		item["type"] = "feature_list"
		item["order"] = 9
		return item, nil
	case strings.HasSuffix(name, ".info"):
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		item["data"] = string(content)
		item["type"] = "info"
		item["order"] = 10
		return item, nil
	// case strings.HasSuffix(name, ".md"):
	// content, err := os.ReadFile(path)
	// if err != nil {
	// 	return nil, err
	// }
	// item["data"] = string(content)
	// item["type"] = "md"
	// item["order"] = 10
	// 	return item, nil
	case strings.HasSuffix(name, ".xlsx"):
		item["data"] = []interface{}{}
		item["type"] = "download"
		return item, nil
	default:
		content, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		item["data"] = string(content)
		item["type"] = "string"
		return item, nil
	}
}

func readDelimitedTable(path string, sep rune, rowLimit int) (map[string]interface{}, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	r := csv.NewReader(f)
	r.Comma = sep
	r.FieldsPerRecord = -1

	records := make([][]string, 0, rowLimit+1)
	for {
		rec, err := r.Read()
		if err != nil {
			if stderrs.Is(err, os.ErrClosed) {
				return nil, err
			}
			if stderrs.Is(err, io.EOF) {
				break
			}
			if stderrs.Is(err, csv.ErrFieldCount) {
				records = append(records, rec)
				if len(records) > rowLimit {
					break
				}
				continue
			}
			return nil, err
		}
		records = append(records, rec)
		if rowLimit > 0 && len(records) > rowLimit {
			break
		}
	}

	nrow := 0
	ncol := 0
	if len(records) > 0 {
		ncol = len(records[0])
		nrow = len(records) - 1
	}

	tables := make([][]string, 0, len(records))
	tables = append(tables, records...)

	return map[string]interface{}{
		"nrow":   nrow,
		"ncol":   ncol,
		"tables": tables,
	}, nil
}

func buildAnalysisFileURL(path string, cfg *config.Config) string {
	p := filepath.Clean(path)
	p = filepath.ToSlash(p)

	base := ""
	if cfg != nil && cfg.Storage != nil {
		base = strings.TrimSpace(cfg.Storage.BaseDir)
	}

	if base != "" {
		base = filepath.Clean(base)
		base = filepath.ToSlash(base)
		analysisBaseDir := fmt.Sprintf("%s/analysis", base)
		dataBaseDir := fmt.Sprintf("%s/data", base)
		if strings.HasPrefix(p, analysisBaseDir) {
			rel := strings.TrimPrefix(p, analysisBaseDir)
			if !strings.HasPrefix(rel, "/") {
				rel = "/" + rel
			}
			return "/images-analysis" + rel
		} else if strings.HasPrefix(p, dataBaseDir) {
			rel := strings.TrimPrefix(p, dataBaseDir)
			if !strings.HasPrefix(rel, "/") {
				rel = "/" + rel
			}
			return "/data-analysis" + rel
		}
	}

	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return "/images-analysis" + p
}

// RuntimeSnapshot godoc
// @Summary      分析运行时快照
// @Description  兼容 Python POST /analysis-runtime/snapshot，返回节点状态分布、完成度、运行信息以及分析状态
// @Tags         分析
// @Accept       json
// @Produce      json
// @Param        request  body      handler.runtimeSnapshotRequest  true  "查询参数"
// @Success      200      {object}  handler.runtimeSnapshotResponse
// @Failure      400      {object}  errors.AppError
// @Failure      401      {object}  errors.AppError
// @Failure      404      {object}  errors.AppError
// @Failure      500      {object}  errors.AppError
// @Security     Bearer
// @Router       /analysis-runtime/snapshot [post]
func (h *AnalysisHandler) RuntimeSnapshot(c *gin.Context) {
	if _, ok := getCurrentUserID(c); !ok {
		return
	}

	var req runtimeSnapshotRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.Error(errors.NewValidationError("invalid request body").WithDetails(err.Error()))
		return
	}

	analysisIDParam := strings.TrimSpace(req.AnalysisID)
	if analysisIDParam == "" {
		c.Error(errors.NewValidationError("analysis_id is required"))
		return
	}

	analysisID, err := strconv.ParseInt(analysisIDParam, 10, 64)
	if err != nil {
		c.Error(errors.NewValidationError("invalid analysis_id").WithDetails(err.Error()))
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

	runtimeEngine := dagruntime.NewRuntimeEngine(h.analysisRepo)
	// 对齐 Python get_runtime_snapshot：统计前先刷新一次 ready 状态。
	// 刷新失败不影响快照读取，仅记录日志。
	if err := runtimeEngine.RefreshReadyStatus(c.Request.Context(), analysisItem.ID); err != nil {
		logger.Warnf(c.Request.Context(), "[RuntimeSnapshot] refresh ready status failed, analysis_id=%d err=%v", analysisItem.ID, err)
	}

	snapshot, err := runtimeEngine.GetSnapshot(c.Request.Context(), analysisItem.ID)
	if err != nil {
		c.Error(errors.NewInternalServerError("failed to get runtime snapshot").WithDetails(err.Error()))
		return
	}

	resp := runtimeSnapshotResponse{
		AnalysisID:        analysisIDParam,
		TotalNodes:        snapshot.TotalNodes,
		StatusCount:       buildRuntimeStatusCount(snapshot.StatusCount),
		CompletedCount:    snapshot.CompletedCount,
		CompletionPercent: snapshot.CompletionPercent,
		ReadyCount:        snapshot.ReadyCount,
		RunningCount:      snapshot.RunningCount,
		IsFinished:        snapshot.IsFinished,
		// RunningInfo:       h.resolveRunningInfo(c.Request.Context(), analysisItem, snapshot),
		Status:  analysisItem.JobStatus,
		IsCache: resolveAnalysisIsCache(analysisItem),
		// ServerStatus: analysisItem.ServerStatus,
	}

	// 附带工作流可视化 DAG，并按 analysis_nodes 的运行态给每个节点补 runtime，
	// 让前端在快照面板里直接预览「每个节点正在运行 / 已完成 / 失败」的 job 情况。
	h.attachRuntimeDagDefinition(c.Request.Context(), analysisItem, &resp)

	c.JSON(http.StatusOK, resp)
}

// attachRuntimeDagDefinition 读取工作流可视化 DAG 并写入快照响应。
// 任何一步失败都只记录日志并保持 dag_definition 为空，不影响快照主体字段。
func (h *AnalysisHandler) attachRuntimeDagDefinition(ctx context.Context, analysis *types.AnalysisWorkflow, resp *runtimeSnapshotResponse) {
	if analysis == nil || resp == nil || analysis.WorkflowID <= 0 || h.workflowService == nil {
		return
	}

	workflow, err := h.workflowService.GetWorkflowByID(ctx, analysis.WorkflowID)
	if err != nil || workflow == nil {
		if err != nil {
			logger.Warnf(ctx, "[RuntimeSnapshot] get workflow failed, analysis_id=%d workflow_id=%d err=%v", analysis.ID, analysis.WorkflowID, err)
		}
		return
	}
	resp.WorkflowID = strconv.FormatInt(workflow.ID, 10)
	resp.WorkflowName = workflow.Name

	dag, err := h.workflowService.GetWorkflowVisForEditor(ctx, workflow)
	if err != nil {
		logger.Warnf(ctx, "[RuntimeSnapshot] get workflow vis failed, analysis_id=%d workflow_id=%d err=%v", analysis.ID, analysis.WorkflowID, err)
		return
	}
	if len(dag) == 0 {
		return
	}
	resp.DagDefinition = dag

	nodes, err := h.analysisRepo.ListAnalysisNodesByAnalysisID(ctx, analysis.ID)
	if err != nil {
		logger.Warnf(ctx, "[RuntimeSnapshot] list analysis nodes failed, analysis_id=%d err=%v", analysis.ID, err)
		return
	}
	annotateWorkflowVisRuntime(dag, nodes)
}

// // resolveAnalysisByIDParam 兼容前端传数字主键或 analysis_id(UUID) 两种形式。
// func (h *AnalysisHandler) resolveAnalysisByIDParam(ctx context.Context, raw string) (*types.AnalysisWorkflow, error) {
// 	if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
// 		item, err := h.analysisService.GetAnalysisByID(ctx, id)
// 		if err == nil {
// 			return item, nil
// 		}
// 		if !stderrs.Is(err, gorm.ErrRecordNotFound) {
// 			return nil, err
// 		}
// 	}
// 	return h.analysisService.GetAnalysisByAnalysisID(ctx, raw)
// }

// resolveRunningInfo 优先返回调度器内存中的运行条目（对齐 Python running_dag_registry）；
// 调度器不可见时按 DB 状态兜底，保证 running_info 非空即代表 DAG 仍在运行。
func (h *AnalysisHandler) resolveRunningInfo(
	ctx context.Context,
	analysis *types.AnalysisWorkflow,
	snapshot *dagruntime.RuntimeSnapshot,
) *interfaces.DagRunningInfo {
	if analysis == nil {
		return nil
	}

	if orchestrator := h.schedulers.Resolve(analysis.SchedulerMode); orchestrator != nil {
		info, err := orchestrator.GetRunningInfo(ctx, analysis.ID)
		if err != nil {
			logger.Warnf(ctx, "[RuntimeSnapshot] get running info failed, analysis_id=%d err=%v", analysis.ID, err)
		} else if info != nil {
			return info
		}
	}

	jobRunning := strings.EqualFold(strings.TrimSpace(analysis.JobStatus), "running")
	nodeRunning := snapshot != nil && snapshot.RunningCount > 0
	if !jobRunning && !nodeRunning {
		return nil
	}

	return &interfaces.DagRunningInfo{
		AnalysisID:     analysis.ID,
		TaskName:       fmt.Sprintf("dag-run-%d", analysis.ID),
		Status:         "running",
		StartedAt:      analysis.UpdatedAt,
		UpdatedAt:      analysis.UpdatedAt,
		MaxConcurrency: 1,
		QueueSize:      64,
		PollIntervalMs: 500,
	}
}

// buildRuntimeStatusCount 以固定状态桶为基础合并实际统计值，未出现的状态补 0。
func buildRuntimeStatusCount(counts map[string]int) map[string]int {
	result := make(map[string]int, len(runtimeStatusKeys)+len(counts))
	for _, key := range runtimeStatusKeys {
		result[key] = 0
	}
	for key, value := range counts {
		result[key] = value
	}
	return result
}

// normalizeRuntimeNodeID 与 compiler 的 nodeIDBase 同口径（空白折叠为下划线），
// 用于把 analysis_nodes.node_id 对回 dag_definition 里的节点 id。
func normalizeRuntimeNodeID(raw string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(raw)), "_")
}

// runtimeVisNodeID 取出可视化 DAG 节点的稳定 id（node_id 优先，其次 id）。
func runtimeVisNodeID(node map[string]any) string {
	for _, key := range []string{"node_id", "id"} {
		value, ok := node[key]
		if !ok {
			continue
		}
		if id := strings.TrimSpace(fmt.Sprintf("%v", value)); id != "" && id != "<nil>" {
			return id
		}
	}
	return ""
}

// annotateWorkflowVisRuntime 把 analysis_nodes 的运行时状态按节点 id 聚合后写回
// 可视化 DAG 的每个节点（node["runtime"]）。scatter 展开的节点 id 形如
// "<dagNodeID>_<sample>"，这里按「最长 id 前缀」匹配，避免 id 互为前缀时误判。
func annotateWorkflowVisRuntime(dag map[string]any, nodes []*types.AnalysisNode) {
	if len(dag) == 0 || len(nodes) == 0 {
		return
	}
	dagNodes, _ := dag["nodes"].([]any)
	if len(dagNodes) == 0 {
		return
	}

	type dagNodeEntry struct {
		id         string
		normalized string
		node       map[string]any
	}

	entries := make([]dagNodeEntry, 0, len(dagNodes))
	for _, nodeAny := range dagNodes {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			continue
		}
		id := runtimeVisNodeID(node)
		if id == "" {
			continue
		}
		entries = append(entries, dagNodeEntry{id: id, normalized: normalizeRuntimeNodeID(id), node: node})
	}
	if len(entries) == 0 {
		return
	}
	// 最长 id 优先：父节点 id 是子节点 id 前缀时（如 a / a_1），先匹配更具体的节点。
	sort.SliceStable(entries, func(i, j int) bool {
		return len(entries[i].normalized) > len(entries[j].normalized)
	})

	grouped := make(map[string][]*types.AnalysisNode, len(entries))
	for _, runtimeNode := range nodes {
		if runtimeNode == nil {
			continue
		}
		runtimeID := normalizeRuntimeNodeID(runtimeNode.NodeID)
		if runtimeID == "" {
			continue
		}
		for _, entry := range entries {
			if runtimeID == entry.normalized || strings.HasPrefix(runtimeID, entry.normalized+"_") {
				grouped[entry.id] = append(grouped[entry.id], runtimeNode)
				break
			}
		}
	}

	for _, entry := range entries {
		jobs := grouped[entry.id]
		if len(jobs) == 0 {
			continue
		}
		entry.node["runtime"] = buildWorkflowNodeRuntime(jobs)
	}
	dag["nodes"] = dagNodes
}

// buildWorkflowNodeRuntime 把一个 DAG 节点下的多个运行时 job 聚合成画布需要的
// 状态摘要：总数、正在运行 / 已完成 / 失败计数以及 job 明细。
func buildWorkflowNodeRuntime(nodes []*types.AnalysisNode) workflowNodeRuntime {
	runtime := workflowNodeRuntime{
		StatusCount: make(map[string]int, len(nodes)),
		Jobs:        make([]workflowNodeRuntimeJob, 0, len(nodes)),
	}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		status := strings.TrimSpace(strings.ToLower(node.Status))
		if status == "" {
			status = dagruntime.StatusPending
		}
		runtime.Total++
		runtime.StatusCount[status]++
		switch status {
		case dagruntime.StatusDone, dagruntime.StatusCached:
			runtime.CompletedCount++
		case dagruntime.StatusRunning, dagruntime.StatusSubmitted:
			runtime.RunningCount++
		case dagruntime.StatusFailed, dagruntime.StatusStopped:
			runtime.FailedCount++
		}
		runtime.Jobs = append(runtime.Jobs, workflowNodeRuntimeJob{
			AnalysisNodeID: node.AnalysisNodeID,
			ID:             strconv.FormatInt(node.ID, 10),
			Name:           node.Name,
			SampleID:       node.SampleID,
			Status:         status,
			ServerStatus:   node.ServerStatus,
			CacheHit:       node.CacheHit,
			ExitCode:       node.ExitCode,
			ErrorMessage:   node.ErrorMessage,
			JobID:          node.JobID,
			PID:            node.PID,
			StartedAt:      node.StartedAt,
			FinishedAt:     node.FinishedAt,
		})
	}
	runtime.Status = aggregateWorkflowNodeStatus(runtime.StatusCount, runtime.Total)
	return runtime
}

// aggregateWorkflowNodeStatus 把一个节点的多个 job 状态折叠成单个展示状态。
// 优先级：运行中 > 失败 > 完成 > 就绪 > 等待。
func aggregateWorkflowNodeStatus(counts map[string]int, total int) string {
	if total == 0 {
		return ""
	}
	if counts[dagruntime.StatusRunning]+counts[dagruntime.StatusSubmitted] > 0 {
		return dagruntime.StatusRunning
	}
	if counts[dagruntime.StatusFailed]+counts[dagruntime.StatusStopped] > 0 {
		return dagruntime.StatusFailed
	}
	finished := counts[dagruntime.StatusDone] + counts[dagruntime.StatusCached]
	if finished >= total {
		if counts[dagruntime.StatusDone] == 0 && counts[dagruntime.StatusCached] > 0 {
			return dagruntime.StatusCached
		}
		return dagruntime.StatusDone
	}
	if counts[dagruntime.StatusReady] > 0 {
		return dagruntime.StatusReady
	}
	if counts[dagruntime.StatusPending] > 0 {
		return dagruntime.StatusPending
	}
	return dagruntime.StatusPending
}

// resolveAnalysisIsCache 兼容 Python nextflow.is_cache：Go 侧持久化在 request_param.is_cache，
// 未记录时回退到 cache_type（非 rerun_all 即视为启用缓存）。
func resolveAnalysisIsCache(analysis *types.AnalysisWorkflow) bool {
	if analysis == nil {
		return false
	}

	if strings.TrimSpace(analysis.RequestParam) != "" {
		params := map[string]any{}
		if err := json.Unmarshal([]byte(analysis.RequestParam), &params); err == nil {
			if value, ok := params["is_cache"]; ok {
				if enabled, isBool := value.(bool); isBool {
					return enabled
				}
			}
		}
	}

	return analysis.CacheType != types.CacheTypeRerunAll
}
