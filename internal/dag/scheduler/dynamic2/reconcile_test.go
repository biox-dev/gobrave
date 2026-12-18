package dynamic2

import (
	"context"
	"strings"
	"sync"
	"testing"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

var initSnowflakeOnce sync.Once

// initSnowflake allocates node ids through the global snowflake generator.
func initSnowflake(t *testing.T) {
	t.Helper()
	initSnowflakeOnce.Do(func() {
		if err := utils.InitSnowflake(1); err != nil {
			t.Fatalf("init snowflake failed: %v", err)
		}
	})
}

// fakeWorkflowRepo only implements the script lookup used by the reconciler.
// Every other method panics through the embedded nil interface.
type fakeWorkflowRepo struct {
	interfaces.WorkflowRepository

	script      *types.Script
	err         error
	requestedID string
}

func (f *fakeWorkflowRepo) GetScriptByScriptID(_ context.Context, _ int64, scriptID string) (*types.Script, error) {
	f.requestedID = scriptID
	if f.err != nil {
		return nil, f.err
	}
	return f.script, nil
}

func newTestReconciler(t *testing.T, conn *fakeWorkflowRepo) *Reconciler {
	t.Helper()
	initSnowflake(t)
	graph := newTestGraph(t)
	analysis := &types.AnalysisWorkflow{ID: 1, ProjectID: 7, WorkflowID: 3}
	analysis.SetBaseDir(t.TempDir())
	return NewReconciler(ReconcilerDeps{
		Analysis:  analysis,
		Graph:     graph,
		Builder:   NewNodeBuilder(),
		Workflows: conn,
		Policies:  dagruntime.NewCachePolicyRegistry(),
	})
}

// Materialized nodes must carry the pipeline_components primary key, not the
// component id emitted by the compiler, otherwise the runtime preparer loads
// script_id=0 and fails with "record not found".
func TestMaterializePersistsResolvedScriptPrimaryKey(t *testing.T) {
	conn := &fakeWorkflowRepo{script: &types.Script{ID: 9001, ProjectID: 7, ScriptID: "script-a"}}
	reconciler := newTestReconciler(t, conn)

	spec, ok := reconciler.graph.Node("a1")
	if !ok {
		t.Fatal("expected fixture node a1 to exist")
	}

	state := newPassState(reconciler.graph, nil)
	node, err := reconciler.materialize(context.Background(), state, spec, types.AnalysisNodeStatusReady, "")
	if err != nil {
		t.Fatalf("materialize returned error: %v", err)
	}
	if conn.requestedID != "script-a" {
		t.Fatalf("script lookup used %q, want the component id %q", conn.requestedID, "script-a")
	}
	if node.ScriptID != 9001 {
		t.Fatalf("materialized node script_id = %d, want 9001", node.ScriptID)
	}
}

func TestMaterializeFailsWhenScriptCannotBeResolved(t *testing.T) {
	conn := &fakeWorkflowRepo{err: gorm.ErrRecordNotFound}
	reconciler := newTestReconciler(t, conn)

	spec, _ := reconciler.graph.Node("a1")
	state := newPassState(reconciler.graph, nil)
	_, err := reconciler.materialize(context.Background(), state, spec, types.AnalysisNodeStatusReady, "")
	if err == nil {
		t.Fatal("expected materialize to fail for an unresolvable script")
	}
	if !strings.Contains(err.Error(), "resolve node script failed") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// recordingRequestParser mimics the handler-side parser: it echoes the raw
// request_param fields back as structured resolved_inputs.
type recordingRequestParser struct {
	last map[string]any
}

func (p *recordingRequestParser) ParseRequestParam(_ context.Context, _ int64, requestParam map[string]any) (map[string]any, error) {
	p.last = requestParam
	out := make(map[string]any, len(requestParam))
	for key, value := range requestParam {
		out[key] = value
	}
	return out, nil
}

// Non-file parameters (for example min_contig / threads on a BaseInputNumber
// handle) live on the compiled node's request_param. They must be parsed into
// the persisted resolved_inputs, otherwise the generated params.json misses
// them and the script fails with KeyError: 'min_contig'.
func TestMaterializeParsesRequestParamIntoResolvedInputs(t *testing.T) {
	initSnowflake(t)
	compiled := map[string]any{
		"analysis_nodes": []any{
			map[string]any{
				"analysis_node_id": "template-a1",
				"node_id":          "a1",
				"node_name":        "Quast",
				"script_id":        "script-a",
				"inputs_patterns": map[string]any{
					"min_contig": map[string]any{"type": "BaseInputNumber"},
					"threads":    map[string]any{"type": "BaseInputNumber"},
				},
				"output_patterns":  map[string]any{},
				"resolved_inputs":  map[string]any{},
				"resolved_outputs": map[string]any{},
				"request_param":    map[string]any{"min_contig": 500, "threads": 8},
				"upstream_ids":     []any{},
				"downstream_ids":   []any{},
			},
		},
		"analysis_edges": []any{},
	}
	graph, err := NewGraph(1, compiled)
	if err != nil {
		t.Fatalf("NewGraph returned error: %v", err)
	}
	analysis := &types.AnalysisWorkflow{ID: 1, ProjectID: 7, WorkflowID: 3}
	analysis.SetBaseDir(t.TempDir())
	parser := &recordingRequestParser{}
	reconciler := NewReconciler(ReconcilerDeps{
		Analysis:  analysis,
		Graph:     graph,
		Builder:   NewNodeBuilder(parser),
		Workflows: &fakeWorkflowRepo{script: &types.Script{ID: 9001, ProjectID: 7, ScriptID: "script-a"}},
		Policies:  dagruntime.NewCachePolicyRegistry(),
	})

	spec, _ := graph.Node("a1")
	state := newPassState(graph, nil)
	node, err := reconciler.materialize(context.Background(), state, spec, types.AnalysisNodeStatusReady, "")
	if err != nil {
		t.Fatalf("materialize returned error: %v", err)
	}
	if parser.last == nil || toInt(parser.last["min_contig"], 0) != 500 {
		t.Fatalf("parser did not receive request_param: %#v", parser.last)
	}
	if toInt(node.ResolvedInputs["min_contig"], 0) != 500 {
		t.Fatalf("resolved_inputs missing min_contig: %#v", node.ResolvedInputs)
	}
	if toInt(node.ResolvedInputs["threads"], 0) != 8 {
		t.Fatalf("resolved_inputs missing threads: %#v", node.ResolvedInputs)
	}
	if node.RequestParam == "" || !strings.Contains(node.RequestParam, `"min_contig":500`) {
		t.Fatalf("persisted request_param missing min_contig: %q", node.RequestParam)
	}
}
