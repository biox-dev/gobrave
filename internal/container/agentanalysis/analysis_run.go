package agentanalysis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/analysisform"
	"github.com/biox-dev/gobrave/internal/config"
	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/compiler"
	"github.com/biox-dev/gobrave/internal/dag/scheduler"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// 本文件实现「分析运行（nextflow 行）」级别的能力：
//   - runtimecontext.AnalysisCreator（create_analysis_workflow）：为工作流新建一次运行，见 analysis_create.go；
//   - runtimecontext.AnalysisUpdater（update_analysis_workflow）：改名 / 改参数 / 改缓存策略；
//   - runtimecontext.AnalysisRunner（run_analysis_workflow）：提交一次运行交给所属调度器并阻塞等待终态。
//
// 两者共用同一个「保存 + 编译」流程，与 handler.SaveAnalysisController 完全同口径：
//  1. 按工作流表单（analysisform.BuildParseAnalysisResult）把 request_param 解析成
//     parse_analysis_result；
//  2. 静态图调度器需要时把 DAG 编译成 analysis_nodes / analysis_edges 并随保存落库
//     （compiler.BuildRuntimeTasks）；
//  3. analysisService.SaveAnalysisController 负责写 params.json、重置节点状态与缓存策略；
//  4. run_analysis_workflow 额外调用 orchestrator.StartAsync，然后通过
//     orchestrator.WaitForAnalysis 等待调度器在写入终态后发出完成通知。
//
// 这样 Agent 侧的分析提交与 UI 侧不会产生两套语义。

// analysisManager 同时实现 runtimecontext.AnalysisCreator / AnalysisUpdater / AnalysisRunner。
type analysisManager struct {
	analysisSvc interfaces.AnalysisService
	workflowSvc interfaces.WorkflowService
	projectRepo interfaces.ProjectRepository
	dataSvc     interfaces.DataService
	schedulers  *scheduler.Registry
	// nodeRunner 用于任务查询 / 等待时分派到分析节点任务。
	nodeRunner runtimecontext.AnalysisNodeRunner
	// containerRepo 用于把节点对应的容器实例附到任务状态中（可为 nil）。
	containerRepo interfaces.ContainerRepository
	// cfg 用于解析统一配置的默认调度器（scheduler.default），可为 nil。
	cfg *config.Config
}

// 分析运行管理器同时实现统一任务查询端口（get_task / wait_task）。
var (
	_ runtimecontext.AnalysisRunner = (*analysisManager)(nil)
	_ runtimecontext.TaskService    = (*analysisManager)(nil)
)

// NewManager 构建「创建 / 更新 / 提交分析运行」执行器并注入内置工具体系。
func NewManager(
	analysisSvc interfaces.AnalysisService,
	workflowSvc interfaces.WorkflowService,
	projectRepo interfaces.ProjectRepository,
	dataSvc interfaces.DataService,
	schedulers *scheduler.Registry,
	nodeRunner runtimecontext.AnalysisNodeRunner,
	containerRepo interfaces.ContainerRepository,
	cfg *config.Config,
) runtimecontext.AnalysisRunner {
	return &analysisManager{
		analysisSvc:   analysisSvc,
		workflowSvc:   workflowSvc,
		projectRepo:   projectRepo,
		dataSvc:       dataSvc,
		schedulers:    schedulers,
		nodeRunner:    nodeRunner,
		containerRepo: containerRepo,
		cfg:           cfg,
	}
}

