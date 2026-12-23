package builtin

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// RunAnalysisNodeToolName 是「运行分析节点」工具名。
const RunAnalysisNodeToolName = "run_analysis_node"

// RunAnalysisNodeInput 是 run_analysis_node 工具的入参。
//
// AnalysisNodeID 为必填：模型必须显式给出要运行的分析节点 ID，不再从运行时上下文回退。
// 工具不接受 request_param：脚本型节点使用节点上已保存的 request_param（由
// build_analysis_node_params / create_analysis_node_script 写入），命令型节点直接运行
// 节点自身的 run.sh。
type RunAnalysisNodeInput struct {
	AnalysisNodeID string `json:"analysis_node_id"` // 分析节点 ID（必填，字符串以保精度）
	TimeoutSeconds int    `json:"timeout_seconds"`  // 等待完成的超时（秒），可选，默认 600
	// Async 为 true 时只提交异步运行并立即返回（status=submitted），不等待终态；
	// 之后用 wait_task / get_task（task_type=analysis_node）查询或等待。
	Async bool `json:"async,omitempty"`
}

// RunAnalysisNodeOutput 是 run_analysis_node 工具返回给模型的结果。
//
// 除状态与日志外，还回传节点在磁盘上的关键路径与本次实际生效的参数：
//   - WorkspaceDir：节点根目录（output / params.json / run.sh / command.log 均在其下）；
//   - CommandPath：本次实际执行的 run.sh；
//   - ParamsPath：本次运行读取的 params.json；
//   - LogPath：本次执行的 command.log（Log 字段被截断时可据此读取完整日志）；
//   - RequestParam / ParamsJSON：本次实际生效的请求参数与 params.json 正文。
type RunAnalysisNodeOutput struct {
	AnalysisNodeID int64 `json:"analysis_node_id,string"`
	// TaskType 是统一任务类型（get_task / wait_task 的 task_type），节点任务恒为 analysis_node。
	TaskType string `json:"task_type,omitempty"`
	// Submitted 为 true 表示本次只做了异步提交（async=true），尚未等待终态。
	Submitted bool `json:"submitted,omitempty"`
	// ScriptID 是该节点绑定的脚本 ID，便于模型接着用 get_script 查看脚本或定位脚本文件。
	ScriptID int64 `json:"script_id,string"`

	Status       string `json:"status"`                  // 节点终态（success / failed / timeout ...）
	Success      bool   `json:"success"`                 // 是否为成功终态
	Log          string `json:"log,omitempty"`           // 节点执行日志（command.log 内容）
	LogPath      string `json:"log_path,omitempty"`      // 节点 command.log 绝对路径（Log 截断时可读全文）
	WorkspaceDir string `json:"workspace_dir,omitempty"` // 节点根目录
	CommandPath  string `json:"command_path,omitempty"`  // 本次执行的 run.sh 路径
	ParamsPath   string `json:"params_path,omitempty"`   // 本次运行的 params.json 路径
	// RequestParam 是本次运行实际生效的请求参数（键为 io_schema inputs 的 name），
	// 取自节点记录并在运行前按 io_schema 解析校验；命令型节点无参数（为空）。
	RequestParam map[string]any `json:"request_param,omitempty"`
	// ResolvedInputs 是按脚本 io_schema 解析后的结构化输入（已写入节点）。
	ResolvedInputs map[string]any `json:"resolved_inputs,omitempty"`
	// ParamsJSON 是本次运行实际使用的 params.json 正文，便于确认脚本拿到的参数。
	ParamsJSON string `json:"params_json,omitempty"`
	// ParamsUpdated 表示本次运行前是否按 io_schema 解析并更新了节点参数（命令型节点为 false）。
	ParamsUpdated bool `json:"params_updated,omitempty"`
	// InputValidationErrors / OutputValidationErrors 是本次运行结束后的校验错误快照：
	// 运行前会被清空，编排器只在本次运行失败时重新填充，因此成功终态一定为空
	// （不会携带上一轮运行遗留的缺失产物）。仅在节点进入终态时回传；超时 / 取消
	// 不带这两个字段（避免把历史快照当成结论）。
	InputValidationErrors  []any `json:"input_validation_errors,omitempty"`
	OutputValidationErrors []any `json:"output_validation_errors,omitempty"`
	// ParamsWarnings 是参数解析阶段的非致命提示（如缺少必填输入、存在 io_schema 未声明的键）。
	ParamsWarnings []string `json:"params_warnings,omitempty"`
	Error          string   `json:"error,omitempty"` // 失败原因（如有）
}

