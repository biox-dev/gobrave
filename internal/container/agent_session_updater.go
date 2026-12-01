package container

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	agentinterfaces "github.com/biox-dev/gobrave/internal/agent/types/interface"
	"github.com/biox-dev/gobrave/internal/logger"
)

// sessionUpdater 把会话服务的写能力适配为 update_session 工具端口。
//
// 只更新当前执行会话（sessionID 来自执行事实），并按 userID 做归属校验：
// 会话属于某个用户，工具不接收模型指定的任意 session_id，避免越权改名 / 改资源。
//
// Title / Resources 为 nil 表示该字段不更新：只改标题时不会清空 resources，
// 只改 resources 时也不会覆盖标题。
type sessionUpdater struct {
	sessions  agentinterfaces.SessionService
	uiActions runtimecontext.UIActionPusher
}

func newSessionUpdater(sessions agentinterfaces.SessionService, uiActions runtimecontext.UIActionPusher) *sessionUpdater {
	return &sessionUpdater{sessions: sessions, uiActions: uiActions}
}

func (u *sessionUpdater) UpdateSession(ctx context.Context, sessionID, userID int64, params runtimecontext.SessionUpdateParams) (runtimecontext.SessionUpdateResult, error) {
	if sessionID <= 0 {
		return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: session_id is required")
	}
	if params.Title == nil && params.Resources == nil {
		return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: at least one of title / resources is required")
	}
	if u.sessions == nil {
		return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: session service is not configured")
	}

	sess, err := u.sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, agenttypes.ErrSessionNotFound) {
			return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: session %d not found", sessionID)
		}
		return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: failed to load session: %w", err)
	}
	if userID > 0 && sess.UserID > 0 && sess.UserID != userID {
		return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: session %d does not belong to the current user", sessionID)
	}

	result := runtimecontext.SessionUpdateResult{SessionID: sessionID}
	if params.Title != nil {
		updated, err := u.sessions.UpdateTitle(ctx, sessionID, *params.Title)
		if err != nil {
			return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: failed to update title: %w", err)
		}
		result.TitleUpdated = true
		result.Title = updated.Title
		u.pushTitleUpdated(ctx, updated)
	}
	if params.Resources != nil {
		resources := make([]agenttypes.SessionResourceType, 0, len(*params.Resources))
		for _, resourceType := range *params.Resources {
			resources = append(resources, agenttypes.SessionResourceType(resourceType))
		}
		updated, err := u.sessions.UpdateResources(ctx, sessionID, resources)
		if err != nil {
			return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: failed to update resources: %w", err)
		}
		result.ResourcesUpdated = true
		result.Resources = make([]string, 0, len(updated.Resources))
		for _, resourceType := range updated.Resources {
			result.Resources = append(result.Resources, string(resourceType))
		}
	}
	return result, nil
}

// pushTitleUpdated 通知该用户的在线前端刷新会话标题。
//
// 事件口径与异步标题生成（ChatService.scheduleSessionTitle）保持一致：
// 会话列表组件监听 agent-session 频道的 sessionTitleUpdated 方法；
// session_id 必须是字符串（雪花 ID 超出 JS 安全整数范围）。
// 推送是尽力而为：失败只记日志，不影响改名结果。
func (u *sessionUpdater) pushTitleUpdated(ctx context.Context, sess agenttypes.Session) {
	if u.uiActions == nil || sess.UserID <= 0 {
		return
	}
	if err := u.uiActions.PushUIAction(ctx, sess.UserID, "component.invoke", map[string]any{
		"category": "agent-session",
		"id":       "*",
		"method":   "sessionTitleUpdated",
		"args": map[string]any{
			"session_id": strconv.FormatInt(sess.ID, 10),
			"title":      sess.Title,
		},
	}); err != nil {
		logger.Warnf(ctx, "[Agent] push session title event failed (session=%d): %v", sess.ID, err)
	}
}