// UpdateAnalysis 更新分析运行的分析名称 / 请求参数 / 缓存策略。
func (m *analysisManager) UpdateAnalysis(ctx context.Context, in runtimecontext.AnalysisUpdateInput) (runtimecontext.AnalysisUpdateResult, error) {
	// params.json 文件编辑：以磁盘正文为基准编辑，再解析回 request_param 走统一校验流程。
	if in.File != "" {
		if in.File != runtimecontext.ResourceFileParams {
			return runtimecontext.AnalysisUpdateResult{}, fmt.Errorf("update_analysis_workflow: unsupported file %q (expected params)", in.File)
		}
		if in.RequestParam != nil {
			return runtimecontext.AnalysisUpdateResult{}, fmt.Errorf("update_analysis_workflow: file edit cannot be combined with request_param; choose one style")
		}
		analysis, err := m.analysisSvc.GetAnalysisByID(ctx, in.AnalysisID)
		if err != nil {
			return runtimecontext.AnalysisUpdateResult{}, fmt.Errorf("update_analysis_workflow: failed to load analysis %d: %w", in.AnalysisID, err)
		}
		current, err := os.ReadFile(analysis.ParamsFile())
		if err != nil && !os.IsNotExist(err) {
			return runtimecontext.AnalysisUpdateResult{}, fmt.Errorf("update_analysis_workflow: failed to read params.json: %w", err)
		}
		edit := runtimecontext.ResourceFileEdit{File: in.File, Content: in.Content, OldString: in.OldString, NewString: in.NewString}
		after, err := edit.Apply(string(current))
		if err != nil {
			return runtimecontext.AnalysisUpdateResult{}, fmt.Errorf("update_analysis_workflow: %w", err)
		}
		params := map[string]any{}
		if err := json.Unmarshal([]byte(after), &params); err != nil {
			return runtimecontext.AnalysisUpdateResult{}, fmt.Errorf("update_analysis_workflow: params edit produced invalid JSON: %w", err)
		}
		in.RequestParam = params
	}

	// update 只负责修改：至少要给出一个可更新字段（run 由工具层单独负责）。
	if in.AnalysisName == nil && in.RequestParam == nil && in.CacheType == nil {
		return runtimecontext.AnalysisUpdateResult{}, fmt.Errorf("update_analysis_workflow: at least one of analysis_name / request_param / cache_type is required")
	}

	prepared, err := m.prepare(ctx, analysisUpdateRequest{
		projectID:    in.ProjectID,
		analysisID:   in.AnalysisID,
		analysisName: in.AnalysisName,
		requestParam: in.RequestParam,
		cacheType:    in.CacheType,
	}, "update_analysis_workflow")
	if err != nil {
		return runtimecontext.AnalysisUpdateResult{}, err
	}
	originalName := prepared.analysis.Name

	saved, _, _, err := m.save(ctx, prepared, "update_analysis_workflow")
	if err != nil {
		return runtimecontext.AnalysisUpdateResult{}, err
	}

	changed := make([]string, 0, 3)
	if in.AnalysisName != nil && prepared.analysisName() != originalName {
		changed = append(changed, "analysis_name")
	}
	if in.RequestParam != nil {
		changed = append(changed, "request_param")
	}
	if in.CacheType != nil && prepared.cacheType != prepared.analysis.CacheType {
		changed = append(changed, "cache_type")
	}

	return runtimecontext.AnalysisUpdateResult{
		AnalysisBrief: m.brief(ctx, saved, prepared.orchestrator),
		Changed:       changed,
	}, nil
}

// RunAnalysis 提交分析运行并阻塞等待其进入终态。
//
// 运行参数固定使用分析记录上已保存的 request_param（改参数走 create / update），
// cache_type 为空时沿用记录上的值。提交后由调度器通过 WaitForAnalysis 通知终态
// （写入 job_status 之后），返回状态、日志与节点状态分布。
func (m *analysisManager) RunAnalysis(ctx context.Context, in runtimecontext.AnalysisRunInput) (runtimecontext.AnalysisRunResult, error) {
	saved, orchestrator, err := m.submitAnalysis(ctx, in, "run_analysis_workflow")
	if err != nil {
		return runtimecontext.AnalysisRunResult{}, err
	}
	timeout := defaultAnalysisRunTimeout
	if in.TimeoutSeconds > 0 {
		timeout = time.Duration(in.TimeoutSeconds) * time.Second
	}
	return m.waitForAnalysis(ctx, saved, orchestrator, timeout)
}

