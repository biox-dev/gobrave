package builtin

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

type fakeTerminalRunner struct {
	last runtimecontext.ContainerTerminalExecInput
}

func (f *fakeTerminalRunner) RunInTerminal(_ context.Context, in runtimecontext.ContainerTerminalExecInput) (runtimecontext.ContainerTerminalExecResult, error) {
	f.last = in
	return runtimecontext.ContainerTerminalExecResult{ExitCode: 0, Accepted: true}, nil
}

func (f *fakeTerminalRunner) CloseAgentTerminals(int64) int { return 0 }

type fakeSessionContainerTemplateProvider struct {
	id  int64
	err error
}

func (f fakeSessionContainerTemplateProvider) SessionContainerTemplateID(context.Context, int64) (int64, error) {
	return f.id, f.err
}

func TestTerminalExecUsesSessionDefaultTemplate(t *testing.T) {
	runner := &fakeTerminalRunner{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{
		UserID:     7,
		ProjectID:  9,
		SessionID:  42,
		WorkingDir: "/data/session/42",
	})

	if _, err := TerminalExec(runner, fakeSessionContainerTemplateProvider{id: 555}).Execute(ctx, json.RawMessage(`{"command":"pwd"}`)); err != nil {
		t.Fatalf("terminal_exec: %v", err)
	}
	if runner.last.ContainerTemplateID != 555 {
		t.Fatalf("ContainerTemplateID = %d, want session default 555", runner.last.ContainerTemplateID)
	}
	if !runner.last.Persistent {
		t.Fatalf("terminal_exec containers must be persistent within the agent request")
	}
	if !runner.last.Wait || !runner.last.CreateIfMissing {
		t.Fatalf("defaults changed: wait=%v create_if_missing=%v", runner.last.Wait, runner.last.CreateIfMissing)
	}
}

func TestTerminalExecExplicitTemplateOverridesSessionDefault(t *testing.T) {
	runner := &fakeTerminalRunner{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{
		UserID:    7,
		ProjectID: 9,
		SessionID: 42,
	})

	if _, err := TerminalExec(runner, fakeSessionContainerTemplateProvider{id: 555}).Execute(ctx, json.RawMessage(`{"container_template_id":"@container:777","command":"pwd"}`)); err != nil {
		t.Fatalf("terminal_exec: %v", err)
	}
	if runner.last.ContainerTemplateID != 777 {
		t.Fatalf("ContainerTemplateID = %d, want explicit 777", runner.last.ContainerTemplateID)
	}
}

func TestTerminalExecRequiresTemplateWhenSessionHasNone(t *testing.T) {
	runner := &fakeTerminalRunner{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{
		UserID:    7,
		ProjectID: 9,
		SessionID: 42,
	})

	if _, err := TerminalExec(runner, fakeSessionContainerTemplateProvider{id: 0}).Execute(ctx, json.RawMessage(`{"command":"pwd"}`)); err == nil {
		t.Fatalf("expected error when neither input nor session provides container_template_id")
	}
	if _, err := TerminalExec(runner).Execute(ctx, json.RawMessage(`{"command":"pwd"}`)); err == nil {
		t.Fatalf("expected error when no session template provider is configured")
	}
}
