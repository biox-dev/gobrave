package builtin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	"github.com/biox-dev/gobrave/internal/agent/types"
	coretypes "github.com/biox-dev/gobrave/internal/types"
)

// TestParseWorkflowAndAnalysisID 覆盖工作流 ID / 分析运行 ID 的解析与引用前缀容错。
func TestParseWorkflowAndAnalysisID(t *testing.T) {
	if id, err := parseWorkflowID(" 42 "); err != nil || id != 42 {
		t.Fatalf("parseWorkflowID(42) = (%d, %v), want (42, nil)", id, err)
	}
	if id, err := parseWorkflowID("@workflow:2109711590457610240"); err != nil || id != 2109711590457610240 {
		t.Fatalf("parseWorkflowID(@workflow:...) = (%d, %v)", id, err)
	}
	for _, raw := range []string{"", "abc", "0", "-1", "@workflow:"} {
		if _, err := parseWorkflowID(raw); err == nil {
			t.Fatalf("parseWorkflowID(%q) expected error", raw)
		}
	}

	if id, err := parseAnalysisID("@analysis:123"); err != nil || id != 123 {
		t.Fatalf("parseAnalysisID(@analysis:123) = (%d, %v)", id, err)
	}
	// @analysis_node:<id> 是节点引用，不能当作分析运行 ID 解析成功。
	if _, err := parseAnalysisID("@analysis_node:123"); err == nil {
		t.Fatal("parseAnalysisID(@analysis_node:123) expected error")
	}
	for _, raw := range []string{"", "abc", "0"} {
		if _, err := parseAnalysisID(raw); err == nil {
			t.Fatalf("parseAnalysisID(%q) expected error", raw)
		}
	}
}

// TestJSONTextUnmarshal 覆盖「JSON 对象 / JSON 字符串都接受」的入参解码。
func TestJSONTextUnmarshal(t *testing.T) {
	var in struct {
		Dag JSONText `json:"dag_definition"`
	}
	if err := json.Unmarshal([]byte(`{"dag_definition":{"nodes":[],"edges":[]}}`), &in); err != nil {
		t.Fatalf("unmarshal object: %v", err)
	}
	if got := in.Dag.value(); !strings.Contains(got, `"nodes"`) {
		t.Fatalf("object form: got %q", got)
	}

	var asString struct {
		Dag JSONText `json:"dag_definition"`
	}
	if err := json.Unmarshal([]byte(`{"dag_definition":"{\"nodes\":[]}"}`), &asString); err != nil {
		t.Fatalf("unmarshal string: %v", err)
	}
	if got := asString.Dag.value(); got != `{"nodes":[]}` {
		t.Fatalf("string form: got %q", got)
	}

	var missing struct {
		Dag *JSONText `json:"dag_definition"`
	}
	if err := json.Unmarshal([]byte(`{}`), &missing); err != nil {
		t.Fatalf("unmarshal missing: %v", err)
	}
	if missing.Dag != nil {
		t.Fatalf("missing key should stay nil, got %v", missing.Dag)
	}
}

// fakeWorkflowWriter 记录计划入参并回显，用于验证工具层的入参归一化与计划 / 写入流程。
type fakeWorkflowWriter struct {
	input   runtimecontext.WorkflowCreateInput
	applied bool
}

func (f *fakeWorkflowWriter) PlanCreate(_ context.Context, in runtimecontext.WorkflowCreateInput) (runtimecontext.WorkflowWritePlan, error) {
	f.input = in
	return runtimecontext.WorkflowWritePlan{
		ProjectID:   in.ProjectID,
		WorkflowKey: "wf-key",
		Name:        in.Name,
		Create:      true,
	}, nil
}

func (f *fakeWorkflowWriter) PlanEdit(_ context.Context, in runtimecontext.WorkflowUpdateInput) (runtimecontext.WorkflowWritePlan, error) {
	return runtimecontext.WorkflowWritePlan{ProjectID: in.ProjectID, WorkflowID: in.WorkflowID}, nil
}

func (f *fakeWorkflowWriter) PlanUpdate(_ context.Context, in runtimecontext.WorkflowUpdateInput) (runtimecontext.WorkflowWritePlan, error) {
	return runtimecontext.WorkflowWritePlan{ProjectID: in.ProjectID, WorkflowID: in.WorkflowID}, nil
}

