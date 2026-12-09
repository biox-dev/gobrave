package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// UpdateAnalysisWorkflowToolName 是「更新分析运行（工作流运行）」工具名。
const UpdateAnalysisWorkflowToolName = "update_analysis_workflow"

// UpdateAnalysisWorkflowInput 是 update_analysis_workflow 工具的入参。
//
// 所有可选字段用指针 / nil map 表示：nil 表示不修改，非 nil 时按值覆盖。
// RequestParam 显式传空对象（{}）表示清空参数。
type UpdateAnalysisWorkflowInput struct {
	AnalysisID   string         `json:"analysis_id"`
	AnalysisName *string        `json:"analysis_name"`
	RequestParam map[string]any `json:"request_param"`
	CacheType    *int           `json:"cache_type"`
	// File 固定为 params（params.json 文件编辑），配合 content 或 old_string → new_string。
	File      string  `json:"file"`
	Content   *string `json:"content"`
	OldString string  `json:"old_string"`
	NewString string  `json:"new_string"`
	// Run 可选：更新后是否立即运行该分析。nil / true 表示运行（默认），false 表示只更新不运行。
	Run *bool `json:"run"`
	// TimeoutSeconds 是等待分析完成的超时（秒），可选；run=false 时忽略。
	TimeoutSeconds int `json:"timeout_seconds"`
}

// UpdateAnalysisWorkflowOutput 是 update_analysis_workflow 工具返回给模型的结果。
type UpdateAnalysisWorkflowOutput struct {
	runtimecontext.AnalysisUpdateResult
	// Ran 表示本次是否提交了运行（run=false 时为 false，Status/Log 等运行期字段为空）。
	Ran bool `json:"ran"`
	// Status / Success 是本次运行结束后的终态与是否成功（成功终态为 finished）。
	Status  string `json:"status,omitempty"`
	Success bool   `json:"success"`
	// Log 是运行日志（超出上限时截断保留末尾，可用 LogPath 读取完整内容）。
	Log     string `json:"log,omitempty"`
	LogPath string `json:"log_path,omitempty"`
	Error   string `json:"error,omitempty"`
}

