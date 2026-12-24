package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
)

// UpdateAnalysisNodeScriptToolName 是「更新脚本型分析节点」工具名。
const UpdateAnalysisNodeScriptToolName = "update_analysis_node_script"

// UpdateAnalysisNodeScriptInput 是 update_analysis_node_script 工具的入参。
//
// AnalysisNodeID 为必填：模型必须显式给出要更新的脚本节点 ID。
// 其余字段均可选：留空表示不修改对应字段；至少需要给出一个可更新字段。
//
// RequestParam 的键必须与脚本 io_schema.json 中的 name 一一对应。字段缺省时保持原值；
// 显式传入空对象（{}）表示清空节点已保存的参数。
type UpdateAnalysisNodeScriptInput struct {
	AnalysisNodeID string         `json:"analysis_node_id"` // 分析节点 ID（必填，字符串以保精度）
	Name           string         `json:"name"`             // 新节点名称，留空表示不修改
	RequestParam   map[string]any `json:"request_param"`    // 新请求参数，nil 表示不修改
	File           string         `json:"file"`             // 固定为 params（params.json 文件编辑）
	Content        *string        `json:"content"`          // 整体覆盖 params.json 正文
	OldString      string         `json:"old_string"`       // 文本替换原文
	NewString      string         `json:"new_string"`       // 文本替换后的内容
}

// UpdateAnalysisNodeScriptOutput 是 update_analysis_node_script 工具返回给模型的结果。
type UpdateAnalysisNodeScriptOutput struct {
	AnalysisNodeID int64          `json:"analysis_node_id,string"`
	Name           string         `json:"name,omitempty"`
	ScriptID       int64          `json:"script_id,string,omitempty"`
	WorkspaceDir   string         `json:"workspace_dir,omitempty"`
	ParamsPath     string         `json:"params_path,omitempty"`
	CommandPath    string         `json:"command_path,omitempty"`
	RequestParam   map[string]any `json:"request_param,omitempty"`
	Warnings       []string       `json:"warnings,omitempty"`
	Changed        []string       `json:"changed,omitempty"`
	Error          string         `json:"error,omitempty"`
}

// updateAnalysisNodeScriptDescription 返回 update_analysis_node_script 的工具描述（Markdown 格式）。
//
// 描述里写清适用节点类型、可更新字段、「更新后默认运行」，以及 script / scheduler 节点的
// 产物如何按 output_patterns 被系统登记为 get_analysis_node 的 output_files、要新增 /
// 调整登记产物时应先改脚本 io_schema 再重跑（本工具不直接改 output_patterns 内容）。
func updateAnalysisNodeScriptDescription() string {
	return `## 用途

更新脚本节点（creation_source=script 或 scheduler，绑定脚本，参数按脚本 io_schema 解析）。本工具只更新，不运行；需要运行请随后调用 run_analysis_node（支持 async=true）。仅适用于 get_analysis_node 返回 node_type=script / scheduler 的节点；agent 类型（无脚本的命令型任务节点）请改用 update_analysis_node_job。

## 入参

- **analysis_node_id**（必填）：要更新的节点 ID（整数，字符串以保精度）。
- 下列可更新字段至少给出一个，未给出的保持原值：
  - **name**：新的节点名称；
  - **request_param**：新的请求参数，键为脚本 io_schema.json inputs 中各条目的 name。给出时按 io_schema 重新解析、刷新 inputs_patterns / output_patterns，重新生成 params.json 并清空节点输出目录（output）；显式传空对象（{}）表示清空参数；
  - **file / content / old_string / new_string**：直接编辑 params.json（必须是合法 JSON 对象），编辑结果等同于 request_param，不能与 request_param 同时使用。
本工具只更新节点参数 / 名称，不触发运行；更新后调用 **run_analysis_node**（analysis_node_id 为本节点 ID）运行；需要后台执行时传 async=true，随后用 wait_task / get_task 查询或等待。

## 产物登记（output_files）：让文件出现在 get_analysis_node 的结果里

script / scheduler 节点的产物按节点的 output_patterns 登记，而 output_patterns 来自脚本 io_schema.json 的 outputs：节点运行成功、输出校验通过后，系统把 output_patterns 中 type=file 的条目对应的真实产物写入文件表 go_file（file_key 为输出句柄名，role 取条目的 role 字段，缺省 DEFAULT）。get_analysis_node 返回的 output_files 就是这些登记记录。

本工具只更新节点参数 / 名称，不直接修改 output_patterns 的内容本身。要让新增 / 修改后的产物出现在 output_files 中：

1. 先用 update_script 修改脚本 io_schema.json 的 outputs，把产物句柄声明为 {"type": "file"}（需要固定角色时给出 role）；
2. 确保脚本运行结束时把产物写到 output/ 下，并在 output/outputs.json 中按句柄给出真实产物路径；
3. 调用 run_analysis_node 重新运行（如需修改节点参数 / 名称，可先调本工具；请求参数非空时按最新 io_schema 刷新 output_patterns，运行前也会按最新 io_schema 重建）。

运行失败或 outputs.json 缺少句柄时节点判失败且不会登记文件；不要通过重复新建节点来调整产物登记。`
}