// runAnalysisNodeDescription 返回 run_analysis_node 的工具描述（Markdown 格式）。
//
// 与 getAnalysisNodeDescription 同风格：把适用节点类型、运行前行为（参数解析 / 清空 output）、
// 回传字段口径，以及后续该用哪个工具改参数 / 查看结果直接写进描述，
// 模型只看工具描述就能正确调用并基于真实产物作答。
func runAnalysisNodeDescription() string {
	return `## 用途

按 analysis_node_id 运行分析节点。三种节点类型（node_type / creation_source = agent / script / scheduler，即 get_analysis_node 返回的 node_type 均可）全部支持。

## 运行前行为

- **agent 命令节点**（无脚本）：直接运行节点自身的 run.sh。
- **script / scheduler 脚本节点**：使用节点上已保存的 request_param（本工具不接受 request_param；要改参数请先用 build_analysis_node_params，或直接用 update_analysis_node_script 改参数并立即运行）。运行前按脚本最新 io_schema.json 解析参数并重新生成 params.json，同时刷新节点的 inputs_patterns / output_patterns / resolved_inputs / request_param，并清空上一轮 input_validation_errors / output_validation_errors。
- 运行前会清空节点输出目录（output），因此返回结果只包含本次运行的产物。
- 传 **async=true** 时只完成参数解析 / 落盘并提交异步运行，立即返回 status=submitted（不等待终态）；随后用 **wait_task**（或 get_task）配合 task_type=analysis_node、task_id=<analysis_node_id> 查询或等待，不要用 sleep 轮询。

## 返回字段

- **status / success**：节点终态（如 success / failed / timeout）及是否成功；async=true 时为 submitted。
- **task_type / submitted**：统一任务类型（analysis_node）与是否为异步提交。
- **script_id**：节点绑定的脚本 ID（便于接着用 get_script 查看脚本）。
- **log / log_path**：command.log 内容；日志被截断时用 log_path 读取完整日志。
- **workspace_dir / command_path / params_path**：节点根目录、本次实际执行的 run.sh、本次运行的 params.json。
- **request_param / resolved_inputs / params_json**：本次实际生效的请求参数、按 io_schema 解析后的结构化输入，以及 params.json 正文。
- **params_updated**：本次运行前是否按 io_schema 解析并更新了节点参数（命令型节点为 false）。
- **input_validation_errors / output_validation_errors / params_warnings**：本次运行结束后的输入 / 输出校验错误快照（仅在节点进入终态时回传；成功终态为空，不会携带上一轮运行遗留的缺失产物；超时 / 取消不带这两个字段）与参数解析阶段的非致命提示。
- **error**：失败原因（如有）。

## 后续工具

- 查看节点名称、工作目录与已保存参数用 get_analysis_node。
- 运行成功后，系统会把节点产物自动登记到文件表（agent 命令节点来自 output/outputs.json，script / scheduler 节点来自 output_patterns 中 type=file 的条目），用 get_analysis_node 的 **output_files** 查看；未登记的文件需按对应节点的规则补齐后再重跑。`
}