// UpdateAnalysisWorkflow 返回一个「更新分析运行（默认更新后阻塞运行）」工具。
//
// 行为：
//   - analysis_id 必填，且分析必须属于当前激活项目；
//   - 只覆盖本次给出的字段；未给出的保持原值；
//   - request_param 非 nil 时按工作流表单重新解析并重写 params.json，节点状态按
//     cache_type 重置；
//   - run 可选且默认为 true：更新成功后立即提交运行并阻塞等待分析进入终态，返回状态与
//     执行日志；run=false 时只更新分析，不提交运行（之后可用 run_analysis_workflow）；
//   - 运行中的分析（running / stopping）拒绝修改。
//
// 该工具会写库并重写 params.json，默认还会触发一次分析运行，因此声明 write 授权。
func UpdateAnalysisWorkflow(updater runtimecontext.AnalysisUpdater, runner runtimecontext.AnalysisRunner, browser runtimecontext.AnalysisBrowser) tool.Tool {
	return tool.NewFunc(
		UpdateAnalysisWorkflowToolName,
		`更新一次分析运行（nextflow 行）的分析名称 / 请求参数 / 缓存策略，默认更新后阻塞运行。

analysis_id 必填；analysis_name / request_param / cache_type / file 编辑至少给出一个，未给出的字段保持原值。

字段语义：
- analysis_name：分析名称。
- request_param：请求参数对象，键为工作流 io_schema.inputs 中各条目的 name。给出时会按工作流表单重新解析并重写分析目录下的 params.json，同时按 cache_type 重置节点状态；显式传空对象（{}）表示清空参数。
- cache_type：缓存策略。1=全量重跑；2=复用已有节点；3=脚本未变则复用；4=脚本与参数都未变才复用。
- file / content / old_string / new_string：直接编辑 params.json（必须是合法 JSON 对象），编辑结果等同于 request_param，不能与 request_param 同时使用。
- run：可选，默认 true。为 true 时更新成功后立即提交运行并阻塞等待分析进入终态，返回状态、执行日志与日志路径；为 false 时只更新不运行。
- timeout_seconds：等待分析进入终态的超时（秒），可选，默认 3600；run=false 时忽略。

运行中的分析（job_status=running / stopping）不允许修改，需要先停止。只跑不修改用 run_analysis_workflow。

返回：更新后的分析摘要（含 job_status / scheduler_mode / params_path / request_param / 节点状态分布）、changed，以及 ran / status / success / log / log_path。`,
		tool.Schema("更新分析运行的入参", map[string]any{
			"analysis_id":   tool.StringProperty("要更新的分析运行主键 ID（必填，整数，字符串以保精度）。"),
			"analysis_name": tool.StringProperty("新的分析名称；不修改时留空。"),
			"request_param": map[string]any{
				"type":        "object",
				"description": "新的请求参数对象，键为工作流 io_schema.inputs 中各条目的 name。缺省表示不修改；显式传空对象（{}）表示清空参数。",
			},
			"cache_type":      tool.IntegerProperty("缓存策略：1 全量重跑；2 复用已有节点；3 脚本未变则复用；4 脚本与参数都未变才复用。不修改时留空。"),
			"file":            tool.StringProperty("要直接编辑的文件：params（params.json）。留空表示不改文件。"),
			"content":         tool.StringProperty("整体覆盖 params.json 正文（必须是合法 JSON 对象）；与 old_string/new_string 二选一。"),
			"old_string":      tool.StringProperty("文本替换模式：要替换的原文，必须在 params.json 中唯一出现。"),
			"new_string":      tool.StringProperty("文本替换模式：替换后的文本。"),
			"run":             tool.BooleanProperty("是否在更新后立即运行，可选，默认 true。传 false 时只更新分析，不提交运行。"),
			"timeout_seconds": tool.IntegerProperty("等待分析进入终态的超时（秒），可选，默认 3600；run=false 时忽略。"),
		}, "analysis_id"),
		func(ctx context.Context, in UpdateAnalysisWorkflowInput) (UpdateAnalysisWorkflowOutput, error) {
			projectID, err := requireProjectID(ctx, UpdateAnalysisWorkflowToolName)
			if err != nil {
				return UpdateAnalysisWorkflowOutput{}, err
			}
			analysisID, err := parseAnalysisID(in.AnalysisID)
			if err != nil {
				return UpdateAnalysisWorkflowOutput{}, wrapToolNameError(UpdateAnalysisWorkflowToolName, err)
			}
			file, err := parseResourceFile(in.File, UpdateAnalysisWorkflowToolName, runtimecontext.ResourceFileParams)
			if err != nil {
				return UpdateAnalysisWorkflowOutput{}, err
			}
			edit, err := resourceEditFrom(UpdateAnalysisWorkflowToolName, file, in.Content, in.OldString, in.NewString)
			if err != nil {
				return UpdateAnalysisWorkflowOutput{}, err
			}
			if !edit.IsZero() && in.RequestParam != nil {
				return UpdateAnalysisWorkflowOutput{}, fmt.Errorf("%s: file edit cannot be combined with request_param; choose one style", UpdateAnalysisWorkflowToolName)
			}
			if in.AnalysisName == nil && in.RequestParam == nil && in.CacheType == nil && edit.IsZero() {
				return UpdateAnalysisWorkflowOutput{}, fmt.Errorf("%s: at least one of analysis_name / request_param / cache_type / file edit must be provided", UpdateAnalysisWorkflowToolName)
			}
			if updater == nil {
				return UpdateAnalysisWorkflowOutput{}, fmt.Errorf("%s: analysis updater is not available in this runtime", UpdateAnalysisWorkflowToolName)
			}

			preview, err := previewAnalysisParams(ctx, browser, projectID, analysisID, in.RequestParam, edit)
			if err != nil {
				return UpdateAnalysisWorkflowOutput{Error: err.Error()}, nil
			}
			if err := authorizeResourceWrite(ctx, UpdateAnalysisWorkflowToolName, fmt.Sprintf("Update analysis run %d", analysisID), preview); err != nil {
				return UpdateAnalysisWorkflowOutput{}, err
			}

			result, updateErr := updater.UpdateAnalysis(ctx, runtimecontext.AnalysisUpdateInput{
				ProjectID:    projectID,
				AnalysisID:   analysisID,
				AnalysisName: in.AnalysisName,
				RequestParam: in.RequestParam,
				CacheType:    in.CacheType,
				File:         edit.File,
				Content:      edit.Content,
				OldString:    edit.OldString,
				NewString:    edit.NewString,
			})
			out := UpdateAnalysisWorkflowOutput{AnalysisUpdateResult: result}
			if updateErr != nil {
				out.Error = updateErr.Error()
				return out, nil
			}

			// run 可选且默认为 true：nil 视为未传，按默认运行处理。
			run := true
			if in.Run != nil {
				run = *in.Run
			}
			out.Ran = run
			if !run {
				return out, nil
			}

			if runner == nil {
				out.Ran = false
				out.Error = "update_analysis_workflow: analysis runner is not available in this runtime; the analysis was updated but not run"
				return out, nil
			}

			// 更新后的参数已写入分析记录，传 nil 让 runner 使用记录上的 request_param。
			runResult, runErr := runner.RunAnalysis(ctx, runtimecontext.AnalysisRunInput{
				ProjectID:      projectID,
				AnalysisID:     result.AnalysisID,
				TimeoutSeconds: in.TimeoutSeconds,
			})
			out.Status = runResult.Status
			out.Success = runResult.Success
			out.Log = runResult.Log
			out.LogPath = runResult.LogPath
			if runResult.Status != "" {
				out.JobStatus = runResult.Status
			}
			if runResult.NodeCount > 0 || len(runResult.NodeStatusCounts) > 0 {
				out.NodeCount = runResult.NodeCount
				out.NodeStatusCounts = runResult.NodeStatusCounts
			}
			if runErr != nil {
				out.Error = runErr.Error()
			}
			return out, nil
		},
	)
}