// UpdateAnalysisNodeScript 返回一个「更新脚本节点」工具。
//
// 适用节点类型：仅 creation_source=script 或 scheduler（get_analysis_node 返回
// node_type=script / scheduler）的节点，即绑定脚本、参数由脚本 io_schema 解析的节点；
// agent 类型（无脚本的命令型任务节点）请改用 update_analysis_node_job。
//
// 行为：
//   - analysis_node_id 必填；name / request_param 至少给出一个；
//   - 项目归属取自执行事实（tool.ProjectIDFrom），节点必须属于当前激活项目；
//   - 只更新给出的字段，未给出的保持原值；
//   - request_param 非 nil 时按脚本最新 io_schema.json 重新解析并刷新节点参数，
//     重新生成 params.json 并清空节点输出目录（output）；空对象表示清空参数；
//   - 只更新不运行；运行由 run_analysis_node 负责（支持 async）。
//
// 节点的产物由系统在运行成功后按 output_patterns 中 type=file 的条目自动登记到
// go_file（用 get_analysis_node 的 output_files 查看）；本工具不直接改 output_patterns，
// 相关规则写在工具描述里。
//
// 该工具会写库并重写 params.json，不会触发运行，因此声明 write 授权。
func UpdateAnalysisNodeScript(updater runtimecontext.AnalysisNodeUpdater, browser runtimecontext.AnalysisNodeBrowser) tool.Tool {
	return tool.NewFunc(
		UpdateAnalysisNodeScriptToolName,
		updateAnalysisNodeScriptDescription(),
		tool.Schema("更新 script / scheduler 节点的入参", map[string]any{
			"analysis_node_id": tool.StringProperty("要更新的分析节点 ID（必填，整数，字符串以保精度）。"),
			"name":             tool.StringProperty("新的节点名称，留空表示不修改。"),
			"request_param": map[string]any{
				"type":        "object",
				"description": "新的请求参数对象，键为脚本 io_schema.json inputs 中各条目的 name。缺省表示不修改；显式传空对象（{}）表示清空参数。",
			},
			"file":       tool.StringProperty("要直接编辑的文件：params（params.json）。留空表示不改文件。"),
			"content":    tool.StringProperty("整体覆盖 params.json 正文（必须是合法 JSON 对象）；与 old_string/new_string 二选一。"),
			"old_string": tool.StringProperty("文本替换模式：要替换的原文，必须在 params.json 中唯一出现。"),
			"new_string": tool.StringProperty("文本替换模式：替换后的文本。"),
		}, "analysis_node_id"),
		func(ctx context.Context, in UpdateAnalysisNodeScriptInput) (UpdateAnalysisNodeScriptOutput, error) {
			projectID, err := requireProjectID(ctx, UpdateAnalysisNodeScriptToolName)
			if err != nil {
				return UpdateAnalysisNodeScriptOutput{}, err
			}

			nodeID, err := parseAnalysisNodeID(in.AnalysisNodeID)
			if err != nil {
				return UpdateAnalysisNodeScriptOutput{}, wrapToolNameError(UpdateAnalysisNodeScriptToolName, err)
			}

			name := strings.TrimSpace(in.Name)
			file, err := parseResourceFile(in.File, UpdateAnalysisNodeScriptToolName, runtimecontext.ResourceFileParams)
			if err != nil {
				return UpdateAnalysisNodeScriptOutput{}, err
			}
			edit, err := resourceEditFrom(UpdateAnalysisNodeScriptToolName, file, in.Content, in.OldString, in.NewString)
			if err != nil {
				return UpdateAnalysisNodeScriptOutput{}, err
			}
			if name == "" && in.RequestParam == nil && edit.IsZero() {
				return UpdateAnalysisNodeScriptOutput{}, fmt.Errorf("%s: at least one of name / request_param / file edit must be provided", UpdateAnalysisNodeScriptToolName)
			}
			if !edit.IsZero() && in.RequestParam != nil {
				return UpdateAnalysisNodeScriptOutput{}, fmt.Errorf("%s: file edit cannot be combined with request_param; choose one style", UpdateAnalysisNodeScriptToolName)
			}

			if updater == nil {
				return UpdateAnalysisNodeScriptOutput{}, fmt.Errorf("%s: analysis node updater is not available in this runtime", UpdateAnalysisNodeScriptToolName)
			}

			preview, err := previewUpdateAnalysisNodeScript(ctx, browser, projectID, nodeID, in.RequestParam, edit)
			if err != nil {
				return UpdateAnalysisNodeScriptOutput{AnalysisNodeID: nodeID, Error: err.Error()}, nil
			}
			if err := authorizeResourceWrite(ctx, UpdateAnalysisNodeScriptToolName, fmt.Sprintf("Update analysis node %d", nodeID), preview); err != nil {
				return UpdateAnalysisNodeScriptOutput{}, err
			}

			input := runtimecontext.ScriptAnalysisUpdateInput{
				ProjectID:      projectID,
				AnalysisNodeID: nodeID,
				RequestParam:   in.RequestParam,
				File:           edit.File,
				Content:        edit.Content,
				OldString:      edit.OldString,
				NewString:      edit.NewString,
			}
			if name != "" {
				input.Name = &name
			}

			result, err := updater.UpdateScriptAnalysis(ctx, input)
			if err != nil {
				return UpdateAnalysisNodeScriptOutput{
					AnalysisNodeID: nodeID,
					Error:          err.Error(),
				}, nil
			}

			return UpdateAnalysisNodeScriptOutput{
				AnalysisNodeID: result.AnalysisNodeID,
				Name:           result.Name,
				ScriptID:       result.ScriptID,
				WorkspaceDir:   result.WorkspaceDir,
				ParamsPath:     result.ParamsPath,
				CommandPath:    result.CommandPath,
				RequestParam:   result.RequestParam,
				Warnings:       result.Warnings,
				Changed:        result.Changed,
			}, nil
		},
	)
}

