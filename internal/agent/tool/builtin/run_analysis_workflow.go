package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// RunAnalysisWorkflowToolName 是「提交分析运行（工作流运行）」工具名。
const RunAnalysisWorkflowToolName = "run_analysis_workflow"

// RunAnalysisWorkflowInput 是 run_analysis_workflow 工具的入参。
//
// 本工具不接受 request_param：本次运行始终使用分析记录上已保存的参数；
// 要改参数请先用 create_analysis_workflow（创建时带参）或 update_analysis_workflow。
// CacheType 缺省时沿用分析记录上已保存的缓存策略。
type RunAnalysisWorkflowInput struct {
	AnalysisID     string `json:"analysis_id"`
	CacheType      *int   `json:"cache_type"`
	TimeoutSeconds int    `json:"timeout_seconds"` // 等待完成的超时（秒），可选，默认 3600
	// Async 为 true 时只提交异步运行并立即返回（status=提交后的 job_status），不等待终态；
	// 之后用 wait_task / get_task（task_type=analysis_workflow）查询或等待。
	Async bool `json:"async,omitempty"`
}

// RunAnalysisWorkflowOutput 是 run_analysis_workflow 工具返回给模型的结果。
type RunAnalysisWorkflowOutput struct {
	runtimecontext.AnalysisRunResult
	// TaskType 是统一任务类型（get_task / wait_task 的 task_type），恒为 analysis_workflow。
	TaskType string `json:"task_type,omitempty"`
	Error    string `json:"error,omitempty"`
}

// runAnalysisWorkflowDescription 返回 run_analysis_workflow 的工具描述（Markdown 格式）。
func runAnalysisWorkflowDescription() string {
	return `## 用途

按 analysis_id 提交一次「分析运行」（整个工作流）并**阻塞等待运行结束**。与 run_analysis_node 不同：那个只跑单个节点，本工具跑整条 DAG。

## 行为

- 使用分析记录上已保存的 request_param 重新解析参数并重写 params.json（本工具不接受 request_param；要改参数请先用 update_analysis_workflow，或在 create_analysis_workflow 创建时传入）；
- 静态图调度器会按 cache_type 重新编译节点 / 连线（决定哪些节点复用），然后提交所属调度器推进；
- 提交后**阻塞等待 job_status 进入终态**（finished / failed / stopped 或超时 / 取消），返回状态、日志与节点状态分布；
- 传 **async=true** 时只提交给调度器并立即返回（submitted=true，status 为提交后的当前 job_status），不等待终态；随后用 **wait_task**（或 get_task）配合 task_type=analysis_workflow、task_id=<analysis_id> 查询或等待，不要用 sleep 轮询；
- job_status=running / stopping 时拒绝重复提交，需要先停止。

## 入参

- **analysis_id**（必填）：分析运行主键。
- **cache_type**（可选）：1 全量重跑；2 复用已有节点；3 脚本未变则复用；4 脚本与参数都未变才复用。缺省沿用分析记录上的值。
- **timeout_seconds**（可选）：等待完成的超时（秒），默认 3600；async=true 时忽略。
- **async**（可选，默认 false）：为 true 时只提交异步运行，立即返回。

## 返回

- **task_type / submitted**：统一任务类型（analysis_workflow）与是否为异步提交。
- **started / scheduler**：是否已成功提交与所属调度器（dag / dynamic / dataflow）。
- **status / success**：本次运行结束后的 job_status（finished / failed / stopped / timeout / canceled）及是否成功。
- **log / log_path**：运行日志内容；被截断时用 log_path 读取全文。
- **analysis_id / analysis_key / workspace_dir / params_path / request_param**：分析标识、工作目录、本次实际使用的 params.json 与请求参数。
- **node_count / node_status_counts**：节点总数与各状态分布。

## 后续工具

- 还没有分析运行记录时，先用 create_analysis_workflow 按 workflow_id 新建一次运行；
- 改名称 / 参数 / 缓存策略用 update_analysis_workflow（只更新，不运行；改完后再用 run_analysis_workflow 运行）；
- 查看单个节点详情与系统登记的产物文件（output_files）用 get_analysis_node。`
}

// RunAnalysisWorkflow 返回一个「提交分析运行并等待完成」工具。
//
// 该工具会触发整条工作流运行并阻塞等待终态，因此声明 analysis 授权（与
// run_analysis_node 同类，都映射到「分析运行」操作类型），上层在执行前会先走权限门禁。
func RunAnalysisWorkflow(runner runtimecontext.AnalysisRunner) tool.Tool {
	return tool.NewFunc(
		RunAnalysisWorkflowToolName,
		runAnalysisWorkflowDescription(),
		tool.Schema("提交分析运行的入参", map[string]any{
			"analysis_id":     tool.StringProperty("要提交的分析运行主键 ID（必填，整数，字符串以保精度）。"),
			"cache_type":      tool.IntegerProperty("缓存策略：1 全量重跑；2 复用已有节点；3 脚本未变则复用；4 脚本与参数都未变才复用。不修改时留空。"),
			"timeout_seconds": tool.IntegerProperty("等待分析进入终态的超时（秒），可选，默认 3600；async=true 时忽略。"),
			"async":           tool.BooleanProperty("是否异步提交，可选，默认 false。true 时立即返回（submitted=true），之后用 wait_task / get_task（task_type=analysis_workflow，task_id=analysis_id）等待或查询。"),
		}, "analysis_id"),
		func(ctx context.Context, in RunAnalysisWorkflowInput) (RunAnalysisWorkflowOutput, error) {
			projectID, err := requireProjectID(ctx, RunAnalysisWorkflowToolName)
			if err != nil {
				return RunAnalysisWorkflowOutput{}, err
			}
			analysisID, err := parseAnalysisID(in.AnalysisID)
			if err != nil {
				return RunAnalysisWorkflowOutput{}, wrapToolNameError(RunAnalysisWorkflowToolName, err)
			}
			if runner == nil {
				return RunAnalysisWorkflowOutput{}, fmt.Errorf("%s: analysis runner is not available in this runtime", RunAnalysisWorkflowToolName)
			}

			input := runtimecontext.AnalysisRunInput{
				ProjectID:      projectID,
				AnalysisID:     analysisID,
				CacheType:      in.CacheType,
				TimeoutSeconds: in.TimeoutSeconds,
			}
			var result runtimecontext.AnalysisRunResult
			var runErr error
			if in.Async {
				result, runErr = runner.SubmitAnalysisRun(ctx, input)
			} else {
				result, runErr = runner.RunAnalysis(ctx, input)
			}
			out := RunAnalysisWorkflowOutput{
				AnalysisRunResult: result,
				TaskType:          runtimecontext.TaskTypeAnalysisWorkflow,
			}
			if runErr != nil {
				out.Error = runErr.Error()
			}
			return out, nil
		},
	).WithPermission("analysis", "", "运行分析（提交工作流并等待完成）")
}
