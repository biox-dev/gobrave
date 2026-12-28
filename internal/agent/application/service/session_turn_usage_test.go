package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	agentrepository "github.com/biox-dev/gobrave/internal/agent/application/repository"
	agentservice "github.com/biox-dev/gobrave/internal/agent/application/service"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// TestGetSessionIncludesTaskUsages 校验会话详情按本页消息的 task_id 批量回填
// 每轮用量（key 为任务 ID 的字符串），前端据此在轮末展示 Turn usage。
func TestGetSessionIncludesTaskUsages(t *testing.T) {
	ctx := context.Background()
	chat, svc, sess, _, messages := newTurnTestChat(t)
	tasks := agentrepository.NewGormTaskRepository(turnTestDB(t, svc))

	task := seedTurnTask(t, svc, sess.ID)
	// 未记录用量的轮次：不出现在 task_usages 里。
	createTurnMessages(t, messages, sess.ID, task.ID)
	detail, err := chat.GetSession(ctx, sess.ID, agentservice.SessionMessageQuery{})
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if len(detail.TaskUsages) != 0 {
		t.Fatalf("TaskUsages = %+v, want empty", detail.TaskUsages)
	}

	// 写入用量与起止时间：详情带出 provider / model / token / 耗时快照。
	started := time.Now().Add(-2 * time.Second)
	finished := started.Add(1500 * time.Millisecond)
	task.Provider = agenttypes.ProviderCustom
	task.Model = "deepseek-flash"
	task.StartedAt = &started
	task.FinishedAt = &finished
	task.Status = agenttypes.TaskCompleted
	task.AddUsage(agenttypes.Usage{
		InputTokens:         800,
		OutputTokens:        200,
		CacheReadTokens:     100,
		CacheCreationTokens: 50,
	})
	if err := tasks.Update(ctx, task); err != nil {
		t.Fatalf("update task: %v", err)
	}

	detail, err = chat.GetSession(ctx, sess.ID, agentservice.SessionMessageQuery{})
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	usage := detail.TaskUsages[fmt.Sprintf("%d", task.ID)]
	if usage == nil {
		t.Fatalf("TaskUsages = %+v, want entry for task %d", detail.TaskUsages, task.ID)
	}
	if usage.Provider != agenttypes.ProviderCustom || usage.Model != "deepseek-flash" {
		t.Fatalf("provider/model = %q/%q", usage.Provider, usage.Model)
	}
	if usage.InputTokens != 800 || usage.OutputTokens != 200 ||
		usage.CacheReadTokens != 100 || usage.CacheCreationTokens != 50 {
		t.Fatalf("usage = %+v, want 800/200/100/50", usage)
	}
	if usage.DurationMs != 1500 {
		t.Fatalf("DurationMs = %d, want 1500", usage.DurationMs)
	}
}

// TestTaskAddUsageAccumulates 校验多轮模型调用的用量累加，以及零用量不写入。
func TestTaskAddUsageAccumulates(t *testing.T) {
	task := &agenttypes.Task{}
	task.AddUsage(agenttypes.Usage{})
	if task.Usage != nil {
		t.Fatalf("Usage = %+v, want nil for zero usage", task.Usage)
	}
	task.AddUsage(agenttypes.Usage{InputTokens: 100, OutputTokens: 20})
	task.AddUsage(agenttypes.Usage{InputTokens: 50, OutputTokens: 10, CacheReadTokens: 30})
	if task.Usage == nil {
		t.Fatalf("Usage = nil, want accumulated usage")
	}
	if task.Usage.InputTokens != 150 || task.Usage.OutputTokens != 30 || task.Usage.CacheReadTokens != 30 {
		t.Fatalf("Usage = %+v, want 150/30/30", task.Usage)
	}
}