func (f *fakeWorkflowWriter) Apply(_ context.Context, plan runtimecontext.WorkflowWritePlan) (runtimecontext.WorkflowWriteResult, error) {
	f.applied = true
	return runtimecontext.WorkflowWriteResult{
		WorkflowBrief: runtimecontext.WorkflowBrief{WorkflowID: 7, WorkflowKey: plan.WorkflowKey, Name: plan.Name},
	}, nil
}

func TestCreateWorkflowToolNormalizesInput(t *testing.T) {
	fake := &fakeWorkflowWriter{}
	tl := CreateWorkflow(fake)
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 9})

	args := json.RawMessage(`{
		"name": "demo pipeline",
		"description": "desc",
		"dag_definition": {"nodes": [{"id": "n1", "name": "bwa", "script_id": "s1"}], "edges": [], "inputs": [{"name": "reads", "type": "DatasetSelect", "columns": ["reads1", "reads2"]}]}
	}`)
	raw, err := tl.Execute(ctx, args)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(CreateWorkflowOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if fake.input.ProjectID != 9 {
		t.Fatalf("project id = %d, want 9", fake.input.ProjectID)
	}
	if !strings.Contains(fake.input.DagDefinition, `"nodes"`) {
		t.Fatalf("dag_definition = %q", fake.input.DagDefinition)
	}
	if !strings.Contains(fake.input.DagDefinition, `"inputs"`) {
		t.Fatalf("dag_definition should keep workflow inputs: %q", fake.input.DagDefinition)
	}
	if out.WorkflowBrief.WorkflowID != 7 {
		t.Fatalf("workflow id = %d, want 7", out.WorkflowBrief.WorkflowID)
	}
}

// fakeAnalysisRunner 同时实现 AnalysisRunner 与 AnalysisUpdater，记录入参。
type fakeAnalysisRunner struct {
	runInput    runtimecontext.AnalysisRunInput
	submitInput runtimecontext.AnalysisRunInput
	updateInput runtimecontext.AnalysisUpdateInput
}

func (f *fakeAnalysisRunner) RunAnalysis(_ context.Context, in runtimecontext.AnalysisRunInput) (runtimecontext.AnalysisRunResult, error) {
	f.runInput = in
	return runtimecontext.AnalysisRunResult{
		AnalysisID: in.AnalysisID,
		Scheduler:  "dag",
		Started:    true,
		Status:     "finished",
		Success:    true,
		Log:        "run ok",
	}, nil
}

func (f *fakeAnalysisRunner) SubmitAnalysisRun(_ context.Context, in runtimecontext.AnalysisRunInput) (runtimecontext.AnalysisRunResult, error) {
	f.submitInput = in
	return runtimecontext.AnalysisRunResult{
		AnalysisID: in.AnalysisID,
		Scheduler:  "dag",
		Started:    true,
		Submitted:  true,
		Status:     "running",
	}, nil
}

func (f *fakeAnalysisRunner) GetAnalysisRunTask(_ context.Context, _ int64, analysisID int64) (runtimecontext.AnalysisTaskStatus, error) {
	return runtimecontext.AnalysisTaskStatus{TaskType: runtimecontext.TaskTypeAnalysisWorkflow, TaskID: analysisID}, nil
}

func (f *fakeAnalysisRunner) WaitAnalysisRunTask(_ context.Context, _ int64, analysisID int64, _ int) (runtimecontext.AnalysisTaskStatus, error) {
	return runtimecontext.AnalysisTaskStatus{TaskType: runtimecontext.TaskTypeAnalysisWorkflow, TaskID: analysisID, Status: "finished", Terminal: true, Success: true}, nil
}

func (f *fakeAnalysisRunner) UpdateAnalysis(_ context.Context, in runtimecontext.AnalysisUpdateInput) (runtimecontext.AnalysisUpdateResult, error) {
	f.updateInput = in
	return runtimecontext.AnalysisUpdateResult{AnalysisBrief: runtimecontext.AnalysisBrief{AnalysisID: in.AnalysisID}}, nil
}

// fakeAnalysisCreator 记录创建工作流的一次分析运行的入参，并回显一条摘要。
type fakeAnalysisCreator struct {
	input runtimecontext.AnalysisCreateInput
}

