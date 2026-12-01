package builtin

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// CreateScriptToolName 是「创建脚本 + 分析节点」工具名。
const CreateScriptToolName = "create_script"

// DefaultScriptType 是 create_script 未指定 script_type 时使用的脚本类型。
const DefaultScriptType = "qmd"

// CreateScriptInput 是 create_script 工具的入参（只创建脚本，不创建分析节点）。
//
// ProjectID 不由模型提供：它取自执行事实（tool.ProjectIDFrom，当前用户激活项目），
// 避免模型把脚本写到别的项目里。
type CreateScriptInput struct {
	Name                string `json:"name"`                  // 脚本名称（Script.Name）
	Description         string `json:"description"`           // 脚本描述（Script.Description）
	ContainerTemplateID string `json:"container_template_id"` // 容器运行配置 ID（字符串以保精度），必填
	ScriptType          string `json:"script_type"`           // 脚本类型：qmd（默认）/ r / python / shell / jupyter
	// Inputs / Outputs 是脚本的输入输出契约（写入 io_schema.json 的 inputs / outputs）。
	// 为空时使用系统的默认 schema。
	Inputs  []map[string]any `json:"inputs"`
	Outputs []map[string]any `json:"outputs"`
	// 以下三个字段允许在创建时直接写入文件正文，避免再走 coder write / bash：
	// ScriptContent 是脚本主文件正文（为空时用该脚本类型的默认模板）；
	// IOSchema 是 io_schema.json 原文（为空时由 Inputs / Outputs 生成）；
	// Readme 是 README.md 正文（为空时不写 README）。
	ScriptContent string `json:"script_content"`
	IOSchema      string `json:"io_schema"`
	Readme        string `json:"readme"`
}

// CreateScriptOutput 是 create_script 工具返回给模型的结果。
//
// 除 ID 之外，把新脚本在磁盘上的关键路径一并返回，模型可直接读写：
//   - ScriptFilePath：脚本主文件（如 main.R），由 types.Script.Files 推导；
//   - IOSchemaPath：脚本目录下的 io_schema.json，同样取自 types.Script.Files。
//
// 需要运行脚本时，再用 create_analysis_node_script 建节点（节点 ID / 工作目录 / params.json
// 路径由该工具返回）。
type CreateScriptOutput struct {
	ScriptID       int64  `json:"script_id,string"`
	ScriptKey      string `json:"script_key,omitempty"`
	ScriptName     string `json:"script_name,omitempty"`
	ScriptFilePath string `json:"script_file_path,omitempty"`
	IOSchemaPath   string `json:"io_schema_path,omitempty"`
	// ScriptType 是实际生效的脚本类型（未传时为 qmd）。
	ScriptType string `json:"script_type,omitempty"`

	// ContainerTemplateID / ContainerTemplateName 是脚本使用的容器模板。
	ContainerTemplateID   int64  `json:"container_template_id,string,omitempty"`
	ContainerTemplateName string `json:"container_template_name,omitempty"`

	Error string `json:"error,omitempty"`
}