// SubmitAnalysisRun 准备并提交一次分析运行，立即返回（不等待终态）。
//
// 返回结果里的 Submitted=true，Status 是提交后读回的当前 job_status（通常为 running）。
func (m *analysisManager) SubmitAnalysisRun(ctx context.Context, in runtimecontext.AnalysisRunInput) (runtimecontext.AnalysisRunResult, error) {
	saved, orchestrator, err := m.submitAnalysis(ctx, in, "run_analysis_workflow")
	if err != nil {
		return runtimecontext.AnalysisRunResult{}, err
	}
	latest := m.loadLatestAnalysis(ctx, saved)
	result := m.analysisRunResult(ctx, latest, orchestrator)
	result.Submitted = true
	return result, nil
}

// submitAnalysis 校验、保存、编译并提交调度器，不等待终态。
func (m *analysisManager) submitAnalysis(ctx context.Context, in runtimecontext.AnalysisRunInput, toolName string) (*types.AnalysisWorkflow, interfaces.DagOrchestrator, error) {
	prepared, err := m.prepare(ctx, analysisUpdateRequest{
		projectID:  in.ProjectID,
		analysisID: in.AnalysisID,
		cacheType:  in.CacheType,
	}, toolName)
	if err != nil {
		return nil, nil, err
	}

	saved, parseResult, dagDefinition, err := m.save(ctx, prepared, toolName)
	if err != nil {
		return nil, nil, err
	}

	// 与 handler.SaveAnalysisController 一致：StartAsync 需要 parse_analysis_result 与
	// DAG 定义，由调度器按各自策略使用（运行时物化的调度器忽略持久化的图）。
	if err := prepared.orchestrator.StartAsync(ctx, saved.ID, parseResult, dagDefinition); err != nil {
		return nil, nil, fmt.Errorf("%s: failed to start scheduler %s: %w", toolName, prepared.orchestrator.Name(), err)
	}
	return saved, prepared.orchestrator, nil
}

// defaultAnalysisRunTimeout 是未显式指定超时时的默认等待时长（1 小时）。
const defaultAnalysisRunTimeout = 60 * time.Minute

// maxAnalysisRunLogBytes 是回传日志的最大字节数（超出时截断保留末尾）。
const maxAnalysisRunLogBytes = 12000

// waitForAnalysis 等待分析进入终态或超时 / 取消。
//
// 终态由调度器在写完 job_status 后通过 WaitForAnalysis 主动通知，这里不再轮询：
// 被唤醒时分析行已可读，因此只需再读一次就能拿到一致的 job_status / 节点分布 / 日志。
func (m *analysisManager) waitForAnalysis(ctx context.Context, analysis *types.AnalysisWorkflow, orchestrator interfaces.DagOrchestrator, timeout time.Duration) (runtimecontext.AnalysisRunResult, error) {
	if analysis == nil {
		return runtimecontext.AnalysisRunResult{}, fmt.Errorf("run_analysis_workflow: analysis is required to wait for completion")
	}

	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	status, waitErr := orchestrator.WaitForAnalysis(waitCtx, analysis.ID)
	if waitErr == nil && strings.TrimSpace(status) != "" {
		// WaitForAnalysis 在持久化终态之后才返回，这里的一次读取即可拿到一致的分析行。
		latest := m.loadLatestAnalysis(ctx, analysis)
		result := m.analysisRunResult(ctx, latest, orchestrator)
		terminalStatus := strings.TrimSpace(status)
		if dagruntime.IsAnalysisTerminalStatus(latest.JobStatus) {
			terminalStatus = latest.JobStatus
		}
		result.Status = terminalStatus
		result.Success = strings.EqualFold(strings.TrimSpace(terminalStatus), types.AnalysisStatusFinished)
		if !result.Success {
			return result, fmt.Errorf("analysis finished with status %s", terminalStatus)
		}
		return result, nil
	}

	// 等待被超时 / 取消（或通知器不可用）：回传当前可观察到的状态，不伪造终态。
	latest := m.loadLatestAnalysis(ctx, analysis)
	result := m.analysisRunResult(ctx, latest, orchestrator)
	switch {
	case errors.Is(waitErr, context.DeadlineExceeded):
		result.Status = "timeout"
		return result, fmt.Errorf("timeout after %s waiting for analysis %d to complete", timeout, analysis.ID)
	case errors.Is(waitErr, context.Canceled):
		result.Status = "canceled"
		return result, waitErr
	case waitErr != nil:
		return result, waitErr
	default:
		return result, fmt.Errorf("analysis %d completed without a terminal status", analysis.ID)
	}
}

