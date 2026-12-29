package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// GetSessionToolName 是「查看当前会话」工具名。
const GetSessionToolName = "get_session"

// GetSessionInput 是 get_session 工具的入参（无字段，直接调用即可）。
//
// 目标会话不在入参里：它由执行事实提供（tool.SessionIDFrom），保证模型只能查看
// 当前正在运行的会话，不能越权读取别的会话。
type GetSessionInput struct{}

// GetSessionOutput 是 get_session 工具返回给模型的结果。
//
// 字段与 update_session 的输出对齐，便于 get → update 对照：
// 想改名 / 换容器 / 改资源时，把要改的字段传给 update_session。
type GetSessionOutput struct {
	SessionID           int64                            `json:"session_id,string"`
	Title               string                           `json:"title"`
	Resources           []agenttypes.SessionResourceType `json:"resources,omitempty"`
	ContainerTemplateID int64                            `json:"container_template_id,string,omitempty"`
	// ContainerTemplateName 是容器模板的展示名；模板已删除时为空串（此时可先
	// list_container_templates 选一个新模板，再用 update_session 切换）。
	ContainerTemplateName string `json:"container_template_name,omitempty"`
	Error                 string `json:"error,omitempty"`
}

// GetSession 返回「查看当前会话」工具（标题 / 会话结果资源类型 / 默认容器模板）。
//
// 行为：
//   - 目标会话取自执行事实（当前任务的 SessionID），模型不提供 session_id；
//   - 只读：不修改任何字段；改名 / 换容器 / 改资源用 update_session；
//   - container_template_name 由实现按模板 ID 实时回填（模板已删除时为空串）。
//
// 该工具是只读的，因此声明 read 授权：上层在执行前会先走权限门禁。
func GetSession(reader runtimecontext.SessionReader) tool.Tool {
	return tool.NewFunc(
		GetSessionToolName,
		"Read the CURRENT chat session (the conversation this task is running in): its title, result resource list, and default container template (id + display name). The target session comes from execution facts, so other sessions cannot be read. Use it to confirm the current session state, for example before renaming it or switching the container with update_session. Read-only; takes no arguments.",
		tool.Schema("查看当前会话的入参（无字段，直接调用即可）", map[string]any{}),
		func(ctx context.Context, _ GetSessionInput) (GetSessionOutput, error) {
			sessionID := tool.SessionIDFrom(ctx)
			if sessionID <= 0 {
				return GetSessionOutput{}, fmt.Errorf("%s: session_id is required in this runtime", GetSessionToolName)
			}
			if reader == nil {
				return GetSessionOutput{}, fmt.Errorf("%s: session reader is not available in this runtime", GetSessionToolName)
			}

			snapshot, err := reader.GetSession(ctx, sessionID, tool.UserIDFrom(ctx))
			if err != nil {
				return GetSessionOutput{SessionID: sessionID, Error: err.Error()}, nil
			}
			out := GetSessionOutput{SessionID: snapshot.SessionID, Title: snapshot.Title}
			if len(snapshot.Resources) > 0 {
				out.Resources = make([]agenttypes.SessionResourceType, 0, len(snapshot.Resources))
				for _, resourceType := range snapshot.Resources {
					out.Resources = append(out.Resources, agenttypes.SessionResourceType(resourceType))
				}
			}
			if snapshot.ContainerTemplateID > 0 {
				out.ContainerTemplateID = snapshot.ContainerTemplateID
			}
			out.ContainerTemplateName = snapshot.ContainerTemplateName
			return out, nil
		},
	).WithPermission("read", "", "查看当前会话的标题与容器模板")
}
