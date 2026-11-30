package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// sessionResourceLister 是会话资源列表能力的窄端口。
type sessionResourceLister interface {
	ListBySession(ctx context.Context, sessionID int64) ([]agenttypes.SessionResource, error)
}

// ListSessionResourcesToolName 是「列出当前会话产出的资源」工具名。
const ListSessionResourcesToolName = "list_session_resources"

// SessionResourceListOutput 是 list_session_resources 返回给模型的结果。
type SessionResourceListOutput struct {
	SessionID int64                  `json:"session_id,string"`
	Resources []SessionResourceBrief `json:"resources"`
	Error     string                 `json:"error,omitempty"`
}

// SessionResourceBrief 是会话资源的一条只读摘要。
//
// ID 是关联行主键（agent_session_resources.id），删除该关联时作为 delete_session_resource 的 id 传入。
type SessionResourceBrief struct {
	ID           int64  `json:"session_resource_id,string"`
	ResourceType string `json:"resource_type"`
	ResourceID   int64  `json:"resource_id,string"`
}

// ListSessionResources 列当前会话产出的资源（脚本 / 工作流 / 分析节点 / 分析运行 / 报告 / 计划）。
//
// agent 用它确认本会话产出了哪些资源，再用资源 ID 逐个读取详情后撰写报告；
// 它也是「当前会话有哪些计划」的唯一入口：取 resource_type=plan 的 resource_id
// 作为 plan_id 传给 get_plan（list_plans 不注册，避免绕过会话范围）。
func ListSessionResources(svc sessionResourceLister) tool.Tool {
	return tool.NewFunc(
		ListSessionResourcesToolName,
		"List resources produced by the CURRENT session (script / workflow / analysis_node / analysis / project_report / plan) with their IDs. Use the returned IDs to read each resource with its own tool when you need the actual results. Plans of the current session are listed here too: use the resource_id of resource_type=plan as plan_id for get_plan. To remove a resource from this session, pass its session_resource_id (and the session_id) to delete_session_resource.",
		tool.Schema("列出当前会话资源的入参", map[string]any{}),
		func(ctx context.Context, _ struct{}) (SessionResourceListOutput, error) {
			sessionID := tool.SessionIDFrom(ctx)
			if sessionID <= 0 {
				return SessionResourceListOutput{}, fmt.Errorf("%s: session_id is required in this runtime", ListSessionResourcesToolName)
			}
			if svc == nil {
				return SessionResourceListOutput{}, fmt.Errorf("%s: session resource service is not available", ListSessionResourcesToolName)
			}
			rows, err := svc.ListBySession(ctx, sessionID)
			if err != nil {
				return SessionResourceListOutput{SessionID: sessionID, Error: err.Error()}, nil
			}
			out := make([]SessionResourceBrief, 0, len(rows))
			for _, row := range rows {
				out = append(out, SessionResourceBrief{
					ID:           row.ID,
					ResourceType: string(row.ResourceType),
					ResourceID:   row.ResourceID,
				})
			}
			return SessionResourceListOutput{SessionID: sessionID, Resources: out}, nil
		},
	).WithPermission("read", "", "列出当前会话产出的资源")
}