// GetAnalysisRunTask 读取分析运行任务当前状态快照（不等待；校验属于 projectID）。
func (m *analysisManager) GetAnalysisRunTask(ctx context.Context, projectID, analysisID int64) (runtimecontext.AnalysisTaskStatus, error) {
	analysis, orchestrator, err := m.loadAnalysisTask(ctx, projectID, analysisID)
	if err != nil {
		return runtimecontext.AnalysisTaskStatus{}, err
	}
	return m.analysisTaskStatus(ctx, analysis, orchestrator, ""), nil
}

// WaitAnalysisRunTask 等待分析运行任务进入终态或超时。
func (m *analysisManager) WaitAnalysisRunTask(ctx context.Context, projectID, analysisID int64, timeoutSeconds int) (runtimecontext.AnalysisTaskStatus, error) {
	analysis, orchestrator, err := m.loadAnalysisTask(ctx, projectID, analysisID)
	if err != nil {
		return runtimecontext.AnalysisTaskStatus{}, err
	}
	if dagruntime.IsAnalysisTerminalStatus(analysis.JobStatus) {
		log, logPath := readAnalysisRunLog(analysis, maxAnalysisRunLogBytes)
		status := m.analysisTaskStatus(ctx, analysis, orchestrator, log)
		if logPath != "" {
			status.LogPath = logPath
		}
		return status, nil
	}
	if orchestrator == nil {
		return runtimecontext.AnalysisTaskStatus{}, fmt.Errorf("unknown scheduler %q on analysis %d", analysis.SchedulerMode, analysis.ID)
	}

	timeout := defaultAnalysisRunTimeout
	if timeoutSeconds > 0 {
		timeout = time.Duration(timeoutSeconds) * time.Second
	}
	result, waitErr := m.waitForAnalysis(ctx, analysis, orchestrator, timeout)
	latest := m.loadLatestAnalysis(ctx, analysis)
	status := m.analysisTaskStatus(ctx, latest, orchestrator, result.Log)
	if result.Status != "" {
		status.Status = result.Status
		status.Terminal = dagruntime.IsAnalysisTerminalStatus(result.Status)
		status.Success = strings.EqualFold(result.Status, types.AnalysisStatusFinished)
	}
	if result.LogPath != "" {
		status.LogPath = result.LogPath
	}
	if waitErr != nil {
		if strings.TrimSpace(status.ErrorMessage) == "" {
			status.ErrorMessage = waitErr.Error()
		}
		return status, waitErr
	}
	return status, nil
}

// GetTask 实现 runtimecontext.TaskService：按 task_type 分派到节点 / 分析运行任务。
func (m *analysisManager) GetTask(ctx context.Context, projectID int64, taskType string, taskID int64) (runtimecontext.AnalysisTaskStatus, error) {
	switch runtimecontext.NormalizeTaskType(taskType) {
	case runtimecontext.TaskTypeAnalysisNode:
		if m.nodeRunner == nil {
			return runtimecontext.AnalysisTaskStatus{}, fmt.Errorf("get_task: analysis node runner is not configured")
		}
		return m.nodeRunner.GetAnalysisNodeTask(ctx, projectID, taskID)
	case runtimecontext.TaskTypeAnalysisWorkflow:
		return m.GetAnalysisRunTask(ctx, projectID, taskID)
	default:
		return runtimecontext.AnalysisTaskStatus{}, fmt.Errorf("get_task: unsupported task_type %q (supported: %s, %s)", taskType, runtimecontext.TaskTypeAnalysisNode, runtimecontext.TaskTypeAnalysisWorkflow)
	}
}

