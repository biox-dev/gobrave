package container

import (
	"context"
	"errors"
	"fmt"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	agentinterfaces "github.com/biox-dev/gobrave/internal/agent/types/interface"
)

// sessionReader 把会话服务的读能力适配为 get_session 工具端口。
//
// 只读取当前执行会话（sessionID 来自执行事实），并按 userID 做归属校验（与
// sessionUpdater 相同的纵深防御）：会话属于某个用户，工具不接收模型指定的任意
// session_id，避免越权读取别的会话的标题 / 资源 / 容器模板。
//
// ContainerTemplateName 按 ContainerTemplateID 实时回填（与 ChatService.GetSession
// 的会话详情口径一致）；模板已删除或查询失败时为空串，不阻塞返回。
type sessionReader struct {
	sessions  agentinterfaces.SessionService
	templates containerTemplateLookup
}

func newSessionReader(sessions agentinterfaces.SessionService, templates containerTemplateLookup) *sessionReader {
	return &sessionReader{sessions: sessions, templates: templates}
}

func (r *sessionReader) GetSession(ctx context.Context, sessionID, userID int64) (runtimecontext.SessionSnapshot, error) {
	if sessionID <= 0 {
		return runtimecontext.SessionSnapshot{}, fmt.Errorf("get_session: session_id is required")
	}
	if r.sessions == nil {
		return runtimecontext.SessionSnapshot{}, fmt.Errorf("get_session: session service is not configured")
	}

	sess, err := r.sessions.Get(ctx, sessionID)
	if err != nil {
		if errors.Is(err, agenttypes.ErrSessionNotFound) {
			return runtimecontext.SessionSnapshot{}, fmt.Errorf("get_session: session %d not found", sessionID)
		}
		return runtimecontext.SessionSnapshot{}, fmt.Errorf("get_session: failed to load session: %w", err)
	}
	if userID > 0 && sess.UserID > 0 && sess.UserID != userID {
		return runtimecontext.SessionSnapshot{}, fmt.Errorf("get_session: session %d does not belong to the current user", sessionID)
	}

	snapshot := runtimecontext.SessionSnapshot{
		SessionID:           sess.ID,
		Title:               sess.Title,
		ContainerTemplateID: sess.ContainerTemplateID,
	}
	if len(sess.Resources) > 0 {
		snapshot.Resources = make([]string, 0, len(sess.Resources))
		for _, resourceType := range sess.Resources {
			snapshot.Resources = append(snapshot.Resources, string(resourceType))
		}
	}
	if sess.ContainerTemplateID > 0 && r.templates != nil {
		snapshot.ContainerTemplateName = r.containerTemplateName(ctx, sess.ContainerTemplateID)
	}
	return snapshot, nil
}

// containerTemplateName 查询模板展示名；查询失败（模板已删除等）返回空串，不阻塞读取。
func (r *sessionReader) containerTemplateName(ctx context.Context, containerTemplateID int64) string {
	detail, err := r.templates.GetContainerTemplateByID(ctx, containerTemplateID)
	if err != nil {
		return ""
	}
	return detail.Name
}
