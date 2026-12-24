package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// UpdateSessionToolName 是「更新当前会话」工具名。
const UpdateSessionToolName = "update_session"

// sessionTitleMaxRunes 限制标题长度，与 agent_sessions.title 的 varchar(255) 对齐。
const sessionTitleMaxRunes = 255

// UpdateSessionInput 是 update_session 工具的入参。
//
// 目标会话不在入参里：它由执行事实提供（tool.SessionIDFrom），保证模型只能修改
// 当前正在运行的会话，不能越权改动别的会话。
//
// Title / Resources / ContainerTemplateID 均为可选：nil 表示该字段保持不变（只写一个不会清空其它）。
type UpdateSessionInput struct {
	Title *string `json:"title"`
	// Resources 是会话结果资源类型的完整列表（整体替换）；nil 表示不修改，
	// 空数组表示清空。
	Resources *[]agenttypes.SessionResourceType `json:"resources"`
	// ContainerTemplateID 是会话默认容器模板 ID（支持 "@container:<id>"）；nil 表示不修改。
	// exec 与 create_analysis_node_job 使用该模板：切换容器时先更新它，再调用 exec /
	// create_analysis_node_job。
	ContainerTemplateID *string `json:"container_template_id"`
}

// UpdateSessionOutput 是 update_session 工具返回给模型的结果。
type UpdateSessionOutput struct {
	SessionID           int64                            `json:"session_id,string"`
	Title               string                           `json:"title,omitempty"`
	Resources           []agenttypes.SessionResourceType `json:"resources,omitempty"`
	ContainerTemplateID int64                            `json:"container_template_id,string,omitempty"`
	Message             string                           `json:"message,omitempty"`
	Error               string                           `json:"error,omitempty"`
}

