package builtin

import (
	"context"

	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// sessionResourceTypeRecorder 把资源类型追加到当前会话的 resources 列表。
//
// 由 SessionService 实现；工具只依赖这一个方法，避免把整张会话表暴露给工具层。
type sessionResourceTypeRecorder interface {
	AddResourceType(ctx context.Context, id int64, resourceType agenttypes.SessionResourceType) error
}

// firstRecorder 返回调用方注入的第一个 recorder（可选参数便于测试不传）。
func firstRecorder(recorders []sessionResourceTypeRecorder) sessionResourceTypeRecorder {
	if len(recorders) == 0 {
		return nil
	}
	return recorders[0]
}

// recordSessionResourceType 把资源类型加入当前会话的 Resources（best-effort）。
//
// 只有 Agent 会话内执行（ctx 带 session_id）才会写入；失败不影响资源创建结果。
func recordSessionResourceType(ctx context.Context, recorder sessionResourceTypeRecorder, resourceType agenttypes.SessionResourceType) {
	if recorder == nil {
		return
	}
	sessionID := tool.SessionIDFrom(ctx)
	if sessionID <= 0 {
		return
	}
	_ = recorder.AddResourceType(ctx, sessionID, resourceType)
}
