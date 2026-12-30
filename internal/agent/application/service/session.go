package service

import (
	"context"
	"fmt"
	"strconv"
	"time"

	. "github.com/biox-dev/gobrave/internal/agent/types"
	. "github.com/biox-dev/gobrave/internal/agent/types/interface"
	"github.com/biox-dev/gobrave/internal/realtime"
	"gorm.io/gorm"
)

// SessionService 提供会话的增删改查实现。
type sessionService struct {
	store SessionStore
	hub   *realtime.Hub
}

// NewSessionService 创建会话服务。hub 可为 nil（不推送实时事件）。
func NewSessionService(store SessionStore, hubs ...*realtime.Hub) SessionService {
	var hub *realtime.Hub
	if len(hubs) > 0 {
		hub = hubs[0]
	}
	return &sessionService{store: store, hub: hub}
}

func (s *sessionService) Create(ctx context.Context, params SessionCreateParams) (Session, error) {
	// 与 GORM NowFunc / 数据库连接时区一致，统一写 UTC，避免 created_at 与
	// updated_at 出现不同时区后缀（+08:00 vs Z）。
	now := time.Now().UTC()
	session := &Session{
		ID:              params.ID,
		ProjectID:       params.ProjectID,
		ParentSessionID: params.ParentSessionID,
		Title:           params.Title,
		UserID:          params.UserID,
		Provider:        params.Provider,
		Model:           params.Model,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if err := s.store.Create(ctx, session); err != nil {
		return Session{}, err
	}
	return *session, nil
}

func (s *sessionService) CreateTaskSession(ctx context.Context, toolCallID, parentSessionID int64, title string) (Session, error) {
	return s.Create(ctx, SessionCreateParams{
		ID:              toolCallID,
		ParentSessionID: parentSessionID,
		Title:           title,
	})
}

// CreateChildSession 创建 ParentSessionID 指向父会话的子会话。
func (s *sessionService) CreateChildSession(ctx context.Context, params SessionChildParams) (Session, error) {
	if params.ParentSessionID <= 0 {
		return Session{}, fmt.Errorf("%w: %d", ErrInvalidParentSession, params.ParentSessionID)
	}
	return s.Create(ctx, SessionCreateParams{
		ProjectID:       params.ProjectID,
		ParentSessionID: params.ParentSessionID,
		Title:           params.Title,
		UserID:          params.UserID,
		Provider:        params.Provider,
		Model:           params.Model,
	})
}

// Fork 把源会话的历史复制到一个新会话（真 fork：分支独立，可并行继续对话）。
func (s *sessionService) Fork(ctx context.Context, params SessionForkParams) (Session, error) {
	if params.SourceSessionID <= 0 {
		return Session{}, ErrSessionNotFound
	}
	forked, err := s.store.Fork(ctx, params)
	if err != nil {
		return Session{}, err
	}
	return *forked, nil
}

// ForkWithMessages 把源会话的消息经 create 映射后写入新会话（同一事务）。
func (s *sessionService) ForkWithMessages(ctx context.Context, params SessionForkParams, create func(tx *gorm.DB, forked *Session) error) (Session, error) {
	if params.SourceSessionID <= 0 {
		return Session{}, ErrSessionNotFound
	}
	forked, err := s.store.ForkWithMessages(ctx, params, create)
	if err != nil {
		return Session{}, err
	}
	return *forked, nil
}

func (s *sessionService) CreateTitleSession(ctx context.Context, parentSessionID int64) (Session, error) {
	return s.Create(ctx, SessionCreateParams{
		ParentSessionID: parentSessionID,
		Title:           TitleSessionTitle,
	})
}

func (s *sessionService) Get(ctx context.Context, id int64) (Session, error) {
	session, err := s.store.Get(ctx, id)
	if err != nil {
		return Session{}, err
	}
	return *session, nil
}

func (s *sessionService) List(ctx context.Context, params SessionListParams) ([]Session, int64, error) {
	rows, total, err := s.store.List(ctx, params)
	if err != nil {
		return nil, 0, err
	}
	out := make([]Session, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	return out, total, nil
}

// ListByParent 返回父会话的全部子会话（按创建时间升序）。
//
// 供会话详情回填「子 Agent」列表：子会话不在会话列表中展示，只能按父会话追溯。
func (s *sessionService) ListByParent(ctx context.Context, parentSessionID int64) ([]Session, error) {
	rows, err := s.store.ListByParent(ctx, parentSessionID)
	if err != nil {
		return nil, err
	}
	out := make([]Session, 0, len(rows))
	for _, row := range rows {
		out = append(out, *row)
	}
	return out, nil
}

func (s *sessionService) Save(ctx context.Context, session Session) (Session, error) {
	session.UpdatedAt = time.Now().UTC()
	if err := s.store.Update(ctx, &session); err != nil {
		return Session{}, err
	}
	return session, nil
}

// AddResourceType 把资源类型追加到会话的 resources 列表（已存在则只更新库，仍推送通知）。
func (s *sessionService) AddResourceType(ctx context.Context, id int64, resourceType SessionResourceType) error {
	if _, err := s.store.AddResourceType(ctx, id, resourceType); err != nil {
		return err
	}
	// 无论资源类型是否首次出现都推送刷新通知：首次出现让结果面板新增分区；
	// 已存在时也要让分区内的列表补上新条目（如每次创建子 Agent 都要让
	// 「子 Agent」列表实时新增）。通知只是轻量提示（前端重拉一次会话本体），
	// 重复推送无副作用。
	s.notifyResourceType(ctx, id, resourceType)
	return nil
}

// notifyResourceType 推送 component.invoke(agent-session-resource)，让前端刷新会话结果面板。
func (s *sessionService) notifyResourceType(ctx context.Context, id int64, resourceType SessionResourceType) {
	if s == nil || s.hub == nil || id <= 0 {
		return
	}
	session, err := s.store.Get(ctx, id)
	if err != nil || session == nil || session.UserID <= 0 {
		return
	}
	sessionKey := strconv.FormatInt(id, 10)
	_ = s.hub.PushMessage(session.UserID, map[string]any{
		"action": "component.invoke",
		"payload": map[string]any{
			"category": "agent-session-resource",
			"id":       sessionKey,
			"method":   "sessionResourcesChanged",
			"args": map[string]any{
				"session_id":    sessionKey,
				"resource_type": string(resourceType),
			},
		},
	})
}

func (s *sessionService) UpdateTitleIfUnchanged(ctx context.Context, id int64, priorTitle, title string) (bool, error) {
	return s.store.UpdateTitleIfUnchanged(ctx, id, priorTitle, title)
}

func (s *sessionService) UpdateTitle(ctx context.Context, id int64, title string) (Session, error) {
	// 先读取，既确认会话存在，也让调用方拿到更新后的完整会话（含 ProjectID / UserID）。
	session, err := s.store.Get(ctx, id)
	if err != nil {
		return Session{}, err
	}
	now := time.Now().UTC()
	if err := s.store.UpdateTitle(ctx, id, title); err != nil {
		return Session{}, err
	}
	session.Title = title
	session.UpdatedAt = now
	return *session, nil
}

// UpdateResources 整体替换会话的 resources 类型列表（清洗 + 去重后写库）。
func (s *sessionService) UpdateResources(ctx context.Context, id int64, resources []SessionResourceType) (Session, error) {
	session, err := s.store.Get(ctx, id)
	if err != nil {
		return Session{}, err
	}
	normalized, err := NormalizeSessionResources(resources)
	if err != nil {
		return Session{}, err
	}
	if err := s.store.UpdateResources(ctx, id, normalized); err != nil {
		return Session{}, err
	}
	session.Resources = normalized
	s.notifyResourcesChanged(ctx, *session)
	return *session, nil
}

// UpdateContainerTemplateID 更新会话默认容器模板（只写 container_template_id 一列）。
//
// 会话后续的 exec 调用会读取该模板启动 / 复用终端容器，因此「切换容器」即先改这里、
// 再调用 exec。
func (s *sessionService) UpdateContainerTemplateID(ctx context.Context, id int64, containerTemplateID int64) (Session, error) {
	if containerTemplateID <= 0 {
		return Session{}, fmt.Errorf("container_template_id is required")
	}
	session, err := s.store.Get(ctx, id)
	if err != nil {
		return Session{}, err
	}
	if err := s.store.UpdateContainerTemplateID(ctx, id, containerTemplateID); err != nil {
		return Session{}, err
	}
	session.ContainerTemplateID = containerTemplateID
	return *session, nil
}

// notifyResourcesChanged 推送 component.invoke(agent-session-resource)，让前端刷新会话结果面板。
func (s *sessionService) notifyResourcesChanged(ctx context.Context, session Session) {
	if s == nil || s.hub == nil || session.ID <= 0 || session.UserID <= 0 {
		return
	}
	sessionKey := strconv.FormatInt(session.ID, 10)
	_ = s.hub.PushMessage(session.UserID, map[string]any{
		"action": "component.invoke",
		"payload": map[string]any{
			"category": "agent-session-resource",
			"id":       sessionKey,
			"method":   "sessionResourcesChanged",
			"args": map[string]any{
				"session_id": sessionKey,
				"resources":  session.Resources,
			},
		},
	})
}

func (s *sessionService) Delete(ctx context.Context, id int64) error {
	return s.store.Delete(ctx, id)
}
