package builtin

import (
	"context"
	"fmt"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// sessionResourceLinker 记录「当前会话 ↔ 资源」关联（由 SessionResourceService 实现）。
//
// 与 planSessionLinker 是结构相同的窄端口：这里用更通用的名字，供 add_session_resource
// 复用；Deps 只暴露 sessionResourceLister，运行时按需断言，测试 fake 只需实现被用到的方法。
type sessionResourceLinker interface {
	LinkFromContext(ctx context.Context, resourceType agenttypes.SessionResourceType, resourceIDs ...int64) error
}

// AddSessionResourceToolName 是「把资源添加到当前会话」工具名。
const AddSessionResourceToolName = "add_session_resource"

// AddSessionResourceInput 是 add_session_resource 工具的入参。
//
// 目标会话不在入参里：它取自执行事实（tool.SessionIDFrom），即当前正在运行的会话，
// 保证模型只能把资源登记到自己的会话结果里，不能越权写入别的会话。
type AddSessionResourceInput struct {
	// ResourceType 取 script / workflow / analysis_node / analysis / project_report / plan。
	ResourceType string `json:"resource_type"`
	// ResourceID 是资源本身的主键（字符串以保 int64 精度）。
	ResourceID string `json:"resource_id"`
}

// AddSessionResourceOutput 是 add_session_resource 工具返回给模型的结果。
type AddSessionResourceOutput struct {
	SessionID    int64  `json:"session_id,string"`
	ResourceType string `json:"resource_type"`
	ResourceID   int64  `json:"resource_id,string"`
	Message      string `json:"message,omitempty"`
	Error        string `json:"error,omitempty"`
}

// AddSessionResource 把一条已有资源关联（登记）到当前会话的结果里。
//
// 行为：
//   - 目标会话取自执行事实（当前任务的 SessionID），模型只需提供 resource_type + resource_id；
//   - resource_type 必须是受支持的取值，resource_id 必须是正整数；
//   - 关联写入 agent_session_resources；重复关联由底层 INSERT ... ON CONFLICT DO NOTHING 静默跳过；
//   - 只有真正新增关联时服务层才推送一次实时事件，刷新前端会话资源面板。
//
// 该工具会写业务关联数据，因此声明 write 授权。
func AddSessionResource(linker sessionResourceLinker) tool.Tool {
	return tool.NewFunc(
		AddSessionResourceToolName,
		"Add an existing resource to the CURRENT session's results (shown in the session resource panel). Provide resource_type (script / workflow / analysis_node / analysis / project_report / plan) and resource_id of the resource you want to record as produced by this session. The target session comes from execution facts, so you cannot add resources to another session. Linking the same resource twice is a silent no-op.",
		tool.Schema("把资源添加到当前会话的入参", map[string]any{
			"resource_type": tool.StringProperty("资源类型：script / workflow / analysis_node / analysis / project_report / plan。"),
			"resource_id":   tool.StringProperty("资源 ID（对应类型的资源主键，正整数；以字符串传入以保精度）。"),
		}, "resource_type", "resource_id"),
		func(ctx context.Context, in AddSessionResourceInput) (AddSessionResourceOutput, error) {
			sessionID := tool.SessionIDFrom(ctx)
			if sessionID <= 0 {
				return AddSessionResourceOutput{}, fmt.Errorf("%s: session_id is required in this runtime", AddSessionResourceToolName)
			}

			resourceType := agenttypes.SessionResourceType(strings.TrimSpace(in.ResourceType))
			if !resourceType.Valid() {
				return AddSessionResourceOutput{}, fmt.Errorf("%s: invalid resource_type %q", AddSessionResourceToolName, in.ResourceType)
			}

			resourceID, err := parsePositiveID(in.ResourceID, "resource_id")
			if err != nil {
				return AddSessionResourceOutput{}, fmt.Errorf("%s: %w", AddSessionResourceToolName, err)
			}

			if linker == nil {
				return AddSessionResourceOutput{}, fmt.Errorf("%s: session resource service is not available in this runtime", AddSessionResourceToolName)
			}

			if err := linker.LinkFromContext(ctx, resourceType, resourceID); err != nil {
				return AddSessionResourceOutput{
					SessionID:    sessionID,
					ResourceType: string(resourceType),
					ResourceID:   resourceID,
					Error:        err.Error(),
				}, nil
			}

			return AddSessionResourceOutput{
				SessionID:    sessionID,
				ResourceType: string(resourceType),
				ResourceID:   resourceID,
				Message:      "resource added to session",
			}, nil
		},
	).WithPermission("write", "", "把资源添加到当前会话")
}