// WaitTask 实现 runtimecontext.TaskService：按 task_type 分派到节点 / 分析运行任务。
func (m *analysisManager) WaitTask(ctx context.Context, projectID int64, taskType string, taskID int64, timeoutSeconds int) (runtimecontext.AnalysisTaskStatus, error) {
	switch runtimecontext.NormalizeTaskType(taskType) {
	case runtimecontext.TaskTypeAnalysisNode:
		if m.nodeRunner == nil {
			return runtimecontext.AnalysisTaskStatus{}, fmt.Errorf("wait_task: analysis node runner is not configured")
		}
		return m.nodeRunner.WaitAnalysisNodeTask(ctx, projectID, taskID, timeoutSeconds)
	case runtimecontext.TaskTypeAnalysisWorkflow:
		return m.WaitAnalysisRunTask(ctx, projectID, taskID, timeoutSeconds)
	default:
		return runtimecontext.AnalysisTaskStatus{}, fmt.Errorf("wait_task: unsupported task_type %q (supported: %s, %s)", taskType, runtimecontext.TaskTypeAnalysisNode, runtimecontext.TaskTypeAnalysisWorkflow)
	}
}

// loadAnalysisTask 读取分析运行并校验其属于 projectID，同时解析其调度器。
func (m *analysisManager) loadAnalysisTask(ctx context.Context, projectID, analysisID int64) (*types.AnalysisWorkflow, interfaces.DagOrchestrator, error) {
	if projectID <= 0 {
		return nil, nil, fmt.Errorf("get_task: project_id is required")
	}
	if analysisID <= 0 {
		return nil, nil, fmt.Errorf("get_task: analysis_id is required")
	}
	if m.analysisSvc == nil {
		return nil, nil, fmt.Errorf("get_task: analysis service is not configured")
	}
	analysis, err := m.analysisSvc.GetAnalysisByID(ctx, analysisID)
	if err != nil || analysis == nil || analysis.ID == 0 {
		return nil, nil, fmt.Errorf("get_task: analysis %d not found in the active project", analysisID)
	}
	if analysis.ProjectID != projectID {
		return nil, nil, fmt.Errorf("get_task: analysis %d does not belong to the active project %d", analysis.ID, projectID)
	}
	var orchestrator interfaces.DagOrchestrator
	if m.schedulers != nil {
		orchestrator = m.schedulers.Resolve(analysis.SchedulerMode)
	}
	return analysis, orchestrator, nil
}

// analysisTaskStatus 组装分析运行任务状态快照（含节点分布与各节点容器实例）。
func (m *analysisManager) analysisTaskStatus(ctx context.Context, analysis *types.AnalysisWorkflow, orchestrator interfaces.DagOrchestrator, log string) runtimecontext.AnalysisTaskStatus {
	if analysis == nil {
		return runtimecontext.AnalysisTaskStatus{}
	}
	jobStatus := strings.TrimSpace(analysis.JobStatus)
	terminal := dagruntime.IsAnalysisTerminalStatus(jobStatus)
	scheduler := types.NormalizeSchedulerMode(analysis.SchedulerMode)
	if orchestrator != nil {
		scheduler = orchestrator.Name()
	}
	status := runtimecontext.AnalysisTaskStatus{
		TaskType:     runtimecontext.TaskTypeAnalysisWorkflow,
		TaskID:       analysis.ID,
		Name:         analysis.Name,
		Status:       jobStatus,
		Terminal:     terminal,
		Success:      terminal && strings.EqualFold(jobStatus, types.AnalysisStatusFinished),
		AnalysisKey:  analysis.AnalysisID,
		Scheduler:    scheduler,
		WorkspaceDir: analysis.Dir(),
		ParamsPath:   analysis.ParamsFile(),
		LogPath:      analysis.WorkflowLogFile(),
		Log:          log,
	}
	if m.analysisSvc != nil {
		if nodes, err := m.analysisSvc.ListAnalysisNodesByAnalysisID(ctx, analysis.ID); err == nil {
			counts := make(map[string]int, 8)
			for _, node := range nodes {
				if node == nil {
					continue
				}
				label := strings.TrimSpace(node.Status.String())
				if label == "" {
					label = "unknown"
				}
				counts[label]++
			}
			status.NodeCount = len(nodes)
			if len(counts) > 0 {
				status.NodeStatusCounts = counts
			}
			instances := listNodeContainers(ctx, m.containerRepo, nodes)
			containers := make([]runtimecontext.AnalysisTaskContainer, 0, len(nodes))
			for _, node := range nodes {
				if node == nil {
					continue
				}
				containers = append(containers, taskContainer(node, instances[node.ID]))
			}
			if len(containers) > 0 {
				status.Containers = containers
			}
		}
	}
	return status
}

