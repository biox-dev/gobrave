package container

import (
	"context"
	"fmt"

	agentinterfaces "github.com/biox-dev/gobrave/internal/agent/types/interface"
)

// sessionContainerTemplateProvider 把会话服务适配为 terminal_exec 的
// 「会话默认容器模板」查询端口。
type sessionContainerTemplateProvider struct {
	sessions agentinterfaces.SessionService
}

// newSessionContainerTemplateProvider 构造会话默认容器模板查询端口。
func newSessionContainerTemplateProvider(sessions agentinterfaces.SessionService) *sessionContainerTemplateProvider {
	return &sessionContainerTemplateProvider{sessions: sessions}
}

// SessionContainerTemplateID 返回会话默认的容器模板 ID（terminal_exec 未显式指定时的回退值）。
func (p *sessionContainerTemplateProvider) SessionContainerTemplateID(ctx context.Context, sessionID int64) (int64, error) {
	if sessionID <= 0 {
		return 0, nil
	}
	if p == nil || p.sessions == nil {
		return 0, fmt.Errorf("session service is not configured")
	}
	sess, err := p.sessions.Get(ctx, sessionID)
	if err != nil {
		return 0, err
	}
	return sess.ContainerTemplateID, nil
}
