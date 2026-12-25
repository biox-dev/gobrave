package agentanalysis

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttool "github.com/biox-dev/gobrave/internal/agent/tool"
	gobraveconfig "github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/dag/compiler"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/utils"
)

// CreateAnalysis 实现 runtimecontext.AnalysisCreator：为指定工作流新建一次分析运行。
//
// 与 UI 侧 handler.SaveAnalysisController 同一口径，只是不提交运行：
//  1. 按工作流表单（analysisform.BuildParseAnalysisResult）把 request_param 解析成
//     parse_analysis_result；
//  2. 仅静态图调度器需要在保存时把 DAG 编译成 analysis_nodes / analysis_edges
//     并落库（compiler.BuildRuntimeTasks）；dynamic 等运行时物化的调度器跳过；
//  3. analysisService.SaveAnalysisController 写库并把 params.json 落到分析目录，
//     新建行 job_status=created。
//
// 新建的分析归属统一配置的默认调度器（config.ResolveDefaultSchedulerMode，
// 默认 dynamic2），之后用 run_analysis_workflow 提交运行即可。
func (m *analysisManager) CreateAnalysis(ctx context.Context, in runtimecontext.AnalysisCreateInput) (runtimecontext.AnalysisCreateResult, error) {
	const toolName = "create_analysis_workflow"

	if in.ProjectID <= 0 {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: project_id is required", toolName)
	}
	if in.WorkflowID <= 0 {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: workflow_id is required", toolName)
	}
	if m.analysisSvc == nil || m.workflowSvc == nil || m.projectRepo == nil || m.dataSvc == nil || m.schedulers == nil {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: required services are not configured", toolName)
	}

	workflow, err := m.workflowSvc.GetWorkflowByID(ctx, in.WorkflowID)
	if err != nil {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: failed to load workflow %d: %w", toolName, in.WorkflowID, err)
	}
	if workflow == nil || workflow.ID == 0 {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: workflow %d not found", toolName, in.WorkflowID)
	}
	if workflow.ProjectID != in.ProjectID {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: workflow %d does not belong to the active project %d", toolName, workflow.ID, in.ProjectID)
	}

	// 名称缺省时回退到工作流名称，保证落库的 analysis_name 非空。
	analysisName := strings.TrimSpace(in.AnalysisName)
	if analysisName == "" {
		analysisName = strings.TrimSpace(workflow.Name)
	}
	if analysisName == "" {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: analysis_name is required", toolName)
	}

	cacheType := types.CacheTypeRerunAll
	if in.CacheType != nil {
		if *in.CacheType < types.CacheTypeRerunAll || *in.CacheType > types.CacheTypeReuseWhenScriptAndParamsUnchanged {
			return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: cache_type must be between %d and %d", toolName, types.CacheTypeRerunAll, types.CacheTypeReuseWhenScriptAndParamsUnchanged)
		}
		cacheType = *in.CacheType
	}

	requestParam := in.RequestParam
	if requestParam == nil {
		requestParam = map[string]any{}
	}

	// 新建的分析归属统一配置的默认调度器（scheduler.default，默认 dynamic2），
	// 之后用 run_analysis_workflow 提交运行即可。
	defaultSchedulerMode := gobraveconfig.ResolveDefaultSchedulerMode(m.cfg)
	orchestrator := m.schedulers.Resolve(defaultSchedulerMode)
	if orchestrator == nil {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: scheduler %q is not registered", toolName, defaultSchedulerMode)
	}

	project, err := m.projectRepo.GetProjectByID(ctx, in.ProjectID)
	if err != nil || project == nil || project.ID == 0 {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: failed to load project %d", toolName, in.ProjectID)
	}

	parseResult, dagDefinition, err := m.buildParseResult(ctx, workflow.ID, analysisName, requestParam)
	if err != nil {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: %w", toolName, err)
	}

	// 主键在这里生成：静态图调度器需要在落库前用它编译分析图（与 UI 保存同一口径）。
	analysisID := utils.GenerateID()
	input := &types.AnalysisControllerSaveInput{
		Project:             project,
		RequestParam:        requestParam,
		ParseAnalysisResult: parseResult,
		AnalysisID:          analysisID,
		SessionID:           agenttool.SessionIDFrom(ctx),
		WorkflowID:          workflow.ID,
		Name:                analysisName,
		CacheType:           cacheType,
		SchedulerMode:       orchestrator.Name(),
	}
	if orchestrator.PersistsGraphOnSave() {
		compileParams := make(map[string]any, len(requestParam)+1)
		for k, v := range requestParam {
			compileParams[k] = v
		}
		compileParams["analysis_name"] = analysisName
		dagRuntime, compileErr := compiler.BuildRuntimeTasks(analysisID, parseResult, compileParams, dagDefinition)
		if compileErr != nil {
			return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: failed to compile runtime dag: %w", toolName, compileErr)
		}
		input.DagRuntime = dagRuntime
	}

	saved, err := m.analysisSvc.SaveAnalysisController(ctx, input)
	if err != nil {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: failed to save analysis: %w", toolName, err)
	}
	if saved == nil {
		return runtimecontext.AnalysisCreateResult{}, fmt.Errorf("%s: analysis was not saved", toolName)
	}

	return runtimecontext.AnalysisCreateResult{AnalysisBrief: m.brief(ctx, saved, orchestrator)}, nil
}