// previewAnalysisParams 生成批准前预览：params.json 旧内容 → 新内容 diff。
//
// 与 update_analysis_node_script 一样，request_param 是数据库字段
// （Analysis.RequestParam），它的 before 必须取分析记录上的值，而不是 params.json
// 文件内容（文件由保存流程重新生成，格式 / 内容可能与库中不一致）；只有
// file=params 才以磁盘正文为基准。
func previewAnalysisParams(ctx context.Context, browser runtimecontext.AnalysisBrowser, projectID, analysisID int64, requestParam map[string]any, edit runtimecontext.ResourceFileEdit) (tool.PermissionPreview, error) {
	if requestParam == nil && edit.IsZero() {
		return tool.PermissionPreview{}, nil
	}

	// 1) request_param（数据库字段）路径：before 取分析记录上的 RequestParam。
	if requestParam != nil {
		path := "params.json"
		before := ""
		if browser != nil {
			current, err := browser.GetAnalysisByID(ctx, projectID, analysisID)
			if err != nil {
				return tool.PermissionPreview{}, err
			}
			if current.ParamsPath != "" {
				path = current.ParamsPath
			}
			before = paramsJSONContent(current.RequestParam)
		}
		after := paramsJSONContent(requestParam)
		if after == "" {
			return tool.PermissionPreview{}, nil
		}
		return textDiffPreview(path, before, after), nil
	}

	// 2) file=params 路径：before 取 params.json 磁盘正文。
	if browser == nil {
		if edit.Content != nil {
			return textDiffPreview("params.json", "", *edit.Content), nil
		}
		return tool.PermissionPreview{}, nil
	}
	current, err := browser.ReadAnalysisFile(ctx, projectID, analysisID, runtimecontext.ResourceFileParams)
	if err != nil {
		return tool.PermissionPreview{}, err
	}
	after, err := edit.Apply(current.Content)
	if err != nil {
		return tool.PermissionPreview{}, err
	}
	if after == "" {
		return tool.PermissionPreview{}, nil
	}
	path := current.Path
	if path == "" {
		path = "params.json"
	}
	return textDiffPreview(path, current.Content, after), nil
}
