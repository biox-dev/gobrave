package service_test

import (
	"context"
	"testing"
	"time"

	agentrepository "github.com/biox-dev/gobrave/internal/agent/application/repository"
	agentservice "github.com/biox-dev/gobrave/internal/agent/application/service"
	"github.com/biox-dev/gobrave/internal/agent/tool/builtin"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	"github.com/biox-dev/gobrave/internal/config"
)

// TestSubAgentTurnRunnerRunsChildSessionTurn 验证子 Agent 复用会话轮次链路：
// 创建带 ParentSessionID 的子会话、跑完一轮任务并返回最终 assistant 回答。
func TestSubAgentTurnRunnerRunsChildSessionTurn(t *testing.T) {
	svc, db := newTestServiceWithDB(t)
	sessions := agentservice.NewSessionService(agentrepository.NewGormSessionStore(db, &config.Config{
		Storage: &config.StorageConfig{BaseDir: t.TempDir()},
	}))
	messages := agentservice.NewMessageService(agentrepository.NewGormMessageStore(db))
	chat := agentservice.NewChatService(svc, sessions, messages, nil, nil)
	runner := agentservice.NewSubAgentTurnRunner()
	runner.BindChatService(chat)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	parent, err := sessions.Create(ctx, agenttypes.SessionCreateParams{UserID: 1, ProjectID: 1, Title: "parent"})
	if err != nil {
		t.Fatalf("create parent session: %v", err)
	}

	res, err := runner.RunSubAgent(ctx, builtin.SubAgentRunRequest{
		UserID:          1,
		ProjectID:       1,
		ParentSessionID: parent.ID,
		WorkingDir:      t.TempDir(),
		Title:           "child task",
		Prompt:          "hello",
		Provider:        agenttypes.ProviderMock,
		Model:           "test-model",
	})
	if err != nil {
		t.Fatalf("RunSubAgent: %v", err)
	}
	if want := "[mock:test-model] hello"; res.Content != want {
		t.Fatalf("content = %q, want %q", res.Content, want)
	}
	if res.SessionID == 0 || res.SessionID == parent.ID {
		t.Fatalf("child session id = %d, want new session", res.SessionID)
	}
	if res.TaskID == 0 {
		t.Fatalf("child task id = 0")
	}

	child, err := sessions.Get(ctx, res.SessionID)
	if err != nil {
		t.Fatalf("get child session: %v", err)
	}
	if child.ParentSessionID != parent.ID {
		t.Fatalf("child parent = %d, want %d", child.ParentSessionID, parent.ID)
	}
	if child.Title != "child task" {
		t.Fatalf("child title = %q, want child task", child.Title)
	}
	if child.ProjectID != parent.ProjectID {
		t.Fatalf("child project = %d, want %d", child.ProjectID, parent.ProjectID)
	}

	// 父会话资源类型应追加 agent（会话结果面板据此展示子 Agent 分区）。
	reloadedParent, err := sessions.Get(ctx, parent.ID)
	if err != nil {
		t.Fatalf("reload parent: %v", err)
	}
	hasAgentResource := false
	for _, r := range reloadedParent.Resources {
		if r == agenttypes.SessionResourceTypeAgent {
			hasAgentResource = true
			break
		}
	}
	if !hasAgentResource {
		t.Fatalf("parent resources = %v, want %s", reloadedParent.Resources, agenttypes.SessionResourceTypeAgent)
	}

	// 子任务使用内置子 Agent Profile（只读工具 + 精简提示词）。
	task, err := svc.GetTask(ctx, res.TaskID)
	if err != nil {
		t.Fatalf("get child task: %v", err)
	}
	if task.Status != agenttypes.TaskCompleted {
		t.Fatalf("task status = %s, want completed", task.Status)
	}
	if task.SessionID != res.SessionID {
		t.Fatalf("task session = %d, want %d", task.SessionID, res.SessionID)
	}
	if task.ResolvedProfileID != agenttypes.BuiltinSubAgentProfileID {
		t.Fatalf("resolved profile = %d, want %d", task.ResolvedProfileID, agenttypes.BuiltinSubAgentProfileID)
	}

	// 子会话应落库 user 消息与 assistant 最终回答（时间线由既有 TimelineRecorder 写入）。
	msgs, err := messages.ListByTask(ctx, res.TaskID)
	if err != nil {
		t.Fatalf("list task messages: %v", err)
	}
	var hasUser, hasAssistant bool
	for _, m := range msgs {
		if m.Role == agenttypes.RoleUser && m.Content == "hello" {
			hasUser = true
		}
		if m.Role == agenttypes.RoleAssistant && m.Kind == agenttypes.KindAssistant && m.Content == res.Content {
			hasAssistant = true
		}
	}
	if !hasUser || !hasAssistant {
		t.Fatalf("child messages missing user/assistant: hasUser=%v hasAssistant=%v msgs=%+v", hasUser, hasAssistant, msgs)
	}
}
