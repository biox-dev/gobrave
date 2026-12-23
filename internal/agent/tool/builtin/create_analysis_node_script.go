package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// CreateAnalysisNodeScriptToolName 是「为已有脚本创建分析节点」工具名。
const CreateAnalysisNodeScriptToolName = "create_analysis_node_script"

// CreateAnalysisNodeScriptInput 是 create_analysis_node_script 工具的入参。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目）。
type CreateAnalysisNodeScriptInput struct {
	ScriptID     string         `json:"script_id"`     // 脚本主键 ID（必填，字符串以保精度）
	Name         string         `json:"name"`          // 节点名称（必填，有意义的中文或英文）
	RequestParam map[string]any `json:"request_param"` // 初始请求参数（键为 io_schema inputs 的 name），可留空
}

// CreateAnalysisNodeScriptOutput 是 create_analysis_node_script 工具返回给模型的结果。
//
// 除节点自身的路径（WorkspaceDir / ParamsPath）之外，也回传脚本在磁盘上的关键路径：
//   - ScriptFilePath：脚本主文件（如 main.R），由 types.Script.Files 推导；
//   - IOSchemaPath：脚本目录下的 io_schema.json（节点 patterns 的来源）。
type CreateAnalysisNodeScriptOutput struct {
	AnalysisNodeID int64          `json:"analysis_node_id,string,omitempty"`
	Name           string         `json:"name,omitempty"`
	ScriptID       int64          `json:"script_id,string,omitempty"`
	ScriptName     string         `json:"script_name,omitempty"`
	ScriptType     string         `json:"script_type,omitempty"`
	ScriptFilePath string         `json:"script_file_path,omitempty"`
	IOSchemaPath   string         `json:"io_schema_path,omitempty"`
	WorkspaceDir   string         `json:"workspace_dir,omitempty"`
	ParamsPath     string         `json:"params_path,omitempty"`
	RequestParam   map[string]any `json:"request_param,omitempty"`
	Error          string         `json:"error,omitempty"`
}

// createAnalysisNodeScriptDescription 返回 create_analysis_node_script 的工具描述（Markdown 格式）。
//
// 把「节点如何从脚本 io_schema 初始化输出契约」「系统在什么条件下把产物登记为
// output_files」以及「要新增 / 调整登记产物时应改 io_schema 再重跑」写进描述，
// 模型只看工具描述就能判断该节点会收录哪些文件、缺文件时改哪里。
func createAnalysisNodeScriptDescription() string {
	return `## 用途

为已有脚本创建一个新的独立分析节点（可反复创建，用于同一脚本的多次独立分析）。所属项目取自当前会话上下文，无需传入。

## 入参

- **script_id**（必填）：脚本主键 ID（整数，字符串以保精度）。
- **name**（必填）：节点名称，必须是能说明本次分析的有意义名称（中文或英文），如 spleen_gene_count_SP_vs_SA、脾脏基因计数_SP_vs_SA差异分析；不会再回落到脚本名称。
- **request_param**（可选）：节点初始请求参数，键为脚本 io_schema.json inputs 中各条目的 name；传入时按 io_schema 解析并生成 params.json。

本工具只创建节点，不运行；创建后调用 **run_analysis_node**（analysis_node_id 取本工具返回的 analysis_node_id）运行；需要后台执行时传 async=true，随后用 wait_task / get_task 查询或等待。

## 返回字段

节点 ID、节点名称、脚本 ID / 名称 / 类型、工作目录（workspace_dir）、params.json 路径、脚本主文件路径（script_file_path）、io_schema.json 路径（io_schema_path）。运行结果（status / success / log）由 run_analysis_node / wait_task 返回。

## 产物文件（output_files）：系统自动登记

脚本节点（creation_source=script）在创建 / 每次运行时按脚本最新 io_schema.json 的 outputs 初始化节点的 output_patterns。节点运行成功且输出校验通过后，系统会把 output_patterns 中 type=file 的条目对应的真实产物登记到文件表 go_file（analysis_node_id 指向该节点），之后可用 get_analysis_node 的 output_files 查看，或在数据集 / 下游节点里引用：

- file_key 为该输出的句柄名（io_schema outputs 条目的 name），role 取该条目的 role 字段（缺省 DEFAULT）。
- 脚本必须把产物写到节点的 output/ 目录，并在 output/outputs.json 中按输出句柄给出真实产物路径；outputs.json 缺少句柄（或路径不存在）时输出校验失败，节点判失败且不会登记文件。
- 只有运行成功才登记；重复运行按 (analysis_node_id, file_key) 覆盖更新。

如果希望某些产物被系统收录：先用 update_script 修改脚本 io_schema.json 的 outputs（把产物句柄声明为 {"type": "file"}，必要时给出 role），确保脚本写出对应文件并登记到 output/outputs.json，再用 update_analysis_node_script（运行前按最新 io_schema 刷新 output_patterns）或直接 run_analysis_node 重新运行，不要重复新建节点。`
}