func (f *fakeAnalysisCreator) CreateAnalysis(_ context.Context, in runtimecontext.AnalysisCreateInput) (runtimecontext.AnalysisCreateResult, error) {
	f.input = in
	return runtimecontext.AnalysisCreateResult{
		AnalysisBrief: runtimecontext.AnalysisBrief{
			AnalysisID:   31,
			AnalysisKey:  "analysis-key",
			AnalysisName: in.AnalysisName,
			WorkflowID:   in.WorkflowID,
			JobStatus:    "created",
		},
	}, nil
}

func TestCreateAnalysisWorkflowToolCreatesWithoutRunning(t *testing.T) {
	creator := &fakeAnalysisCreator{}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 4})

	raw, err := CreateAnalysisWorkflow(creator).Execute(ctx, json.RawMessage(`{
		"workflow_id": "@workflow:7",
		"analysis_name": "first run",
		"request_param": {"fastq1": "a.fq"},
		"cache_type": 3
	}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(CreateAnalysisWorkflowOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if creator.input.ProjectID != 4 || creator.input.WorkflowID != 7 {
		t.Fatalf("create input ids = (%d, %d), want (4, 7)", creator.input.ProjectID, creator.input.WorkflowID)
	}
	if creator.input.AnalysisName != "first run" {
		t.Fatalf("analysis_name = %q", creator.input.AnalysisName)
	}
	if creator.input.CacheType == nil || *creator.input.CacheType != 3 {
		t.Fatalf("cache_type = %v, want 3", creator.input.CacheType)
	}
	if got := creator.input.RequestParam["fastq1"]; got != "a.fq" {
		t.Fatalf("request_param = %#v", creator.input.RequestParam)
	}
	if out.JobStatus != "created" {
		t.Fatalf("job_status = %q, want created", out.JobStatus)
	}
}

func TestCreateAnalysisWorkflowToolDefaultCacheType(t *testing.T) {
	creator := &fakeAnalysisCreator{}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 6})

	raw, err := CreateAnalysisWorkflow(creator).Execute(ctx, json.RawMessage(`{"workflow_id":"9"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out := raw.(CreateAnalysisWorkflowOutput)
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	// cache_type 未传时默认 4（脚本与参数都未变才复用）。
	if creator.input.CacheType == nil || *creator.input.CacheType != coretypes.CacheTypeReuseWhenScriptAndParamsUnchanged {
		t.Fatalf("cache_type = %v, want %d", creator.input.CacheType, coretypes.CacheTypeReuseWhenScriptAndParamsUnchanged)
	}
}

func TestUpdateAnalysisWorkflowToolKeepsEmptyParamObject(t *testing.T) {
	fake := &fakeAnalysisRunner{}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 3})

	raw, err := UpdateAnalysisWorkflow(fake, nil).Execute(ctx, json.RawMessage(`{"analysis_id":"11","request_param":{}}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(UpdateAnalysisWorkflowOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if fake.updateInput.RequestParam == nil {
		t.Fatal("empty object must be forwarded as non-nil map (clear parameters)")
	}
	if len(fake.updateInput.RequestParam) != 0 {
		t.Fatalf("request_param = %#v, want empty map", fake.updateInput.RequestParam)
	}
	if fake.updateInput.AnalysisID != 11 || fake.updateInput.ProjectID != 3 {
		t.Fatalf("ids = (%d, %d), want (11, 3)", fake.updateInput.AnalysisID, fake.updateInput.ProjectID)
	}
	if fake.runInput.AnalysisID != 0 {
		t.Fatalf("UpdateAnalysisWorkflow must not trigger RunAnalysis, got analysis id %d", fake.runInput.AnalysisID)
	}
}

func TestRunAnalysisWorkflowToolForwardsCacheType(t *testing.T) {
	fake := &fakeAnalysisRunner{}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 5})

	raw, err := RunAnalysisWorkflow(fake).Execute(ctx, json.RawMessage(`{"analysis_id":"12","cache_type":2}`))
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
	if fake.runInput.CacheType == nil || *fake.runInput.CacheType != 2 {
		t.Fatalf("cache_type = %v, want 2", fake.runInput.CacheType)
	}
	if !out.Started || out.Scheduler != "dag" {
		t.Fatalf("started/scheduler = %v/%q", out.Started, out.Scheduler)
	}
	if out.Status != "finished" || !out.Success || out.Log != "run ok" {
		t.Fatalf("status/success/log = (%q, %v, %q)", out.Status, out.Success, out.Log)
	}
}

// fakeWorkflowBrowser 实现 WorkflowBrowser 的两个只读方法，供列表工具测试使用。
type fakeWorkflowBrowser struct {
	workflows []runtimecontext.WorkflowBrief
}

func (f *fakeWorkflowBrowser) ListWorkflowsByProject(_ context.Context, _ int64) ([]runtimecontext.WorkflowBrief, error) {
	return f.workflows, nil
}

func (f *fakeWorkflowBrowser) GetWorkflowByID(_ context.Context, _ int64, workflowID int64) (runtimecontext.WorkflowDetail, error) {
	for _, workflow := range f.workflows {
		if workflow.WorkflowID == workflowID {
			return runtimecontext.WorkflowDetail{WorkflowBrief: workflow}, nil
		}
	}
	return runtimecontext.WorkflowDetail{}, nil
}

func (f *fakeWorkflowBrowser) ReadWorkflowFile(_ context.Context, _ int64, _ int64, file runtimecontext.ResourceFile) (runtimecontext.ResourceFileContent, error) {
	return runtimecontext.ResourceFileContent{File: file}, nil
}

func TestListProjectWorkflowsTool(t *testing.T) {
	browser := &fakeWorkflowBrowser{workflows: []runtimecontext.WorkflowBrief{
		{WorkflowID: 21, WorkflowKey: "wf-key", Name: "rnaseq", NodeCount: 3, EdgeCount: 2},
	}}
	ctx := tool.WithTaskFacts(context.Background(), types.TaskFacts{ProjectID: 8})

	raw, err := ListProjectWorkflows(browser).Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	out, ok := raw.(ListProjectWorkflowsOutput)
	if !ok {
		t.Fatalf("unexpected output type %T", raw)
	}
	if out.Error != "" {
		t.Fatalf("unexpected error: %s", out.Error)
	}
	if out.ProjectID != 8 || out.Total != 1 {
		t.Fatalf("project/total = (%d, %d), want (8, 1)", out.ProjectID, out.Total)
	}
	if out.Workflows[0].WorkflowID != 21 || out.Workflows[0].NodeCount != 3 {
		t.Fatalf("first workflow = %#v", out.Workflows[0])
	}

	// 空列表：给出可操作提示（create_workflow），而不是空错误。
	emptyRaw, err := ListProjectWorkflows(&fakeWorkflowBrowser{}).Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("execute empty: %v", err)
	}
	emptyOut := emptyRaw.(ListProjectWorkflowsOutput)
	if emptyOut.Total != 0 || emptyOut.Message == "" {
		t.Fatalf("empty list should carry a message, got %#v", emptyOut)
	}
	if emptyOut.Workflows == nil {
		t.Fatal("empty list should return an empty slice, not nil")
	}
}

func TestListProjectWorkflowsToolRequiresProject(t *testing.T) {
	if _, err := ListProjectWorkflows(&fakeWorkflowBrowser{}).Execute(context.Background(), json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error when no active project in context")
	}
}

// TestBuiltinNamesIncludeWorkflowAndAnalysisTools 确认工作流 / 分析运行相关工具已注册进工具名清单
// （Profile 白名单与 /agent/tool 目录都来源于 Names()）。
func TestBuiltinNamesIncludeWorkflowAndAnalysisTools(t *testing.T) {
	names := Names()
	index := make(map[string]struct{}, len(names))
	for _, name := range names {
		index[name] = struct{}{}
	}
	for _, want := range []string{
		ListProjectWorkflowsToolName,
		CreateWorkflowToolName,
		GetWorkflowToolName,
		UpdateWorkflowToolName,
		GetAnalysisWorkflowToolName,
		UpdateAnalysisWorkflowToolName,
		RunAnalysisWorkflowToolName,
		CreateAnalysisWorkflowToolName,
		ListFileToolName,
		ListDatasetToolName,
		CreateDatasetToolName,
		UpdateDatasetToolName,
		UpdateFileToolName,
	} {
		if _, ok := index[want]; !ok {
			t.Fatalf("tool %q not registered in Names()", want)
		}
	}
}
