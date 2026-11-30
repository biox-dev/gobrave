package builtin

import (
	"context"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// sessionResourceUnlinker 查询 / 删除「会话 ↔ 资源」关联（由 SessionResourceService 实现）。
type sessionResourceUnlinker interface {
	Get(ctx context.Context, id int64) (*agenttypes.SessionResource, error)
	Unlink(ctx context.Context, id int64) error
}

// DeleteSessionResourceToolName 是「从当前会话删除资源关联」工具名。
const DeleteSessionResourceToolName = "delete_session_resource"

// DeleteSessionResourceInput 是 delete_session_resource 工具的入参。
//
// ID 是关联行主键（agent_session_resources.id，即 list_session_resources 返回的
// session_resource_id），不是资源本身的 ID；SessionID 是该关联所属的会话，需与当前会话一致。
type DeleteSessionResourceInput struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
}

// DeleteSessionResourceOutput 是 delete_session_resource 工具返回给模型的结果。
type DeleteSessionResourceOutput struct {
	ID        int64  `json:"id,string"`
	SessionID int64  `json:"session_id,string"`
	Message   string `json:"message,omitempty"`
	Error     string `json:"error,omitempty"`
}

// DeleteSessionResource 从当前会话的结果里移除一条资源关联。
//
// 行为：
//   - 解析 id 与 session_id（均为正整数），并要求 session_id 与执行事实里的当前会话一致；
//   - 读回关联行，校验其归属会话确实是 session_id（防止借助伪造 id 删除别的会话的关联）；
//   - 只删除关联行，不删除脚本 / 工作流 / 分析等资源本身；
//   - 关联不存在时按「已删除」幂等处理。
//
// 该工具会修改业务关联数据，因此声明 write 授权。
func DeleteSessionResource(svc sessionResourceUnlinker) tool.Tool {
	return tool.NewFunc(
		DeleteSessionResourceToolName,
		"Remove a resource link from the CURRENT session's results. Pass the link row id (agent_session_resources.id, i.e. the session_resource_id returned by list_session_resources) and the session_id it belongs to. The session_id must match the current session. This only removes the link; the underlying script / workflow / analysis resource itself is kept.",
		tool.Schema("删除会话资源关联的入参", map[string]any{
			"id":         tool.StringProperty("会话资源关联行 ID（即 list_session_resources 返回的 session_resource_id，正整数）。"),
			"session_id": tool.StringProperty("该关联所属的会话 ID（必填，需与当前会话一致）。"),
		}, "id", "session_id"),
		func(ctx context.Context, in DeleteSessionResourceInput) (DeleteSessionResourceOutput, error) {
			id, err := parsePositiveID(in.ID, "id")
			if err != nil {
				return DeleteSessionResourceOutput{}, fmt.Errorf("%s: %w", DeleteSessionResourceToolName, err)
			}
			sessionID, err := parsePositiveID(in.SessionID, "session_id")
			if err != nil {
				return DeleteSessionResourceOutput{}, fmt.Errorf("%s: %w", DeleteSessionResourceToolName, err)
			}

			ctxSessionID := tool.SessionIDFrom(ctx)
			if ctxSessionID <= 0 {
				return DeleteSessionResourceOutput{}, fmt.Errorf("%s: session_id is required in this runtime", DeleteSessionResourceToolName)
			}
			if sessionID != ctxSessionID {
				return DeleteSessionResourceOutput{}, fmt.Errorf("%s: session_id must match the current session", DeleteSessionResourceToolName)
			}

			if svc == nil {
				return DeleteSessionResourceOutput{}, fmt.Errorf("%s: session resource service is not available in this runtime", DeleteSessionResourceToolName)
			}

			row, err := svc.Get(ctx, id)
			if err != nil {
				return DeleteSessionResourceOutput{ID: id, SessionID: sessionID, Error: err.Error()}, nil
			}
			if row == nil {
				// 关联已不存在，视为已删除（幂等）。
				return DeleteSessionResourceOutput{ID: id, SessionID: sessionID, Message: "session resource already removed"}, nil
			}
			if row.SessionID != sessionID {
				return DeleteSessionResourceOutput{
					ID:        id,
					SessionID: sessionID,
					Error:     fmt.Sprintf("session resource %d does not belong to session %d", id, sessionID),
				}, nil
			}

			if err := svc.Unlink(ctx, id); err != nil {
				return DeleteSessionResourceOutput{ID: id, SessionID: sessionID, Error: err.Error()}, nil
			}
			return DeleteSessionResourceOutput{ID: id, SessionID: sessionID, Message: "session resource removed"}, nil
		},
	).WithPermission("write", "", "从当前会话删除资源关联")
}
