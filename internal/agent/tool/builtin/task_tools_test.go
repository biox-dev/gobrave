package builtin

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/agent/types"
)

// fakeNodeTaskRunner 只实现异步提交 / 任务查询相关方法；阻塞 run 方法由内嵌接口占位。
type fakeNodeTaskRunner struct {
	runtimecontext.AnalysisNodeRunner
	submitCalled bool
	submitID     int64
}

func (f *fakeNodeTaskRunner) SubmitAnalysisNode(_ context.Context, nodeID int64, _ map[string]any) (runtimecontext.AnalysisNodeRunResult, error) {
	f.submitCalled = true
	f.submitID = nodeID
	return runtimecontext.AnalysisNodeRunResult{
		NodeID:    nodeID,
		Status:    "submitted",
		Submitted: true,
	}, nil
}

func TestRunAnalysisNodeToolAsyncCallsSubmit(t *testing.T) {
	fake := &fakeNodeTaskRunner{}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 3})

	raw, err := RunAnalysisNode(fake).Execute(ctx, json.RawMessage(`{"analysis_node_id":"42","async":true}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(RunAnalysisNodeOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if !fake.submitCalled || fake.submitID != 42 {
		t.Fatalf("submit called=%v id=%d, want true/42", fake.submitCalled, fake.submitID)
	}
	if !out.Submitted || out.Status != "submitted" {
		t.Fatalf("submitted/status = %v/%q, want true/submitted", out.Submitted, out.Status)
	}
	if out.TaskType != runtimecontext.TaskTypeAnalysisNode {
		t.Fatalf("task_type = %q, want %q", out.TaskType, runtimecontext.TaskTypeAnalysisNode)
	}
}

func TestRunAnalysisWorkflowToolAsyncCallsSubmit(t *testing.T) {
	fake := &fakeAnalysisRunner{}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 5})

	raw, err := RunAnalysisWorkflow(fake).Execute(ctx, json.RawMessage(`{"analysis_id":"12","async":true}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(RunAnalysisWorkflowOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if fake.submitInput.AnalysisID != 12 || fake.submitInput.ProjectID != 5 {
		t.Fatalf("submit input ids = (%d, %d), want (12, 5)", fake.submitInput.AnalysisID, fake.submitInput.ProjectID)
	}
	if fake.runInput.AnalysisID != 0 {
		t.Fatalf("RunAnalysis must not be called for async submit, got analysis id %d", fake.runInput.AnalysisID)
	}
	if !out.Submitted || out.Status != "running" {
		t.Fatalf("submitted/status = %v/%q, want true/running", out.Submitted, out.Status)
	}
	if out.TaskType != runtimecontext.TaskTypeAnalysisWorkflow {
		t.Fatalf("task_type = %q, want %q", out.TaskType, runtimecontext.TaskTypeAnalysisWorkflow)
	}
}

// fakeTaskService 记录 get_task / wait_task 的调用入参。
type fakeTaskService struct {
	getCalled bool
	getType   string
	getID     int64

	waitCalled   bool
	waitType     string
	waitID       int64
	waitTimeout  int
	waitStatus   string
	waitTerminal bool
	waitSuccess  bool
}

func (f *fakeTaskService) GetTask(_ context.Context, _ int64, taskType string, taskID int64) (runtimecontext.AnalysisTaskStatus, error) {
	f.getCalled = true
	f.getType = taskType
	f.getID = taskID
	return runtimecontext.AnalysisTaskStatus{
		TaskType: taskType,
		TaskID:   taskID,
		Status:   "running",
		Terminal: false,
	}, nil
}

func (f *fakeTaskService) WaitTask(_ context.Context, _ int64, taskType string, taskID int64, timeoutSeconds int) (runtimecontext.AnalysisTaskStatus, error) {
	f.waitCalled = true
	f.waitType = taskType
	f.waitID = taskID
	f.waitTimeout = timeoutSeconds
	status := f.waitStatus
	if status == "" {
		status = "finished"
	}
	return runtimecontext.AnalysisTaskStatus{
		TaskType: taskType,
		TaskID:   taskID,
		Status:   status,
		Terminal: f.waitTerminal,
		Success:  f.waitSuccess,
	}, nil
}

func TestGetTaskToolParsesTaskAliasesAndReferences(t *testing.T) {
	fake := &fakeTaskService{}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 3})

	// 节点：别名 node + @analysis_node: 引用前缀。
	raw, err := GetTask(fake).Execute(ctx, json.RawMessage(`{"task_type":"node","task_id":"@analysis_node:77"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(GetTaskOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if !fake.getCalled || fake.getType != runtimecontext.TaskTypeAnalysisNode || fake.getID != 77 {
		t.Fatalf("get = (%v, %q, %d), want (true, analysis_node, 77)", fake.getCalled, fake.getType, fake.getID)
	}

	// 工作流：别名 analysis + @analysis: 引用前缀。
	raw, err = GetTask(fake).Execute(ctx, json.RawMessage(`{"task_type":"analysis","task_id":"@analysis:88"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out = raw.(GetTaskOutput)
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if fake.getType != runtimecontext.TaskTypeAnalysisWorkflow || fake.getID != 88 {
		t.Fatalf("get = (%q, %d), want (analysis_workflow, 88)", fake.getType, fake.getID)
	}
}

func TestWaitTaskToolTimeoutDefaultsAndClamping(t *testing.T) {
	fake := &fakeTaskService{waitStatus: "timeout", waitTerminal: false, waitSuccess: false}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 3})

	// 缺省超时 → 600。
	raw, err := WaitTask(fake).Execute(ctx, json.RawMessage(`{"task_type":"analysis_workflow","task_id":"11"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(WaitTaskOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if !fake.waitCalled || fake.waitTimeout != defaultWaitTaskTimeoutSeconds {
		t.Fatalf("wait called=%v timeout=%d, want true/%d", fake.waitCalled, fake.waitTimeout, defaultWaitTaskTimeoutSeconds)
	}
	if !out.TimedOut {
		t.Fatalf("timed_out = false, want true for status=timeout")
	}

	// 超大超时 → 截断到最大值。
	if _, err := WaitTask(fake).Execute(ctx, json.RawMessage(`{"task_type":"analysis_node","task_id":"12","timeout_seconds":99999}`)); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if fake.waitTimeout != maxWaitTaskTimeoutSeconds {
		t.Fatalf("wait timeout = %d, want %d", fake.waitTimeout, maxWaitTaskTimeoutSeconds)
	}
	if fake.waitType != runtimecontext.TaskTypeAnalysisNode || fake.waitID != 12 {
		t.Fatalf("wait target = (%q, %d), want (analysis_node, 12)", fake.waitType, fake.waitID)
	}
}