// UpdateSession 返回「更新当前会话」工具（标题 / 会话结果资源类型 / 默认容器模板）。
//
// 行为：
//   - 目标会话取自执行事实（当前任务的 SessionID），模型不提供 session_id；
//   - title 提供时清洗（压缩空白、去掉包裹引号 / 标点）并截断到 255 个字符；
//   - resources 提供时作为完整列表整体替换（清洗 + 去重，未知类型报错）；
//   - container_template_id 提供时更新会话默认容器模板（必须是已存在的模板），
//     后续 exec / create_analysis_node_job 即使用新模板；
//   - title / resources / container_template_id 至少提供一个，未提供的字段保持原值；
//   - 成功后推送事件刷新会话列表 / 会话结果面板；会话归属由实现侧按当前用户校验。
//
// 该工具会修改业务数据（写库），因此声明 write 授权。
func UpdateSession(updater runtimecontext.SessionUpdater) tool.Tool {
	return tool.NewFunc(
		UpdateSessionToolName,
		"Update the CURRENT chat session (the conversation this task is running in). You may rename it and/or replace its result resource list. Pass only the fields you want to change: omit title to keep the current title, omit resources to keep the current resources. The target session comes from execution facts, so other sessions cannot be modified. Changes are saved to the database and the open UI is refreshed automatically; a write permission is requested first.",
		tool.Schema("更新当前会话的入参（title / resources / container_template_id 至少提供一个）", map[string]any{
			"title": tool.StringProperty("新的会话标题，简洁具体（建议不超过 20 个汉字，或其它语言约 40 个字符），不要引号、编号或句末标点。省略则标题保持不变。"),
			"resources": map[string]any{
				"type":        "array",
				"description": "会话结果资源类型的完整列表（整体替换，重复项自动去重）。省略则资源列表保持不变；传空数组清空。",
				"items": map[string]any{
					"type": "string",
					"enum": []string{
						string(agenttypes.SessionResourceTypePlan),
						string(agenttypes.SessionResourceTypeScript),
						string(agenttypes.SessionResourceTypeWorkflow),
						string(agenttypes.SessionResourceTypeAnalysis),
						string(agenttypes.SessionResourceTypeAnalysisNode),
						string(agenttypes.SessionResourceTypeProjectReport),
						string(agenttypes.SessionResourceTypeFile),
					},
				},
			},
			"container_template_id": tool.StringProperty("会话默认容器模板 ID（整数，字符串以保精度；必须是已存在的模板）。省略则默认容器模板保持不变。传入后，后续 exec 与 create_analysis_node_job 会用该模板，因此切换容器先改这里再调用 exec / create_analysis_node_job。"),
		}),
		func(ctx context.Context, in UpdateSessionInput) (UpdateSessionOutput, error) {
			sessionID := tool.SessionIDFrom(ctx)
			if sessionID <= 0 {
				return UpdateSessionOutput{}, fmt.Errorf("%s: session_id is required in this runtime", UpdateSessionToolName)
			}
			if in.Title == nil && in.Resources == nil && in.ContainerTemplateID == nil {
				return UpdateSessionOutput{}, fmt.Errorf("%s: at least one of title / resources / container_template_id is required", UpdateSessionToolName)
			}

			params := runtimecontext.SessionUpdateParams{}
			if in.Title != nil {
				title := normalizeSessionTitleInput(*in.Title)
				if title == "" {
					return UpdateSessionOutput{}, fmt.Errorf("%s: title is required when provided", UpdateSessionToolName)
				}
				params.Title = &title
			}
			if in.Resources != nil {
				resources, err := agenttypes.NormalizeSessionResources(*in.Resources)
				if err != nil {
					return UpdateSessionOutput{}, fmt.Errorf("%s: %w", UpdateSessionToolName, err)
				}
				values := make([]string, 0, len(resources))
				for _, resourceType := range resources {
					values = append(values, string(resourceType))
				}
				params.Resources = &values
			}
			if in.ContainerTemplateID != nil {
				containerTemplateID, err := parseContainerTemplateID(*in.ContainerTemplateID)
				if err != nil {
					return UpdateSessionOutput{}, fmt.Errorf("%s: %w", UpdateSessionToolName, err)
				}
				if containerTemplateID <= 0 {
					return UpdateSessionOutput{}, fmt.Errorf("%s: container_template_id is required when provided", UpdateSessionToolName)
				}
				params.ContainerTemplateID = &containerTemplateID
			}
			if updater == nil {
				return UpdateSessionOutput{}, fmt.Errorf("%s: session updater is not available in this runtime", UpdateSessionToolName)
			}

			result, err := updater.UpdateSession(ctx, sessionID, tool.UserIDFrom(ctx), params)
			if err != nil {
				return UpdateSessionOutput{SessionID: sessionID, Error: err.Error()}, nil
			}
			out := UpdateSessionOutput{SessionID: result.SessionID, Message: "session updated"}
			if result.TitleUpdated {
				out.Title = result.Title
			}
			if result.ResourcesUpdated {
				out.Resources = make([]agenttypes.SessionResourceType, 0, len(result.Resources))
				for _, resourceType := range result.Resources {
					out.Resources = append(out.Resources, agenttypes.SessionResourceType(resourceType))
				}
			}
			if result.ContainerTemplateUpdated {
				out.ContainerTemplateID = result.ContainerTemplateID
			}
			return out, nil
		},
	).WithPermission("write", "", "更新当前会话")
}

// normalizeSessionTitleInput 清洗模型给出的标题：
// 压缩所有空白（含换行）、反复去掉包裹符号与句末标点，并截断到列宽上限。
func normalizeSessionTitleInput(raw string) string {
	title := strings.Join(strings.Fields(raw), " ")
	for range 3 {
		trimmed := strings.Trim(title, "\"'`“”‘’「」【】*_# ")
		trimmed = strings.TrimRight(trimmed, "。.!！?？;；,，:：")
		if trimmed == title {
			break
		}
		title = trimmed
	}
	if runes := []rune(title); len(runes) > sessionTitleMaxRunes {
		title = string(runes[:sessionTitleMaxRunes])
	}
	return title
}