// CreateAnalysisNodeScript 返回一个「为已有脚本创建分析节点」工具。
//
// 行为：按脚本最新 io_schema.json 初始化节点的 inputs_patterns / output_patterns；
// request_param 非空时按脚本表单解析出 resolved_inputs 并写入节点，同时生成
// params.json / run.sh 等运行期文件。本工具只创建节点，不运行；运行由
// run_analysis_node 负责（支持 async）。
//
// 节点的产物由系统在运行成功后按 output_patterns 中 type=file 的条目自动登记到
// go_file（用 get_analysis_node 的 output_files 查看），相关规则写在工具描述里。
//
// 该工具会创建业务数据（写库 + 写盘），不会触发运行，因此声明 write 授权。
func CreateAnalysisNodeScript(creator runtimecontext.AnalysisNodeCreator, recorders ...sessionResourceTypeRecorder) tool.Tool {
	recorder := firstRecorder(recorders)
	return tool.NewFunc(
		CreateAnalysisNodeScriptToolName,
		createAnalysisNodeScriptDescription(),
		tool.Schema("为已有脚本创建分析节点的入参", map[string]any{
			"script_id": tool.StringProperty("脚本主键 ID（必填，整数，字符串以保精度）。"),
			"name":      tool.StringProperty("节点名称（必填），必须是能说明本次分析的有意义名称（中文或英文），如 spleen_gene_count_SP_vs_SA 或 脾脏基因计数_SP_vs_SA差异分析。"),
			"request_param": map[string]any{
				"type":        "object",
				"description": "节点的初始请求参数对象，键为脚本 io_schema.json inputs 中各条目的 name。可留空，留空时仅按 io_schema 初始化节点输入输出契约。",
			},
		}, "script_id", "name"),
		func(ctx context.Context, in CreateAnalysisNodeScriptInput) (CreateAnalysisNodeScriptOutput, error) {
			projectID := tool.ProjectIDFrom(ctx)
			if projectID <= 0 {
				return CreateAnalysisNodeScriptOutput{}, fmt.Errorf("create_analysis_node_script: project_id is required (no active project in this conversation)")
			}

			scriptID, err := parseScriptID(in.ScriptID)
			if err != nil {
				return CreateAnalysisNodeScriptOutput{}, fmt.Errorf("create_analysis_node_script: %w", err)
			}

			name := strings.TrimSpace(in.Name)
			if name == "" {
				return CreateAnalysisNodeScriptOutput{}, fmt.Errorf("create_analysis_node_script: name is required (use a meaningful Chinese or English node name)")
			}

			if creator == nil {
				return CreateAnalysisNodeScriptOutput{}, fmt.Errorf("create_analysis_node_script: analysis node creator is not available in this runtime")
			}

			if err := authorizeResourceWrite(ctx, CreateAnalysisNodeScriptToolName, fmt.Sprintf("Create analysis node from script %d", scriptID), previewCreateAnalysisNodeScript(ctx, in)); err != nil {
				return CreateAnalysisNodeScriptOutput{}, err
			}
			recordSessionResourceType(ctx, recorder, agenttypes.SessionResourceTypeAnalysisNode)

			result, err := creator.CreateAnalysisNode(ctx, runtimecontext.AnalysisNodeCreateInput{
				ProjectID:    projectID,
				ScriptID:     scriptID,
				Name:         name,
				RequestParam: in.RequestParam,
			})
			if err != nil {
				return CreateAnalysisNodeScriptOutput{Error: err.Error()}, nil
			}

			return CreateAnalysisNodeScriptOutput{
				AnalysisNodeID: result.AnalysisNodeID,
				Name:           result.Name,
				ScriptID:       result.ScriptID,
				ScriptName:     result.ScriptName,
				ScriptType:     result.ScriptType,
				ScriptFilePath: result.ScriptFilePath,
				IOSchemaPath:   result.IOSchemaPath,
				WorkspaceDir:   result.WorkspaceDir,
				ParamsPath:     result.ParamsPath,
				RequestParam:   result.RequestParam,
			}, nil
		},
	)
}

// previewCreateAnalysisNodeScript 生成批准前预览：新节点 params.json 将写入的请求参数
// （新增文件 diff）。未给出 request_param 时没有可预览的内容。
func previewCreateAnalysisNodeScript(_ context.Context, in CreateAnalysisNodeScriptInput) tool.PermissionPreview {
	if in.RequestParam == nil {
		return tool.PermissionPreview{}
	}
	content := paramsJSONContent(in.RequestParam)
	if content == "" {
		return tool.PermissionPreview{}
	}
	return textDiffPreview("params.json", "", content)
}
