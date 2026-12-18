package handler

import (
	"testing"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
)

func TestAnnotateWorkflowVisRuntimeMatchesScatterNodes(t *testing.T) {
	dag := map[string]any{
		"nodes": []any{
			map[string]any{"node_id": "align_1", "name": "align"},
			map[string]any{"node_id": "align", "name": "align base"},
		},
	}
	nodes := []*types.AnalysisNode{
		{NodeID: "align_1", Status: dagruntime.StatusDone},
		{NodeID: "align_1_S1 (R1.fq) (1)", Status: dagruntime.StatusRunning},
		{NodeID: "align", Status: dagruntime.StatusFailed},
	}

	annotateWorkflowVisRuntime(dag, nodes, nil)

	dagNodes, _ := dag["nodes"].([]any)
	if len(dagNodes) != 2 {
		t.Fatalf("unexpected dag nodes: %#v", dagNodes)
	}

	runtimeOf := func(id string) workflowNodeRuntime {
		for _, nodeAny := range dagNodes {
			node, _ := nodeAny.(map[string]any)
			if runtimeVisNodeID(node) != id {
				continue
			}
			runtime, _ := node["runtime"].(workflowNodeRuntime)
			return runtime
		}
		t.Fatalf("node %q has no runtime", id)
		return workflowNodeRuntime{}
	}

	align1 := runtimeOf("align_1")
	if align1.Total != 2 {
		t.Fatalf("align_1 total = %d, want 2 (base + scatter job)", align1.Total)
	}
	if align1.Status != dagruntime.StatusRunning.String() {
		t.Fatalf("align_1 status = %q, want running", align1.Status)
	}
	if align1.CompletedCount != 1 || align1.RunningCount != 1 {
		t.Fatalf("align_1 counts = done %d running %d, want 1/1", align1.CompletedCount, align1.RunningCount)
	}

	align := runtimeOf("align")
	if align.Total != 1 || align.FailedCount != 1 {
		t.Fatalf("align total/failed = %d/%d, want 1/1", align.Total, align.FailedCount)
	}
}

func TestBuildWorkflowNodeRuntimeAggregatesCached(t *testing.T) {
	runtime := buildWorkflowNodeRuntime([]*types.AnalysisNode{
		{NodeID: "a", Status: dagruntime.StatusCached},
		{NodeID: "b", Status: dagruntime.StatusCached},
	}, nil)
	if runtime.Status != dagruntime.StatusCached.String() {
		t.Fatalf("status = %q, want cached", runtime.Status)
	}
	if runtime.CompletedCount != 2 {
		t.Fatalf("completed = %d, want 2", runtime.CompletedCount)
	}
}
