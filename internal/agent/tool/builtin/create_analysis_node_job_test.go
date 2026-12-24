package builtin

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

type fakeAgentAnalysisRunner struct {
	input runtimecontext.AgentAnalysisInput
	calls int
}

func (f *fakeAgentAnalysisRunner) CreateAgentAnalysis(_ context.Context, in runtimecontext.AgentAnalysisInput) (runtimecontext.AgentAnalysisResult, error) {
	f.calls++
	f.input = in
	return runtimecontext.AgentAnalysisResult{
		AgentAnalysisID: 123,
		Status:          "pending",
		WorkspaceDir:    "/data/node/123",
		ScriptPath:      "/data/node/123/main.sh",
		CommandPath:     "/data/node/123/run.sh",
	}, nil
}

func TestCreateAnalysisNodeJobUsesSessionDefaultTemplate(t *testing.T) {
	runner := &fakeAgentAnalysisRunner{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{ProjectID: 9, SessionID: 42})
	tl := CreateAnalysisNodeJob(runner, fakeSessionContainerTemplateProvider{id: 555})

	if tl.Definition().Name != CreateAnalysisNodeJobToolName {
		t.Fatalf("tool name = %q, want %q", tl.Definition().Name, CreateAnalysisNodeJobToolName)
	}

	// container_template_id 已不再是入参；传入时会被忽略，固定使用会话默认模板。
	raw, err := tl.Execute(ctx, json.RawMessage(`{"name":"demo_job","code":"echo hi","container_template_id":"@container:777"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(CreateAnalysisNodeJobOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if runner.calls != 1 {
		t.Fatalf("runner calls = %d, want 1", runner.calls)
	}
	if runner.input.ContainerTemplateID != 555 {
		t.Fatalf("ContainerTemplateID = %d, want session default 555", runner.input.ContainerTemplateID)
	}
	if runner.input.ProjectID != 9 {
		t.Fatalf("ProjectID = %d, want 9", runner.input.ProjectID)
	}
	if out.AgentAnalysisID != 123 {
		t.Fatalf("agent_analysis_id = %d, want 123", out.AgentAnalysisID)
	}
}

func TestCreateAnalysisNodeJobRequiresSessionTemplate(t *testing.T) {
	runner := &fakeAgentAnalysisRunner{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{ProjectID: 9, SessionID: 42})

	if _, err := CreateAnalysisNodeJob(runner, fakeSessionContainerTemplateProvider{id: 0}).Execute(ctx, json.RawMessage(`{"name":"demo_job","code":"echo hi"}`)); err == nil {
		t.Fatal("expected error when session has no container_template_id")
	}
	if _, err := CreateAnalysisNodeJob(runner, nil).Execute(ctx, json.RawMessage(`{"name":"demo_job","code":"echo hi"}`)); err == nil {
		t.Fatal("expected error when no session template provider is configured")
	}
	if runner.calls != 0 {
		t.Fatalf("runner should not be called when template is missing, calls = %d", runner.calls)
	}
}