// loadLatestAnalysis 读取最新的分析记录；读取失败时回退到传入的快照，保证超时 / 取消
// 分支也能回传工作目录与参数路径。
func (m *analysisManager) loadLatestAnalysis(ctx context.Context, fallback *types.AnalysisWorkflow) *types.AnalysisWorkflow {
	if m.analysisSvc == nil {
		return fallback
	}
	latest, err := m.analysisSvc.GetAnalysisByID(ctx, fallback.ID)
	if err != nil || latest == nil {
		return fallback
	}
	return latest
}

// analysisRunResult 基于分析记录构造运行结果（含工作目录、参数与节点分布）。
func (m *analysisManager) analysisRunResult(ctx context.Context, analysis *types.AnalysisWorkflow, orchestrator interfaces.DagOrchestrator) runtimecontext.AnalysisRunResult {
	if analysis == nil {
		return runtimecontext.AnalysisRunResult{}
	}
	brief := m.brief(ctx, analysis, orchestrator)
	log, logPath := readAnalysisRunLog(analysis, maxAnalysisRunLogBytes)
	return runtimecontext.AnalysisRunResult{
		AnalysisID:       brief.AnalysisID,
		AnalysisKey:      brief.AnalysisKey,
		Scheduler:        brief.SchedulerMode,
		Started:          true,
		Status:           brief.JobStatus,
		Log:              log,
		LogPath:          logPath,
		WorkspaceDir:     brief.WorkspaceDir,
		ParamsPath:       brief.ParamsPath,
		RequestParam:     brief.RequestParam,
		NodeCount:        brief.NodeCount,
		NodeStatusCounts: brief.NodeStatusCounts,
	}
}

