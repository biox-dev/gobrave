package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// fakeSubAgentRunner 记录子 Agent 轮次请求并按测试配置返回结果。
type fakeSubAgentRunner struct {
	mu       sync.Mutex
	requests []SubAgentRunRequest
	handler  func(ctx context.Context, req SubAgentRunRequest) (SubAgentRunResult, error)
}

func (r *fakeSubAgentRunner) RunSubAgent(ctx context.Context, req SubAgentRunRequest) (SubAgentRunResult, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	handler := r.handler
	r.mu.Unlock()
	if handler != nil {
		return handler(ctx, req)
	}
	return SubAgentRunResult{Content: "answer:" + req.Prompt}, nil
}

func (r *fakeSubAgentRunner) recorded() []SubAgentRunRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SubAgentRunRequest(nil), r.requests...)
}

// subAgentCtx 组装 agent 工具执行所需的请求级依赖：请求级选项 + 父执行事实。
func subAgentCtx(opts SubAgentOptions, facts agenttypes.TaskFacts) context.Context {
	ctx := WithSubAgentOptions(context.Background(), opts)
	return tool.WithTaskFacts(ctx, facts)
}

func TestAgentToolDelegatesToSubAgentRunner(t *testing.T) {
	runner := &fakeSubAgentRunner{handler: func(_ context.Context, _ SubAgentRunRequest) (SubAgentRunResult, error) {
		return SubAgentRunResult{SessionID: 999, TaskID: 888, Content: "found config in internal/config"}, nil
	}}
	agentTool := AgentTool(Deps{SubAgentRuns: runner})

	ctx := subAgentCtx(SubAgentOptions{Provider: "custom", Model: "test-model", ReasoningEffort: "high"}, agenttypes.TaskFacts{
		UserID:     7,
		SessionID:  42,
		ProjectID:  3,
		WorkingDir: "/work/parent-session",
	})
	out, err := agentTool.Execute(ctx, json.RawMessage(`{"prompt":"where is config?"}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if out != "found config in internal/config" {
		t.Fatalf("Execute() = %v, want sub-agent content", out)
	}

	reqs := runner.recorded()
	if len(reqs) != 1 {
		t.Fatalf("runner called %d times, want 1", len(reqs))
	}
	got := reqs[0]
	if got.UserID != 7 || got.ProjectID != 3 || got.ParentSessionID != 42 {
		t.Fatalf("execution facts not forwarded: %+v", got)
	}
	if got.WorkingDir != "/work/parent-session" {
		t.Fatalf("working dir = %q, want parent session work dir", got.WorkingDir)
	}
	if got.Title != "where is config?" {
		t.Fatalf("title = %q", got.Title)
	}
	if got.Prompt != "where is config?" {
		t.Fatalf("prompt = %q", got.Prompt)
	}
	if got.Provider != "custom" || got.Model != "test-model" || got.ReasoningEffort != "high" {
		t.Fatalf("model options not forwarded: %+v", got)
	}
}

func TestAgentToolRequiresPrompt(t *testing.T) {
	called := false
	runner := &fakeSubAgentRunner{handler: func(context.Context, SubAgentRunRequest) (SubAgentRunResult, error) {
		called = true
		return SubAgentRunResult{}, nil
	}}
	agentTool := AgentTool(Deps{SubAgentRuns: runner})
	for _, args := range []string{`{}`, `{"prompt":"   "}`} {
		if _, err := agentTool.Execute(subAgentCtx(SubAgentOptions{}, agenttypes.TaskFacts{}), json.RawMessage(args)); err == nil {
			t.Fatalf("Execute(%s) expected error", args)
		}
	}
	if called {
		t.Fatal("runner must not be called when prompt is empty")
	}
}

func TestAgentToolRejectsEmptyResponse(t *testing.T) {
	runner := &fakeSubAgentRunner{handler: func(context.Context, SubAgentRunRequest) (SubAgentRunResult, error) {
		return SubAgentRunResult{Content: "   "}, nil
	}}
	agentTool := AgentTool(Deps{SubAgentRuns: runner})
	if _, err := agentTool.Execute(subAgentCtx(SubAgentOptions{}, agenttypes.TaskFacts{}), json.RawMessage(`{"prompt":"hi"}`)); err == nil {
		t.Fatal("expected error for empty sub-agent response")
	}
}

func TestAgentToolRequiresRunner(t *testing.T) {
	agentTool := AgentTool(Deps{})
	if _, err := agentTool.Execute(subAgentCtx(SubAgentOptions{}, agenttypes.TaskFacts{}), json.RawMessage(`{"prompt":"hi"}`)); err == nil {
		t.Fatal("expected error when sub-agent runner is not configured")
	}
}

func TestTaskAgentToolsAreReadOnly(t *testing.T) {
	names := make(map[string]bool)
	for _, item := range TaskAgentTools() {
		names[item.Definition().Name] = true
	}
	for _, want := range []string{"glob", "grep", "ls", "view", "sourcegraph"} {
		if !names[want] {
			t.Fatalf("TaskAgentTools() missing %q: %v", want, names)
		}
	}
	for _, forbidden := range []string{"bash", "edit", "write", "patch", "agent"} {
		if names[forbidden] {
			t.Fatalf("TaskAgentTools() must not expose %q", forbidden)
		}
	}

	toolNames := TaskAgentToolNames()
	if len(toolNames) != len(TaskAgentTools()) {
		t.Fatalf("TaskAgentToolNames() = %v, want %d names", toolNames, len(TaskAgentTools()))
	}
	for i := 1; i < len(toolNames); i++ {
		if toolNames[i-1] > toolNames[i] {
			t.Fatalf("TaskAgentToolNames() not sorted: %v", toolNames)
		}
	}
}

// concurrencyProbe 记录并发峰值，用于证明多个子 Agent 确实同时在跑。
type concurrencyProbe struct {
	mu      sync.Mutex
	current int
	max     int
}

func (p *concurrencyProbe) enter() {
	p.mu.Lock()
	p.current++
	if p.current > p.max {
		p.max = p.current
	}
	p.mu.Unlock()
}

func (p *concurrencyProbe) leave() {
	p.mu.Lock()
	p.current--
	p.mu.Unlock()
}

func (p *concurrencyProbe) peak() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.max
}

func TestAgentToolRunsBatchConcurrently(t *testing.T) {
	probe := &concurrencyProbe{}
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(2)

	var closed sync.Once
	closeRelease := func() { closed.Do(func() { close(release) }) }
	// 两个子 Agent 都进入 runner 后才放行；若退化为串行执行，由 watchdog 兜底避免测试挂死。
	go func() {
		started.Wait()
		closeRelease()
	}()
	watchdog := time.AfterFunc(2*time.Second, closeRelease)
	defer watchdog.Stop()

	runner := &fakeSubAgentRunner{handler: func(ctx context.Context, req SubAgentRunRequest) (SubAgentRunResult, error) {
		probe.enter()
		defer probe.leave()
		started.Done()
		select {
		case <-release:
		case <-ctx.Done():
		}
		return SubAgentRunResult{Content: "answer:" + req.Prompt}, nil
	}}
	agentTool := AgentTool(Deps{SubAgentRuns: runner})

	out, err := agentTool.Execute(subAgentCtx(SubAgentOptions{}, agenttypes.TaskFacts{}), json.RawMessage(
		`{"prompts":[{"name":"alpha","prompt":"task alpha"},{"name":"beta","prompt":"task beta"}]}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	text, ok := out.(string)
	if !ok {
		t.Fatalf("Execute() = %T, want string", out)
	}
	if probe.peak() < 2 {
		t.Fatalf("peak concurrency = %d, want >= 2", probe.peak())
	}
	alphaIdx := strings.Index(text, "## alpha")
	betaIdx := strings.Index(text, "## beta")
	if alphaIdx < 0 || betaIdx < 0 || alphaIdx > betaIdx {
		t.Fatalf("batch result not merged in requested order:\n%s", text)
	}
	if !strings.Contains(text, "answer:task alpha") || !strings.Contains(text, "answer:task beta") {
		t.Fatalf("batch result missing sub-agent answers:\n%s", text)
	}

	reqs := runner.recorded()
	if len(reqs) != 2 {
		t.Fatalf("runner called %d times, want 2", len(reqs))
	}
	titles := map[string]bool{}
	for _, req := range reqs {
		titles[req.Title] = true
	}
	if !titles["alpha"] || !titles["beta"] {
		t.Fatalf("sub-task names should be used as titles: %+v", titles)
	}
}

func TestAgentToolBatchKeepsGoingAfterFailure(t *testing.T) {
	runner := &fakeSubAgentRunner{handler: func(_ context.Context, req SubAgentRunRequest) (SubAgentRunResult, error) {
		if req.Prompt == "b" {
			return SubAgentRunResult{}, errors.New("sub-agent failed")
		}
		return SubAgentRunResult{Content: "ok:" + req.Prompt}, nil
	}}
	agentTool := AgentTool(Deps{SubAgentRuns: runner})

	out, err := agentTool.Execute(subAgentCtx(SubAgentOptions{}, agenttypes.TaskFacts{}), json.RawMessage(
		`{"prompts":[{"name":"good","prompt":"a"},{"name":"bad","prompt":"b"}],"max_concurrency":2}`))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	text, _ := out.(string)
	if !strings.Contains(text, "## good") || !strings.Contains(text, "ok:a") {
		t.Fatalf("missing successful sub-agent result:\n%s", text)
	}
	if !strings.Contains(text, "## bad") || !strings.Contains(text, "[error]") || !strings.Contains(text, "sub-agent failed") {
		t.Fatalf("missing failed sub-agent error:\n%s", text)
	}
}

func TestAgentToolRejectsPromptAndPromptsTogether(t *testing.T) {
	called := false
	runner := &fakeSubAgentRunner{handler: func(context.Context, SubAgentRunRequest) (SubAgentRunResult, error) {
		called = true
		return SubAgentRunResult{}, nil
	}}
	agentTool := AgentTool(Deps{SubAgentRuns: runner})
	_, err := agentTool.Execute(subAgentCtx(SubAgentOptions{}, agenttypes.TaskFacts{}), json.RawMessage(
		`{"prompt":"a","prompts":[{"prompt":"b"}]}`))
	if err == nil {
		t.Fatal("expected error when both prompt and prompts are provided")
	}
	if called {
		t.Fatal("runner must not be called for invalid params")
	}
}