// RunAnalysisNode 返回一个「运行分析节点」工具。
//
// 适用节点类型：全部三种（creation_source = agent / script / scheduler），
// 即 get_analysis_node 返回的 node_type 为 agent / script / scheduler 均可运行。
//
// 行为：
//   - 解析必填入参 analysis_node_id；
//   - agent 命令节点（create_analysis_node_agent 创建、无脚本）：按节点自身的 run.sh 运行；
//   - script / scheduler 脚本节点（create_analysis_node_script / 前端独立节点 / DAG 调度器）：
//     使用节点上已保存的 request_param，按脚本最新 io_schema.json 解析并回写节点，
//     然后重新生成 params.json 再提交运行；
//   - 等待节点进入终态，返回执行日志、params_path、params.json 正文与本次生效的
//     request_param。
//
// 运行前会清空节点输出目录（output），因此返回结果只包含本次运行的产物。
//
// 本工具不接受 request_param：脚本型节点需要改参数时，先调用 build_analysis_node_params；
// 想直接运行节点上已保存的参数，直接调用本工具即可。
//
// 该工具会改变计算状态（触发一次节点运行），因此声明 analysis_node 授权：与直接执行
// shell / 脚本（execute）区分开，便于按动作粒度配置许可策略（如允许 execute 但限制
// analysis_node，或反之）。上层在执行前会先走权限门禁。
func RunAnalysisNode(runner runtimecontext.AnalysisNodeRunner) tool.Tool {
	return tool.NewFunc(
		RunAnalysisNodeToolName,
		runAnalysisNodeDescription(),
		tool.Schema("运行分析节点的入参", map[string]any{
			"analysis_node_id": tool.StringProperty("要运行的分析节点 ID（必填，字符串以保精度）。"),
			"timeout_seconds":  tool.IntegerProperty("等待节点完成的超时（秒），可选，默认 600。"),
			"async":            tool.BooleanProperty("是否异步提交，可选，默认 false。true 时立即返回 status=submitted，之后用 wait_task / get_task（task_type=analysis_node，task_id=analysis_node_id）等待或查询。"),
		}, "analysis_node_id"),
		func(ctx context.Context, in RunAnalysisNodeInput) (RunAnalysisNodeOutput, error) {
			nodeID, err := parseAnalysisNodeID(in.AnalysisNodeID)
			if err != nil {
				return RunAnalysisNodeOutput{}, err
			}

			if runner == nil {
				return RunAnalysisNodeOutput{}, fmt.Errorf("%s: analysis node runner is not available in this runtime", RunAnalysisNodeToolName)
			}

			// 参数解析 / 落库 / 写出 params.json 全部由 runner 完成；
			// 传 nil 表示使用节点上已保存的 request_param（命令型节点直接运行自身 run.sh）。
			var result runtimecontext.AnalysisNodeRunResult
			var runErr error
			if in.Async {
				result, runErr = runner.SubmitAnalysisNode(ctx, nodeID, nil)
			} else {
				result, runErr = runner.RunAnalysisNode(ctx, nodeID, nil, in.TimeoutSeconds)
			}

			out := RunAnalysisNodeOutput{
				AnalysisNodeID:         nodeID,
				TaskType:               runtimecontext.TaskTypeAnalysisNode,
				Submitted:              result.Submitted,
				ScriptID:               result.ScriptID,
				Status:                 result.Status,
				Success:                result.Success,
				Log:                    result.Log,
				LogPath:                result.LogPath,
				WorkspaceDir:           result.WorkspaceDir,
				CommandPath:            result.CommandPath,
				ParamsPath:             result.ParamsPath,
				RequestParam:           result.RequestParam,
				ResolvedInputs:         result.ResolvedInputs,
				ParamsJSON:             result.ParamsJSON,
				ParamsUpdated:          len(result.RequestParam) > 0 && !strings.EqualFold(result.Status, "params_failed"),
				InputValidationErrors:  result.InputValidationErrors,
				OutputValidationErrors: result.OutputValidationErrors,
				ParamsWarnings:         result.ParamsWarnings,
			}
			if runErr != nil {
				out.Error = runErr.Error()
			}
			return out, nil
		},
	).WithPermission("analysis_node", "", "运行分析节点（解析参数、触发计算并读取日志）")
}

// parseAnalysisNodeID 解析必填的分析节点 ID：为空或非法时返回错误。
//
// 容错处理用户 / 模型可能带上的 "@analysis_node:" 引用前缀（如
// "@analysis_node:2109711590457610240"）：该前缀来自界面「Ask Agent」插入的引用 chip，
// 模型在服务端可原样把 chip 文本传进来，这里统一剥离后再解析。
func parseAnalysisNodeID(raw string) (int64, error) {
	idStr := strings.TrimSpace(raw)
	if idx := strings.Index(idStr, "@analysis_node:"); idx >= 0 {
		idStr = strings.TrimSpace(idStr[idx+len("@analysis_node:"):])
	}
	if idStr == "" {
		return 0, fmt.Errorf("analysis_node_id is required")
	}

	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid analysis_node_id %q: %w", idStr, err)
	}
	if id <= 0 {
		return 0, fmt.Errorf("analysis_node_id must be a positive integer")
	}
	return id, nil
}