// readAnalysisRunLog 读取分析目录下最合适的日志：优先 workflow.log，其次 run.log、
// .nextflow.log、trace.log；返回日志正文与对应路径（都不存在时为空）。
func readAnalysisRunLog(analysis *types.AnalysisWorkflow, maxBytes int) (string, string) {
	if analysis == nil {
		return "", ""
	}
	for _, path := range []string{
		analysis.WorkflowLogFile(),
		analysis.CommandLogFile(),
		analysis.ExecutorLogFile(),
		analysis.TraceFile(),
	} {
		path = strings.TrimSpace(path)
		if path == "" {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil || len(data) == 0 {
			continue
		}
		if maxBytes > 0 && len(data) > maxBytes {
			return "...(truncated)\n" + string(data[len(data)-maxBytes:]), path
		}
		return string(data), path
	}
	return "", ""
}

// analysisUpdateRequest 是 update / run 共用的内部入参。
type analysisUpdateRequest struct {
	projectID    int64
	analysisID   int64
	analysisName *string
	requestParam map[string]any
	cacheType    *int
}

// preparedAnalysis 是校验通过后的执行上下文。
//
// analysis 保持库中读出的原样（analysisName 覆盖值单独保存），便于调用方对比改动；
// 真正生效的名称一律走 name。
type preparedAnalysis struct {
	analysis     *types.AnalysisWorkflow
	name         string
	requestParam map[string]any
	cacheType    int
	orchestrator interfaces.DagOrchestrator
}

// analysisName 返回本次生效的分析名称。
func (p preparedAnalysis) analysisName() string { return strings.TrimSpace(p.name) }

// prepare 校验入参并加载分析 / 调度器，返回本次保存需要的全部上下文。
//
// 名称覆盖值只放进 preparedAnalysis.name，不修改 analysis，便于调用方对比改动前后。
func (m *analysisManager) prepare(ctx context.Context, in analysisUpdateRequest, toolName string) (preparedAnalysis, error) {
	if in.projectID <= 0 {
		return preparedAnalysis{}, fmt.Errorf("%s: project_id is required", toolName)
	}
	if in.analysisID <= 0 {
		return preparedAnalysis{}, fmt.Errorf("%s: analysis_id is required", toolName)
	}
	if in.analysisName != nil && strings.TrimSpace(*in.analysisName) == "" {
		return preparedAnalysis{}, fmt.Errorf("%s: analysis_name must not be empty", toolName)
	}
	if m.analysisSvc == nil || m.workflowSvc == nil || m.projectRepo == nil || m.dataSvc == nil || m.schedulers == nil {
		return preparedAnalysis{}, fmt.Errorf("%s: required services are not configured", toolName)
	}

	analysis, err := m.analysisSvc.GetAnalysisByID(ctx, in.analysisID)
	if err != nil || analysis == nil || analysis.ID == 0 {
		return preparedAnalysis{}, fmt.Errorf("%s: analysis %d not found in the active project", toolName, in.analysisID)
	}
	if analysis.ProjectID != in.projectID {
		return preparedAnalysis{}, fmt.Errorf("%s: analysis %d does not belong to the active project %d", toolName, analysis.ID, in.projectID)
	}
	// 运行中的分析不接受修改 / 重复提交：先停止再操作，避免与调度器并发写同一行。
	if status := strings.TrimSpace(analysis.JobStatus); status == types.AnalysisStatusRunning || status == types.AnalysisStatusStopping {
		return preparedAnalysis{}, fmt.Errorf("%s: analysis %d is %s; stop it before updating or running it again", toolName, analysis.ID, status)
	}

	orchestrator := m.schedulers.Resolve(analysis.SchedulerMode)
	if orchestrator == nil {
		return preparedAnalysis{}, fmt.Errorf("%s: unknown scheduler %q on analysis %d", toolName, analysis.SchedulerMode, analysis.ID)
	}

	// 本次生效的名称：给出时覆盖，否则沿用库中值。
	name := analysis.Name
	if in.analysisName != nil {
		name = strings.TrimSpace(*in.analysisName)
	}

	requestParam := in.requestParam
	if requestParam == nil {
		requestParam = DecodeRequestParam(analysis.RequestParam)
	}
	if requestParam == nil {
		requestParam = map[string]any{}
	}

	cacheType := analysis.CacheType
	if cacheType < types.CacheTypeRerunAll || cacheType > types.CacheTypeReuseWhenScriptAndParamsUnchanged {
		cacheType = types.CacheTypeRerunAll
	}
	if in.cacheType != nil {
		if *in.cacheType < types.CacheTypeRerunAll || *in.cacheType > types.CacheTypeReuseWhenScriptAndParamsUnchanged {
			return preparedAnalysis{}, fmt.Errorf("%s: cache_type must be between %d and %d", toolName, types.CacheTypeRerunAll, types.CacheTypeReuseWhenScriptAndParamsUnchanged)
		}
		cacheType = *in.cacheType
	}

	return preparedAnalysis{
		analysis:     analysis,
		name:         name,
		requestParam: requestParam,
		cacheType:    cacheType,
		orchestrator: orchestrator,
	}, nil
}

// save 按 UI 侧同一路径保存分析：解析参数 → （按调度器需要）编译并落库图 → 写 params.json。
func (m *analysisManager) save(
	ctx context.Context,
	prepared preparedAnalysis,
	toolName string,
) (*types.AnalysisWorkflow, map[string]any, map[string]any, error) {
	analysis := prepared.analysis
	parseResult, dagDefinition, err := m.buildParseResult(ctx, analysis.WorkflowID, prepared.name, prepared.requestParam)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", toolName, err)
	}

	project, err := m.projectRepo.GetProjectByID(ctx, analysis.ProjectID)
	if err != nil || project == nil || project.ID == 0 {
		return nil, nil, nil, fmt.Errorf("%s: failed to load project %d", toolName, analysis.ProjectID)
	}

	input := &types.AnalysisControllerSaveInput{
		Project:             project,
		RequestParam:        prepared.requestParam,
		ParseAnalysisResult: parseResult,
		AnalysisID:          analysis.ID,
		WorkflowID:          analysis.WorkflowID,
		Name:                prepared.name,
		CacheType:           prepared.cacheType,
		// 保留原调度器归属：更新参数不应把分析重新分配给别的调度器。
		SchedulerMode: prepared.orchestrator.Name(),
	}

	// 静态图调度器需要把编译结果随保存落库；运行时物化的调度器忽略该字段。
	if prepared.orchestrator.PersistsGraphOnSave() {
		compileParams := make(map[string]any, len(prepared.requestParam)+1)
		for k, v := range prepared.requestParam {
			compileParams[k] = v
		}
		if name := strings.TrimSpace(prepared.name); name != "" {
			compileParams["analysis_name"] = name
		}
		dagRuntime, compileErr := compiler.BuildRuntimeTasks(analysis.ID, parseResult, compileParams, dagDefinition)
		if compileErr != nil {
			return nil, nil, nil, fmt.Errorf("%s: failed to compile runtime dag: %w", toolName, compileErr)
		}
		input.DagRuntime = dagRuntime
	}

	saved, err := m.analysisSvc.SaveAnalysisController(ctx, input)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: failed to save analysis: %w", toolName, err)
	}
	if saved == nil {
		return nil, nil, nil, fmt.Errorf("%s: analysis %d was not saved", toolName, analysis.ID)
	}
	return saved, parseResult, dagDefinition, nil
}

