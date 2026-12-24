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

// containerTemplateLookup 校验会话要切换到的容器模板是否确实存在。
//
// 与 builtin / container 模板查询共用同一个只读能力（projectResourceBrowser），
// 未配置时仅校验 ID > 0，由真实创建容器时兜底报错。
type containerTemplateLookup interface {
	GetContainerTemplateByID(ctx context.Context, containerTemplateID int64) (runtimecontext.ContainerTemplateDetail, error)
}

// sessionUpdater 把会话服务的写能力适配为 update_session 工具端口。
//
// 只更新当前执行会话（sessionID 来自执行事实），并按 userID 做归属校验：
// 会话属于某个用户，工具不接收模型指定的任意 session_id，避免越权改名 / 改资源。
//
// Title / Resources / ContainerTemplateID 为 nil 表示该字段不更新：只改标题时不会清空 resources，
// 只改 resources 时也不会覆盖标题。
type sessionUpdater struct {
	sessions  agentinterfaces.SessionService
	uiActions runtimecontext.UIActionPusher
	templates containerTemplateLookup
}

func newSessionUpdater(sessions agentinterfaces.SessionService, uiActions runtimecontext.UIActionPusher, templates ...containerTemplateLookup) *sessionUpdater {
	var lookup containerTemplateLookup
	if len(templates) > 0 {
		lookup = templates[0]
	}
	return &sessionUpdater{sessions: sessions, uiActions: uiActions, templates: lookup}
}

func (u *sessionUpdater) UpdateSession(ctx context.Context, sessionID, userID int64, params runtimecontext.SessionUpdateParams) (runtimecontext.SessionUpdateResult, error) {
	if sessionID <= 0 {
		return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: session_id is required")
	}
	if params.Title == nil && params.Resources == nil && params.ContainerTemplateID == nil {
		return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: at least one of title / resources / container_template_id is required")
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
	if params.ContainerTemplateID != nil {
		containerTemplateID := *params.ContainerTemplateID
		if containerTemplateID <= 0 {
			return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: container_template_id must be greater than 0")
		}
		if u.templates != nil {
			if _, err := u.templates.GetContainerTemplateByID(ctx, containerTemplateID); err != nil {
				return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: container template %d not found: %w", containerTemplateID, err)
			}
		}
		updated, err := u.sessions.UpdateContainerTemplateID(ctx, sessionID, containerTemplateID)
		if err != nil {
			return runtimecontext.SessionUpdateResult{}, fmt.Errorf("update_session: failed to update container template: %w", err)
		}
		result.ContainerTemplateUpdated = true
		result.ContainerTemplateID = updated.ContainerTemplateID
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