// previewUpdateAnalysisNodeScript 生成批准前预览：params.json 旧内容 → 新内容 diff。
//
// 注意 request_param 的两种来源必须区分：
//   - request_param 是数据库字段（AnalysisNode.RequestParam），预览的 before 必须取
//     节点记录上的值，而不是读 params.json（该文件由 Prepare 重新生成，格式 / 内容
//     可能与库中 request_param 不一致）；
//   - file=params 才是编辑 params.json 文件，此时 before 取磁盘正文。
//
// 未给出 request_param 且没有文件编辑时没有改动可预览（仅改名）。
func previewUpdateAnalysisNodeScript(ctx context.Context, browser runtimecontext.AnalysisNodeBrowser, projectID, nodeID int64, requestParam map[string]any, edit runtimecontext.ResourceFileEdit) (tool.PermissionPreview, error) {
	if requestParam == nil && edit.IsZero() {
		return tool.PermissionPreview{}, nil
	}

	// 1) request_param（数据库字段）路径：before 取节点记录上的 RequestParam。
	if requestParam != nil {
		path := "params.json"
		before := ""
		if browser != nil {
			current, err := browser.GetAnalysisNodeByID(ctx, projectID, nodeID)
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
		// 无浏览器时退化为「无旧值」的预览，不影响授权与写入本身。
		if edit.Content != nil {
			return textDiffPreview("params.json", "", *edit.Content), nil
		}
		return tool.PermissionPreview{}, nil
	}
	current, err := browser.ReadAnalysisNodeFile(ctx, projectID, nodeID, runtimecontext.ResourceFileParams)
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