// buildParseResult 按工作流表单把 request_param 解析成 parse_analysis_result。
func (m *analysisManager) buildParseResult(ctx context.Context, workflowID int64, analysisName string, requestParam map[string]any) (map[string]any, map[string]any, error) {
	formJSON, err := m.workflowSvc.GetFormJSONByWorkflowID(ctx, workflowID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load workflow %d form: %w", workflowID, err)
	}
	parseResult, err := analysisform.BuildParseAnalysisResult(ctx, m.dataSvc, requestParam, formJSON, analysisName)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse request_param: %w", err)
	}
	dagDefinition, err := m.workflowSvc.GetWorkflowVisByWorkflowID(ctx, workflowID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load workflow %d dag_definition: %w", workflowID, err)
	}
	return parseResult, dagDefinition, nil
}

// brief 构造分析运行的只读摘要（含工作流名称与节点状态分布）。
func (m *analysisManager) brief(ctx context.Context, analysis *types.AnalysisWorkflow, orchestrator interfaces.DagOrchestrator) runtimecontext.AnalysisBrief {
	brief := runtimecontext.AnalysisBrief{
		AnalysisID:    analysis.ID,
		AnalysisKey:   analysis.AnalysisID,
		AnalysisName:  analysis.Name,
		ProjectID:     analysis.ProjectID,
		WorkflowID:    analysis.WorkflowID,
		JobStatus:     analysis.JobStatus,
		SchedulerMode: orchestrator.Name(),
		CacheType:     analysis.CacheType,
		WorkspaceDir:  analysis.Dir(),
		ParamsPath:    analysis.ParamsFile(),
		RequestParam:  DecodeRequestParam(analysis.RequestParam),
	}
	if analysis.WorkflowID > 0 {
		if workflow, err := m.workflowSvc.GetWorkflowByID(ctx, analysis.WorkflowID); err == nil && workflow != nil {
			brief.WorkflowName = workflow.Name
		}
	}
	if nodes, err := m.analysisSvc.ListAnalysisNodesByAnalysisID(ctx, analysis.ID); err == nil {
		counts := make(map[string]int, 8)
		for _, node := range nodes {
			if node == nil {
				continue
			}
			status := strings.TrimSpace(node.Status.String())
			if status == "" {
				status = "unknown"
			}
			counts[status]++
		}
		brief.NodeCount = len(nodes)
		if len(counts) > 0 {
			brief.NodeStatusCounts = counts
		}
	}
	return brief
}