// CreateScript 返回一个「创建脚本」工具（只建脚本，不建分析节点）。
//
// 行为：
//   - 从 RuntimeContext 取当前项目 ID（缺失时直接报错，避免写到错误项目）；
//   - script_type 为空时按 DefaultScriptType（qmd）处理；
//   - container_template_id 必填（> 0），不再回退到系统默认模板；
//   - inputs / outputs 非空时写入脚本目录的 io_schema.json（这是脚本的参数契约，
//     之后 create_analysis_node_script 会按它初始化节点的 inputs_patterns / output_patterns）；
//   - 通过注入的 ScriptCreator 落库 Script 并初始化脚本目录（主文件、io_schema.json）；
//   - 把新脚本主文件路径与 io_schema.json 路径回传给模型。
//
// 该工具会创建业务数据（写库 + 写盘），因此声明 write 授权：上层在执行前会先走权限门禁。
func CreateScript(creator runtimecontext.ScriptCreator, recorders ...sessionResourceTypeRecorder) tool.Tool {
	recorder := firstRecorder(recorders)
	return tool.NewFunc(
		CreateScriptToolName,
		"创建一个新的分析脚本（只创建脚本，不创建分析节点）。返回脚本 ID、脚本主文件路径与 io_schema.json 路径。可直接用 script_content / io_schema / readme 一次性写入三个文件正文（对应 script_file / io_schema / readme），无需再用 write / edit / bash；inputs / outputs 仅在未提供 io_schema 时用于生成 io_schema.json。需要运行脚本时，再调用 create_analysis_node_script（传入本工具返回的 script_id）创建分析节点。未指定 script_type 时默认使用 qmd。container_template_id 必填：必须显式传入一个容器模板 ID（用户消息里的 @container:<id> 直接把冒号后的 ID 传入；不确定有哪些模板时先调用 list_container_templates 或 get_container_template）。",
		tool.Schema("创建脚本的入参", map[string]any{
			"name":                  tool.StringProperty("脚本名称（同名脚本在同一项目下应唯一，由业务侧校验）。"),
			"description":           tool.StringProperty("脚本用途描述（可选），用于说明该脚本做什么。"),
			"container_template_id": tool.StringProperty("容器运行配置 ID（必填，整数，字符串以保精度）；可直接使用用户消息里的 @container:<id>（冒号后的 ID）。"),
			"script_type":           tool.StringProperty("脚本类型：qmd（默认）/ r / python / shell / jupyter（决定主文件名与初始化模板）。"),
			"script_content":        tool.StringProperty("脚本主文件正文（write to script_file）。为空时使用该脚本类型的默认模板。"),
			"io_schema":             tool.StringProperty("io_schema.json 原文（write to io_schema）。给出时忽略 inputs / outputs；为空时按 inputs / outputs 生成。"),
			"readme":                tool.StringProperty("README.md 正文（write to readme）。为空时不写 README。"),
			"inputs":                ioItemsSchema("脚本输入契约列表（io_schema.json 的 inputs）。name 即 params.json 中的参数名，脚本内需按该名取参数；type 常见值：BaseInput / file / string / number / boolean 等。"),
			"outputs":               ioItemsSchema("脚本输出契约列表（io_schema.json 的 outputs）。name 为输出名，type 通常为 file。"),
		}, "name", "container_template_id"),
		func(ctx context.Context, in CreateScriptInput) (CreateScriptOutput, error) {
			projectID := tool.ProjectIDFrom(ctx)
			if projectID <= 0 {
				return CreateScriptOutput{}, fmt.Errorf("create_script: project_id is required (no active project in this conversation)")
			}

			name := strings.TrimSpace(in.Name)
			if name == "" {
				return CreateScriptOutput{}, fmt.Errorf("create_script: name is required")
			}
			scriptType := strings.ToLower(strings.TrimSpace(in.ScriptType))
			if scriptType == "" {
				scriptType = DefaultScriptType
			}

			containerTemplateID, err := parseContainerTemplateID(in.ContainerTemplateID)
			if err != nil {
				return CreateScriptOutput{}, err
			}

			if creator == nil {
				return CreateScriptOutput{}, fmt.Errorf("create_script: script creator is not available in this runtime")
			}

			preview := previewNewFiles([]newFilePreview{
				{Path: "script_file", Content: in.ScriptContent},
				{Path: "io_schema.json", Content: in.IOSchema},
				{Path: "README.md", Content: in.Readme},
			})
			if err := authorizeResourceWrite(ctx, CreateScriptToolName, fmt.Sprintf("Create script %s", name), preview); err != nil {
				return CreateScriptOutput{}, err
			}
			recordSessionResourceType(ctx, recorder, agenttypes.SessionResourceTypeScript)

			result, err := creator.CreateScript(ctx, runtimecontext.ScriptCreateInput{
				ProjectID:           projectID,
				Name:                name,
				Description:         strings.TrimSpace(in.Description),
				ContainerTemplateID: containerTemplateID,
				ScriptType:          scriptType,
				Inputs:              normalizeIOSchemaItems(in.Inputs),
				Outputs:             normalizeIOSchemaItems(in.Outputs),
				ScriptContent:       in.ScriptContent,
				IOSchema:            in.IOSchema,
				Readme:              in.Readme,
			})
			if err != nil {
				return CreateScriptOutput{Error: err.Error()}, nil
			}

			out := CreateScriptOutput{
				ScriptID:              result.ScriptID,
				ScriptKey:             result.ScriptKey,
				ScriptName:            result.ScriptName,
				ScriptFilePath:        result.ScriptFilePath,
				IOSchemaPath:          result.IOSchemaPath,
				ScriptType:            scriptType,
				ContainerTemplateID:   result.ContainerTemplateID,
				ContainerTemplateName: result.ContainerTemplateName,
			}
			return out, nil
		},
	)
}

