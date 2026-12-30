package service

import (
	"context"
	"strings"

	"github.com/biox-dev/gobrave/internal/agent/tool/builtin"
	. "github.com/biox-dev/gobrave/internal/agent/types"
	. "github.com/biox-dev/gobrave/internal/agent/types/interface"
)

// subAgentSessionStore 把子 Agent 的会话与消息写入 agent_sessions / agent_messages。
//
// 它是 builtin.SubAgentSessionStore 的数据库实现（由 container 装配进
// builtin.Deps.SubAgentSessions，见 builtin/agent.go）：
//   - 子会话的 ParentSessionID 指向父会话，便于按父会话追溯；
//   - 消息 kind 与 ChatService 对父会话的投影规则保持一致
//     （reasoning / tool_call / tool_result / assistant）。
type subAgentSessionStore struct {
	sessions SessionService
	messages MessageService
}

// NewSubAgentSessionStore 构建子 Agent 持久化适配器（builtin.SubAgentSessionStore 实现）；
// 任一服务缺失时返回 nil。
//
// SessionStore 是子 Agent 的必需依赖（子 Agent 始终要落一个完整会话），
// 因此返回 nil 会让子 Agent 执行失败，而不是静默降级为无会话运行。
func NewSubAgentSessionStore(sessions SessionService, messages MessageService) builtin.SubAgentSessionStore {
	if sessions == nil || messages == nil {
		return nil
	}
	return subAgentSessionStore{sessions: sessions, messages: messages}
}

// CreateChildSession 实现 builtin.SubAgentSessionStore。
func (s subAgentSessionStore) CreateChildSession(ctx context.Context, info builtin.SubAgentSessionInfo) (int64, error) {
	sess, err := s.sessions.CreateChildSession(ctx, SessionChildParams{
		ProjectID:       info.ProjectID,
		ParentSessionID: info.ParentSessionID,
		Title:           info.Title,
		UserID:          info.UserID,
		Provider:        info.Provider,
		Model:           info.Model,
	})
	if err != nil {
		return 0, err
	}
	// 把「子 Agent」追加进父会话的资源类型列表（Session.Resources）：
	// 会话结果面板据此展示「子 Agent」分区；每次创建都会触发一次资源刷新通知，
	// 已挂载的子 Agent 列表能实时补上新条目。记录失败不影响子 Agent 本身的执行。
	if info.ParentSessionID > 0 {
		_ = s.sessions.AddResourceType(ctx, info.ParentSessionID, SessionResourceTypeAgent)
	}
	return sess.ID, nil
}

// CreateSession 实现 builtin.SubAgentSessionStore：无父会话时创建独立会话。
func (s subAgentSessionStore) CreateSession(ctx context.Context, info builtin.SubAgentSessionInfo) (int64, error) {
	sess, err := s.sessions.Create(ctx, SessionCreateParams{
		ProjectID: info.ProjectID,
		Title:     info.Title,
		UserID:    info.UserID,
		Provider:  info.Provider,
		Model:     info.Model,
	})
	if err != nil {
		return 0, err
	}
	return sess.ID, nil
}

// AppendUserMessage 实现 builtin.SubAgentSessionStore。
func (s subAgentSessionStore) AppendUserMessage(ctx context.Context, sessionID, ownerID int64, content string) error {
	return s.append(ctx, sessionID, ownerID, RoleUser, KindUser, content, nil)
}

// AppendEvent 实现 builtin.SubAgentSessionStore：复用父会话同一条投影规则。
func (s subAgentSessionStore) AppendEvent(ctx context.Context, sessionID, ownerID int64, event StreamEvent) error {
	params, ok := ProjectTimelineEvent(sessionID, 0, ownerID, event)
	if !ok {
		return nil
	}
	_, err := s.messages.Create(ctx, params)
	return err
}

// AppendFinalMessage 实现 builtin.SubAgentSessionStore。
func (s subAgentSessionStore) AppendFinalMessage(ctx context.Context, sessionID, ownerID int64, content string) error {
	if content = strings.TrimSpace(content); content == "" {
		return nil
	}
	return s.append(ctx, sessionID, ownerID, RoleAssistant, KindAssistant, content, nil)
}

func (s subAgentSessionStore) append(ctx context.Context, sessionID, ownerID int64, role, kind, content string, data any) error {
	_, err := s.messages.Create(ctx, MessageCreateParams{
		SessionID: sessionID,
		Role:      role,
		Kind:      kind,
		UserID:    ownerID,
		Content:   content,
		Data:      data,
	})
	return err
}
