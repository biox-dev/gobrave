package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	"github.com/biox-dev/gobrave/internal/types"
)

// CreateAnalysisWorkflowToolName 是「为工作流创建一次分析运行（可选提交）」工具名。
const CreateAnalysisWorkflowToolName = "create_analysis_workflow"

// CreateAnalysisWorkflowInput 是 create_analysis_workflow 工具的入参。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目），
// 避免把运行写到别的项目下。
type CreateAnalysisWorkflowInput struct {
	WorkflowID   string         `json:"workflow_id"`   // 工作流主键 ID（必填，字符串以保精度）
	AnalysisName string         `json:"analysis_name"` // 分析名称，留空时使用工作流名称
	RequestParam map[string]any `json:"request_param"` // 本次运行的请求参数（键为工作流 io_schema inputs 的 name），可留空
	CacheType    *int           `json:"cache_type"`    // 缓存策略，留空时按 4（脚本与参数都未变才复用）
}

// CreateAnalysisWorkflowOutput 是 create_analysis_workflow 工具返回给模型的结果。
//
// 内嵌 AnalysisBrief（analysis_id / job_status / workspace_dir / params_path ...）。
// 创建后的 job_status 为 created；需要运行时用 run_analysis_workflow 提交。
type CreateAnalysisWorkflowOutput struct {
	runtimecontext.AnalysisBrief
	Error string `json:"error,omitempty"`
}

// CreateAnalysisWorkflow 返回一个「为工作流创建一次分析运行」工具。
//
// 行为：
//   - 从 RuntimeContext 取当前项目 ID，workflow_id 必须属于当前激活项目；
//   - 按工作流表单解析 request_param 并落库，生成分析目录与 params.json（job_status=created）；
//   - 只创建分析运行，不提交；需要运行时调用 run_analysis_workflow（支持 async）。
//
// 该工具会创建业务数据（写库 + 写 params.json），不会触发运行。
func CreateAnalysisWorkflow(creator runtimecontext.AnalysisCreator, recorders ...sessionResourceTypeRecorder) tool.Tool {
	recorder := firstRecorder(recorders)
	return tool.NewFunc(
		CreateAnalysisWorkflowToolName,
		`为已有工作流创建一次新的分析运行（analysis = 某个工作流的一次提交，带 job_status）。

两层别混用：工作流定义（create_workflow / update_workflow）只是模板；本工具按其 workflow_id 生成一条分析运行记录，再交给调度器推进。

入参说明：
- workflow_id：工作流主键（必填，整数，字符串以保精度）；用户消息里出现 @workflow:<id> 时直接用冒号后的 ID。不确定时先用 list_project_workflow 列出当前项目工作流。
- analysis_name：分析名称，留空时使用工作流名称。
- request_param：本次运行的请求参数，键为工作流 io_schema.inputs 中各条目的 name；可留空（工作流没有输入参数时）。
- cache_type：缓存策略。4=脚本与参数都未变才复用（默认）；1=全量重跑；2=复用已有节点；3=脚本未变则复用。
本工具只创建分析运行（job_status=created），不提交运行；创建后用 **run_analysis_workflow**（analysis_id 取本工具返回值）运行；需要后台执行时传 async=true，随后用 wait_task / get_task 查询或等待，不要用 sleep 轮询。

返回：analysis_id（后续 get_analysis_workflow / update_analysis_workflow / run_analysis_workflow 都用它）、analysis_key、analysis_name、workflow_id / workflow_name、job_status、scheduler_mode、workspace_dir、params_path、request_param、节点分布。

查看单个节点详情与系统登记的产物文件（output_files）用 get_analysis_node。所属项目取自当前会话上下文，无需传入。`,
		tool.Schema("创建工作流的一次分析运行的入参", map[string]any{
			"workflow_id":   tool.StringProperty("工作流主键 ID（必填，整数，字符串以保精度）；可直接使用 @workflow:<id>（冒号后的 ID）。"),
			"analysis_name": tool.StringProperty("分析名称；留空时使用工作流名称。"),
			"request_param": map[string]any{
				"type":        "object",
				"description": "本次运行的请求参数对象，键为工作流 io_schema.inputs 中各条目的 name。可留空。",
			},
			"cache_type": tool.IntegerProperty("缓存策略：1 全量重跑；2 复用已有节点；3 脚本未变则复用；4 脚本与参数都未变才复用。留空时按 4（脚本与参数都未变才复用）。"),
		}, "workflow_id"),
		func(ctx context.Context, in CreateAnalysisWorkflowInput) (CreateAnalysisWorkflowOutput, error) {
			projectID, err := requireProjectID(ctx, CreateAnalysisWorkflowToolName)
			if err != nil {
				return CreateAnalysisWorkflowOutput{}, err
			}
			workflowID, err := parseWorkflowID(in.WorkflowID)
			if err != nil {
				return CreateAnalysisWorkflowOutput{}, wrapToolNameError(CreateAnalysisWorkflowToolName, err)
			}

			if creator == nil {
				return CreateAnalysisWorkflowOutput{}, fmt.Errorf("%s: analysis creator is not available in this runtime", CreateAnalysisWorkflowToolName)
			}

			// cache_type 可选，默认 4（脚本与参数都未变才复用），避免每次都全量重跑。
			cacheType := in.CacheType
			if cacheType == nil {
				defaultCacheType := types.CacheTypeReuseWhenScriptAndParamsUnchanged
				cacheType = &defaultCacheType
			}

			if err := authorizeResourceWrite(ctx, CreateAnalysisWorkflowToolName, fmt.Sprintf("Create analysis run for workflow %d", workflowID), previewCreateAnalysisWorkflow(ctx, in)); err != nil {
				return CreateAnalysisWorkflowOutput{}, err
			}
			recordSessionResourceType(ctx, recorder, agenttypes.SessionResourceTypeAnalysis)

			result, createErr := creator.CreateAnalysis(ctx, runtimecontext.AnalysisCreateInput{
				ProjectID:    projectID,
				WorkflowID:   workflowID,
				AnalysisName: strings.TrimSpace(in.AnalysisName),
				RequestParam: in.RequestParam,
				CacheType:    cacheType,
			})
			out := CreateAnalysisWorkflowOutput{AnalysisBrief: result.AnalysisBrief}
			if createErr != nil {
				out.Error = createErr.Error()
			}
			return out, nil
		},
	)
}

// previewCreateAnalysisWorkflow 生成批准前预览：新分析运行 params.json 将写入的请求参数
// （新增文件 diff）。未给出 request_param 时没有可预览的内容。
func previewCreateAnalysisWorkflow(_ context.Context, in CreateAnalysisWorkflowInput) tool.PermissionPreview {
	if in.RequestParam == nil {
		return tool.PermissionPreview{}
	}
	content := paramsJSONContent(in.RequestParam)
	if content == "" {
		return tool.PermissionPreview{}
	}
	return textDiffPreview("params.json", "", content)
}