// ioItemsSchema 构造 io_schema inputs / outputs 的 JSON Schema（对象数组）。
func ioItemsSchema(description string) map[string]any {
	return map[string]any{
		"type":        "array",
		"description": description,
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name":        map[string]any{"type": "string", "description": "参数名（唯一，params.json 中的键）。"},
				"type":        map[string]any{"type": "string", "description": "输入 / 输出类型，如 BaseInput、file、string、number、boolean。"},
				"label":       map[string]any{"type": "string", "description": "表单展示名（可选，默认同 name）。"},
				"required":    map[string]any{"type": "boolean", "description": "是否必填（可选，默认 true）。"},
				"description": map[string]any{"type": "string", "description": "参数说明，会展示在人类用户的表单上（可选）。"},
			},
			"required": []string{"name"},
		},
	}
}

// normalizeIOSchemaItems 清洗模型给出的 io_schema 条目：
//   - 丢弃 name 为空的条目（无法作为参数键）；
//   - 缺失 label 时用 name 补齐，缺失 required 时补 true，缺失 type 时补 BaseInput。
//
// 输出侧的默认 type 由上层（container）统一改为 file，这里只保证结构完整。
// 返回 nil 表示「未提供」，由上层回落默认 schema。
func normalizeIOSchemaItems(items []map[string]any) []map[string]any {
	if len(items) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(items))
	for _, item := range items {
		if item == nil {
			continue
		}
		name := strings.TrimSpace(fmt.Sprintf("%v", item["name"]))
		if name == "" || name == "<nil>" {
			continue
		}
		normalized := make(map[string]any, len(item)+3)
		for k, v := range item {
			normalized[k] = v
		}
		normalized["name"] = name
		if strings.TrimSpace(fmt.Sprintf("%v", normalized["type"])) == "" || fmt.Sprint(normalized["type"]) == "<nil>" {
			normalized["type"] = "BaseInput"
		}
		if strings.TrimSpace(fmt.Sprintf("%v", normalized["label"])) == "" || fmt.Sprint(normalized["label"]) == "<nil>" {
			normalized["label"] = name
		}
		if _, ok := normalized["required"]; !ok {
			normalized["required"] = true
		}
		out = append(out, normalized)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// parseContainerTemplateID 解析 container_template_id；为空时返回 0。
//
// 是否为 0 合法由调用方决定：create_script 与 create_analysis_node_agent 都要求必填（> 0）。
// 容错处理用户 / 模型可能带上的 "@container:" 前缀（如 "@container:2109711590457610240"）。
func parseContainerTemplateID(raw string) (int64, error) {
	idStr := strings.TrimSpace(raw)
	if idx := strings.Index(idStr, "@container:"); idx >= 0 {
		idStr = strings.TrimSpace(idStr[idx+len("@container:"):])
	}
	if idStr == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid container_template_id %q: %w", idStr, err)
	}
	if id < 0 {
		return 0, fmt.Errorf("container_template_id must not be negative")
	}
	return id, nil
}
