package service

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/biox-dev/gobrave/internal/agent/tool/builtin"
	. "github.com/biox-dev/gobrave/internal/agent/types"
)

// SubAgentTurnRunner 把内置 agent 工具的子任务落到「会话轮次」上执行。
//
// 子 Agent 与 /agent/chat 走完全相同的链路：ChatService.CreateTurn → StartTurn →
// AgentService 任务状态机。区别只在于新建会话带 ParentSessionID：
//   - 子会话写入 parent_session_id，可按父会话追溯（ListChildSessions）；
//   - 时间线落库、实时 WS 推送、任务状态机、权限 / 提问链路全部复用现有设计；
//   - 等待任务终态后从子会话消息里取最终 assistant 回答，作为工具结果返回给父 Agent。
//
// ChatService 采用延迟绑定：工具注册表 → ChatService → AgentService → Provider →
// 工具注册表存在构造环，因此容器先注入一个未绑定的 runner，待 ChatService 构造完成后
// 再调用 BindChatService。
type SubAgentTurnRunner struct {
	mu   sync.RWMutex
	chat *ChatService
}

// NewSubAgentTurnRunner 创建未绑定 ChatService 的子 Agent 轮次执行器。
func NewSubAgentTurnRunner() *SubAgentTurnRunner {
	return &SubAgentTurnRunner{}
}

// BindChatService 绑定 ChatService（由容器在 ChatService 构造完成后调用）。
func (r *SubAgentTurnRunner) BindChatService(chat *ChatService) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.chat = chat
	r.mu.Unlock()
}

func (r *SubAgentTurnRunner) chatService() *ChatService {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.chat
}

// RunSubAgent 实现 builtin.SubAgentRunner。
func (r *SubAgentTurnRunner) RunSubAgent(ctx context.Context, req builtin.SubAgentRunRequest) (builtin.SubAgentRunResult, error) {
	chat := r.chatService()
	if chat == nil {
		return builtin.SubAgentRunResult{}, fmt.Errorf("sub-agent runner: chat service is not configured")
	}
	return chat.runSubAgentTurn(ctx, req)
}

// runSubAgentTurn 以会话轮次执行一次子 Agent 任务并返回最终回答。
func (s *ChatService) runSubAgentTurn(ctx context.Context, in builtin.SubAgentRunRequest) (builtin.SubAgentRunResult, error) {
	if s == nil || s.agent == nil {
		return builtin.SubAgentRunResult{}, fmt.Errorf("sub-agent runner: agent service is not configured")
	}

	task, sess, err := s.CreateTurn(ctx, TurnInput{
		UserID:                 in.UserID,
		ProjectID:              in.ProjectID,
		ParentSessionID:        in.ParentSessionID,
		Title:                  in.Title,
		Message:                in.Prompt,
		Provider:               in.Provider,
		Model:                  in.Model,
		ReasoningEffort:        in.ReasoningEffort,
		ProfileID:              BuiltinSubAgentProfileID,
		WorkingDir:             in.WorkingDir,
		DisableTitleGeneration: true,
	})
	if err != nil {
		return builtin.SubAgentRunResult{}, fmt.Errorf("create sub-agent turn: %w", err)
	}
	if err := s.StartTurn(ctx, task.ID); err != nil {
		return builtin.SubAgentRunResult{SessionID: sess.ID, TaskID: task.ID}, fmt.Errorf("start sub-agent turn: %w", err)
	}

	// 等待任务进入终态：父任务被取消（工具 ctx 取消）时同步取消子任务，
	// 避免留下没有调用方等待的孤儿任务。
	finished, err := s.agent.WaitTask(ctx, task.ID)
	if err != nil {
		if ctx.Err() != nil {
			_ = s.agent.CancelTask(context.WithoutCancel(ctx), task.ID)
		}
		return builtin.SubAgentRunResult{SessionID: sess.ID, TaskID: task.ID}, err
	}

	// 任务终态后读取该任务落库的最终 assistant 回答（时间线由 TimelineRecorder 即时写入）。
	content, readErr := s.subAgentFinalContent(context.WithoutCancel(ctx), task.ID)
	if finished.Status != TaskCompleted {
		msg := strings.TrimSpace(finished.Error)
		if msg == "" {
			msg = fmt.Sprintf("sub-agent task %d ended with status %s", task.ID, finished.Status)
		}
		return builtin.SubAgentRunResult{SessionID: sess.ID, TaskID: task.ID}, fmt.Errorf("%s", msg)
	}
	if readErr != nil {
		return builtin.SubAgentRunResult{SessionID: sess.ID, TaskID: task.ID}, fmt.Errorf("read sub-agent response: %w", readErr)
	}
	if strings.TrimSpace(content) == "" {
		return builtin.SubAgentRunResult{SessionID: sess.ID, TaskID: task.ID}, fmt.Errorf("no response from agent")
	}
	return builtin.SubAgentRunResult{SessionID: sess.ID, TaskID: task.ID, Content: content}, nil
}

// subAgentFinalContent 返回某任务在子会话里落库的最后一条 assistant 文本回答。
func (s *ChatService) subAgentFinalContent(ctx context.Context, taskID int64) (string, error) {
	if s.messages == nil {
		return "", fmt.Errorf("message service is not configured")
	}
	msgs, err := s.messages.ListByTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	var content string
	for _, m := range msgs {
		if m.Role == RoleAssistant && m.Kind == KindAssistant && strings.TrimSpace(m.Content) != "" {
			content = m.Content
		}
	}
	return content, nil
}
