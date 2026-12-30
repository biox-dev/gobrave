package dynamic2

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// stubAnalysisRepo is an in-memory AnalysisRepository holding the rows the
// reconciler and dispatch pump touch. Unused methods panic through the embedded
// nil interface.
type stubAnalysisRepo struct {
	interfaces.AnalysisRepository

	nodes  []*types.AnalysisNode
	edges  []*types.AnalysisEdge
	claims int
}

func (r *stubAnalysisRepo) ListAnalysisNodesByAnalysisID(_ context.Context, _ int64) ([]*types.AnalysisNode, error) {
	return r.nodes, nil
}

func (r *stubAnalysisRepo) GetAnalysisNodeByID(_ context.Context, id int64) (*types.AnalysisNode, error) {
	for _, node := range r.nodes {
		if node.ID == id {
			return node, nil
		}
	}
	return nil, nil
}

func (r *stubAnalysisRepo) UpdateAnalysisNodeByAnalysisNodeID(_ context.Context, analysisNodeID string, values map[string]any) error {
	for _, node := range r.nodes {
		if node.AnalysisNodeID != analysisNodeID {
			continue
		}
		applyNodeUpdates(node, values)
		return nil
	}
	return fmt.Errorf("stubAnalysisRepo: analysis node %s not found", analysisNodeID)
}

func (r *stubAnalysisRepo) CreateAnalysisNodes(_ context.Context, items []*types.AnalysisNode) error {
	r.nodes = append(r.nodes, items...)
	return nil
}

func (r *stubAnalysisRepo) ClaimNextReadyNode(_ context.Context, analysisID int64, fromStatus, toStatus string) (*types.AnalysisNode, error) {
	r.claims++
	for _, node := range r.nodes {
		if node.AnalysisID != analysisID {
			continue
		}
		if node.Status.Normalized() != fromStatus || node.CacheHit {
			continue
		}
		node.Status = types.AnalysisNodeStatus(toStatus)
		return node, nil
	}
	return nil, nil
}

func (r *stubAnalysisRepo) WithTransaction(_ context.Context, fn func(interfaces.AnalysisRepository) error) error {
	return fn(r)
}

func (r *stubAnalysisRepo) DeleteAnalysisEdgesByAnalysisID(_ context.Context, _ int64) error {
	r.edges = nil
	return nil
}

func (r *stubAnalysisRepo) CreateAnalysisEdges(_ context.Context, items []*types.AnalysisEdge) error {
	r.edges = append(r.edges, items...)
	return nil
}

func (r *stubAnalysisRepo) DeleteAnalysisNodesByAnalysisID(_ context.Context, analysisID int64) error {
	kept := r.nodes[:0]
	for _, node := range r.nodes {
		if node.AnalysisID != analysisID {
			kept = append(kept, node)
		}
	}
	r.nodes = kept
	return nil
}

func (r *stubAnalysisRepo) UpdateAnalysisByID(_ context.Context, _ int64, _ map[string]any) error {
	return nil
}

func applyNodeUpdates(node *types.AnalysisNode, values map[string]any) {
	if value, ok := values["status"]; ok {
		if s, ok := value.(string); ok {
			node.Status = types.AnalysisNodeStatus(s)
		}
	}
	if value, ok := values["cache_hit"]; ok {
		node.CacheHit, _ = value.(bool)
	}
	if value, ok := values["script_md5"]; ok {
		node.ScriptMD5, _ = value.(string)
	}
	if value, ok := values["params_md5"]; ok {
		node.ParamsMD5, _ = value.(string)
	}
	if value, ok := values["io_schema_md5"]; ok {
		node.IOSchemaMD5, _ = value.(string)
	}
	if value, ok := values["rerun_reason"]; ok {
		node.RerunReason, _ = value.(string)
	}
	if value, ok := values["resolved_outputs"]; ok {
		node.ResolvedOutputs, _ = value.(types.JSONMap)
	}
	if value, ok := values["resolved_inputs"]; ok {
		node.ResolvedInputs, _ = value.(types.JSONMap)
	}
	if value, ok := values["output_file_ids"]; ok {
		node.OutputFileIDs, _ = value.(types.JSONMap)
	}
	if value, ok := values["error_message"]; ok {
		if value == nil {
			node.ErrorMessage = ""
		} else {
			node.ErrorMessage, _ = value.(string)
		}
	}
	if value, ok := values["retry"]; ok {
		node.Retry = toInt(value, node.Retry)
	}
	if value, ok := values["duration_seconds"]; ok {
		node.DurationSeconds, _ = value.(int64)
	}
	if value, ok := values["exit_code"]; ok {
		node.ExitCode = toInt(value, node.ExitCode)
	}
}

// stubWorkflowRepo resolves every script to the same row.
type stubWorkflowRepo struct {
	interfaces.WorkflowRepository
}

func (stubWorkflowRepo) GetScriptByScriptID(_ context.Context, _ int64, _ string) (*types.Script, error) {
	return &types.Script{ID: 42}, nil
}

// stubFingerprinter derives the digest from the payload, so changing a param
// really changes the params digest.
type stubFingerprinter struct{}

func (stubFingerprinter) Fingerprint(_ context.Context, node *types.AnalysisNode) error {
	if node == nil {
		return fmt.Errorf("stubFingerprinter: node is nil")
	}
	node.ScriptMD5 = "cmd:" + node.NodeID
	node.ParamsMD5 = fmt.Sprintf("params:%s:%v", node.NodeID, map[string]any(node.ResolvedInputs))
	node.IOSchemaMD5 = "io:" + node.NodeID
	return nil
}

// newChainGraph builds the a -> b -> c fixture in compiler topological order.
func newChainGraph(t *testing.T) *Graph {
	t.Helper()
	node := func(id, upstream string, downstream []any) map[string]any {
		upstreams := []any{}
		if upstream != "" {
			upstreams = []any{upstream}
		}
		return map[string]any{
			"analysis_node_id": "tmpl-" + id,
			"node_id":          id,
			"node_name":        "Node " + id,
			"script_id":        "script-" + id,
			"params":           types.JSONMap{"p": "new"},
			"inputs_patterns":  map[string]any{},
			"output_patterns":  map[string]any{"out": map[string]any{"type": "file"}},
			"resolved_inputs":  map[string]any{},
			"resolved_outputs": map[string]any{},
			"upstream_ids":     upstreams,
			"downstream_ids":   downstream,
		}
	}
	compiled := map[string]any{
		"analysis_nodes": []any{
			node("a", "", []any{"b"}),
			node("b", "a", []any{"c"}),
			node("c", "b", []any{}),
		},
		"analysis_edges": []any{
			map[string]any{"source_node": "a", "target_node": "b", "source_handle": "out", "target_handle": "in"},
			map[string]any{"source_node": "b", "target_node": "c", "source_handle": "out", "target_handle": "in"},
		},
	}
	graph, err := NewGraph(7, compiled)
	if err != nil {
		t.Fatalf("NewGraph returned error: %v", err)
	}
	return graph
}

type reconcileFixture struct {
	repo       *stubAnalysisRepo
	analysis   *types.AnalysisWorkflow
	graph      *Graph
	reconciler *Reconciler
	progress   *runProgress
}

func newReconcileFixture(t *testing.T, cacheType int, persisted ...*types.AnalysisNode) *reconcileFixture {
	t.Helper()
	initSnowflake(t)

	repo := &stubAnalysisRepo{nodes: persisted}
	analysis := &types.AnalysisWorkflow{ID: 7, ProjectID: 1, WorkflowID: 2, CacheType: cacheType}
	analysis.SetBaseDir(t.TempDir())
	graph := newChainGraph(t)
	reconciler := NewReconciler(ReconcilerDeps{
		Analyses:      repo,
		Workflows:     stubWorkflowRepo{},
		Analysis:      analysis,
		Graph:         graph,
		Builder:       NewNodeBuilder(),
		Fingerprinter: stubFingerprinter{},
		Policies:      dagruntime.NewCachePolicyRegistry(),
	})
	return &reconcileFixture{
		repo:       repo,
		analysis:   analysis,
		graph:      graph,
		reconciler: reconciler,
		progress:   newRunProgress(),
	}
}

func failedNode(nodeID string) *types.AnalysisNode {
	return &types.AnalysisNode{
		AnalysisNodeID: "node-" + nodeID,
		NodeID:         nodeID,
		AnalysisID:     7,
		Status:         types.AnalysisNodeStatusFailed,
		ErrorMessage:   "container exited with non-zero code (1)",
	}
}

func nodeStatuses(nodes []*types.AnalysisNode) map[string]types.AnalysisNodeStatus {
	statuses := make(map[string]types.AnalysisNodeStatus, len(nodes))
	for _, node := range nodes {
		statuses[node.NodeID] = node.Status.Canonical()
	}
	return statuses
}

// TestFailureFreezeConvergesUnstartedNodesToSkipped pins the freeze: once a
// node this run dispatched failed, nothing else is launched and every
// not-yet-started node converges to skipped.
func TestFailureFreezeConvergesUnstartedNodesToSkipped(t *testing.T) {
	cases := []struct {
		name      string
		persisted []*types.AnalysisNode
		want      map[string]types.AnalysisNodeStatus
	}{
		{
			name:      "never materialized templates become skipped",
			persisted: []*types.AnalysisNode{failedNode("a")},
			want: map[string]types.AnalysisNodeStatus{
				"a": types.AnalysisNodeStatusFailed,
				"b": types.AnalysisNodeStatusSkipped,
				"c": types.AnalysisNodeStatusSkipped,
			},
		},
		{
			name: "materialized but unstarted nodes become skipped",
			persisted: []*types.AnalysisNode{
				failedNode("a"),
				{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusReady},
				{AnalysisNodeID: "node-c", NodeID: "c", AnalysisID: 7, Status: types.AnalysisNodeStatusPending},
			},
			want: map[string]types.AnalysisNodeStatus{
				"a": types.AnalysisNodeStatusFailed,
				"b": types.AnalysisNodeStatusSkipped,
				"c": types.AnalysisNodeStatusSkipped,
			},
		},
		{
			name: "a ready cache hit keeps its reusable result",
			persisted: []*types.AnalysisNode{
				failedNode("a"),
				{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusReady, CacheHit: true},
			},
			want: map[string]types.AnalysisNodeStatus{
				"a": types.AnalysisNodeStatusFailed,
				"b": types.AnalysisNodeStatusReady,
				"c": types.AnalysisNodeStatusSkipped,
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newReconcileFixture(t, types.CacheTypeReuseExistingNode, testCase.persisted...)
			fixture.progress.markAttempted("a")

			if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
				t.Fatalf("reconcile failed: %v", err)
			}
			if !fixture.progress.aborted {
				t.Fatal("the run should have latched the freeze")
			}

			statuses := nodeStatuses(fixture.repo.nodes)
			for nodeID, want := range testCase.want {
				if statuses[nodeID] != want {
					t.Fatalf("node %s status = %q, want %q (all=%v)", nodeID, statuses[nodeID], want, statuses)
				}
			}
			for _, node := range fixture.repo.nodes {
				if statuses[node.NodeID] != types.AnalysisNodeStatusSkipped {
					continue
				}
				if node.ErrorMessage != abortReason {
					t.Fatalf("skipped node %s error_message = %q, want the freeze reason", node.NodeID, node.ErrorMessage)
				}
			}
		})
	}
}

// TestFailureFreezeIsStickyAcrossPasses is the livelock regression: a later
// pass must not resurrect the failed node.
func TestFailureFreezeIsStickyAcrossPasses(t *testing.T) {
	fixture := newReconcileFixture(t, types.CacheTypeReuseExistingNode, failedNode("a"))
	fixture.progress.markAttempted("a")
	ctx := context.Background()

	for pass := 1; pass <= 3; pass++ {
		if err := fixture.reconciler.Reconcile(ctx, fixture.progress); err != nil {
			t.Fatalf("pass %d reconcile failed: %v", pass, err)
		}
		statuses := nodeStatuses(fixture.repo.nodes)
		if statuses["a"] != types.AnalysisNodeStatusFailed {
			t.Fatalf("pass %d re-queued the failed node: %v", pass, statuses)
		}
		if statuses["b"] != types.AnalysisNodeStatusSkipped || statuses["c"] != types.AnalysisNodeStatusSkipped {
			t.Fatalf("pass %d lost the skipped convergence: %v", pass, statuses)
		}
	}
}

// TestInheritedFailureIsRevivable keeps the other half of the contract: a
// failure this run did not produce stays a cache-policy decision, which is how
// a retry of a failed analysis starts.
func TestInheritedFailureIsRevivable(t *testing.T) {
	fixture := newReconcileFixture(t, types.CacheTypeReuseExistingNode, failedNode("a"))

	if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	if fixture.progress.aborted {
		t.Fatal("an inherited failure must not freeze the run")
	}
	statuses := nodeStatuses(fixture.repo.nodes)
	if statuses["a"] != types.AnalysisNodeStatusReady {
		t.Fatalf("inherited failure should be queued for rerun, got %v", statuses)
	}
	if len(fixture.repo.nodes) != 1 {
		t.Fatalf("dependants must wait for the rerun, got %v", statuses)
	}
}

// TestReuseExistingRerunRepullsUpstreamOutputsIntoResolvedInputs pins the
// reuse_existing rerun path: a downstream node persisted while its upstream had
// not succeeded yet (e.g. materialized as skipped after an upstream failure)
// must pull the upstream resolved_outputs into its resolved_inputs when it is
// reset for rerun, instead of rerunning on the stale snapshot.
func TestReuseExistingRerunRepullsUpstreamOutputsIntoResolvedInputs(t *testing.T) {
	upstream := &types.AnalysisNode{
		ID:              1,
		AnalysisNodeID:  "node-a",
		NodeID:          "a",
		AnalysisID:      7,
		Status:          types.AnalysisNodeStatusDone,
		ResolvedOutputs: types.JSONMap{"out": "a-result"},
	}
	downstream := &types.AnalysisNode{
		ID:             2,
		AnalysisNodeID: "node-b",
		NodeID:         "b",
		AnalysisID:     7,
		Status:         types.AnalysisNodeStatusPending,
		ResolvedInputs: types.JSONMap{"in": "stale"},
	}
	fixture := newReconcileFixture(t, types.CacheTypeReuseExistingNode, upstream, downstream)

	if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	statuses := nodeStatuses(fixture.repo.nodes)
	if statuses["b"] != types.AnalysisNodeStatusReady {
		t.Fatalf("downstream should be queued for rerun, got %v", statuses)
	}
	refreshed, err := fixture.repo.GetAnalysisNodeByID(context.Background(), downstream.ID)
	if err != nil || refreshed == nil {
		t.Fatalf("load downstream node failed: %v", err)
	}
	if got, want := refreshed.ResolvedInputs["in"], any("a-result"); got != want {
		t.Fatalf("resolved_inputs.in = %v (%T), want %v: the upstream output must be pulled when the node is reset for rerun", got, got, want)
	}
}

// TestRerunHoldsBackDownstreamUntilUpstreamIsQueued pins the derived-rerun
// ordering: a changed param invalidates all three nodes, but only the root
// becomes ready until each layer completes.
func TestRerunHoldsBackDownstreamUntilUpstreamIsQueued(t *testing.T) {
	persisted := []*types.AnalysisNode{
		{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:a", ParamsMD5: "stale", IOSchemaMD5: "io:a", ResolvedInputs: types.JSONMap{"p": "old"}},
		{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:b", ParamsMD5: "stale", IOSchemaMD5: "io:b", ResolvedInputs: types.JSONMap{"p": "old"}},
		{AnalysisNodeID: "node-c", NodeID: "c", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:c", ParamsMD5: "stale", IOSchemaMD5: "io:c", ResolvedInputs: types.JSONMap{"p": "old"}},
	}
	fixture := newReconcileFixture(t, types.CacheTypeReuseWhenScriptAndParamsUnchanged, persisted...)
	ctx := context.Background()

	if err := fixture.reconciler.Reconcile(ctx, fixture.progress); err != nil {
		t.Fatalf("initial reconcile failed: %v", err)
	}
	statuses := nodeStatuses(fixture.repo.nodes)
	if statuses["a"] != types.AnalysisNodeStatusReady {
		t.Fatalf("root node a should be queued for rerun, got %q", statuses["a"])
	}
	if statuses["b"] != types.AnalysisNodeStatusPending || statuses["c"] != types.AnalysisNodeStatusPending {
		t.Fatalf("reusable downstream nodes must be invalidated to pending, got %v", statuses)
	}

	// Complete a: only b is released, c still waits for b.
	persisted[0].Status = types.AnalysisNodeStatusDone
	if err := fixture.reconciler.Reconcile(ctx, fixture.progress); err != nil {
		t.Fatalf("reconcile after a completed failed: %v", err)
	}
	statuses = nodeStatuses(fixture.repo.nodes)
	if statuses["b"] != types.AnalysisNodeStatusReady {
		t.Fatalf("b should be queued once a completed, got %q", statuses["b"])
	}
	if statuses["c"] != types.AnalysisNodeStatusPending {
		t.Fatalf("c must still wait for the rerun of b, got %q", statuses["c"])
	}
}

// TestRerunInvalidatesCacheHitDownstreamTransitively pins the other reusable
// shape: a ready cache hit and its done dependant are both invalidated, and
// their cache flags and outputs are cleared.
func TestRerunInvalidatesCacheHitDownstreamTransitively(t *testing.T) {
	persisted := []*types.AnalysisNode{
		{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:a", ParamsMD5: "stale", IOSchemaMD5: "io:a"},
		{
			AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7,
			Status: types.AnalysisNodeStatusReady, CacheHit: true,
			ScriptMD5: "cmd:b", ParamsMD5: "stale", IOSchemaMD5: "io:b",
			ResolvedOutputs: types.JSONMap{"out": "b.out"},
		},
		{
			AnalysisNodeID: "node-c", NodeID: "c", AnalysisID: 7,
			Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:c", ParamsMD5: "stale", IOSchemaMD5: "io:c",
			ResolvedOutputs: types.JSONMap{"out": "c.out"},
		},
	}
	fixture := newReconcileFixture(t, types.CacheTypeReuseWhenScriptAndParamsUnchanged, persisted...)

	if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	statuses := nodeStatuses(fixture.repo.nodes)
	if statuses["a"] != types.AnalysisNodeStatusReady {
		t.Fatalf("a should be queued for rerun, got %q", statuses["a"])
	}
	for _, nodeID := range []string{"b", "c"} {
		node := fixture.repo.nodes[indexOfNode(fixture.repo.nodes, nodeID)]
		if node.Status != types.AnalysisNodeStatusPending {
			t.Fatalf("%s status = %q, want pending", nodeID, node.Status)
		}
		if node.CacheHit {
			t.Fatalf("%s cache_hit should be cleared", nodeID)
		}
		if len(node.ResolvedOutputs) != 0 {
			t.Fatalf("%s stale outputs should be cleared, got %v", nodeID, node.ResolvedOutputs)
		}
		if node.RerunReason == "" || !strings.Contains(node.RerunReason, "upstream rerun") {
			t.Fatalf("%s rerun_reason = %q, want upstream rerun", nodeID, node.RerunReason)
		}
	}
}

// TestUpstreamRerunResetsDownstreamRegardlessOfStatus pins the broadened
// invalidation: a failed, skipped or stopped dependant is just as stale as a
// done one once its upstream reruns, so it must return to pending instead of
// blocking its own descendants with an outdated terminal status.
func TestUpstreamRerunResetsDownstreamRegardlessOfStatus(t *testing.T) {
	cases := []struct {
		name   string
		status types.AnalysisNodeStatus
	}{
		{name: "failed", status: types.AnalysisNodeStatusFailed},
		{name: "skipped", status: types.AnalysisNodeStatusSkipped},
		{name: "stopped", status: types.AnalysisNodeStatusStopped},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			persisted := []*types.AnalysisNode{
				{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:a", ParamsMD5: "stale", IOSchemaMD5: "io:a"},
				{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: testCase.status, ErrorMessage: "stale failure"},
				{AnalysisNodeID: "node-c", NodeID: "c", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ResolvedOutputs: types.JSONMap{"out": "c.out"}},
			}
			fixture := newReconcileFixture(t, types.CacheTypeReuseWhenScriptAndParamsUnchanged, persisted...)

			if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
				t.Fatalf("reconcile failed: %v", err)
			}

			statuses := nodeStatuses(fixture.repo.nodes)
			if statuses["a"] != types.AnalysisNodeStatusReady {
				t.Fatalf("a should be queued for rerun, got %q", statuses["a"])
			}
			for _, nodeID := range []string{"b", "c"} {
				if statuses[nodeID] != types.AnalysisNodeStatusPending {
					t.Fatalf("%s status = %q, want pending (all=%v)", nodeID, statuses[nodeID], statuses)
				}
				node := fixture.repo.nodes[indexOfNode(fixture.repo.nodes, nodeID)]
				if node.ErrorMessage != "" {
					t.Fatalf("%s stale error_message should be cleared, got %q", nodeID, node.ErrorMessage)
				}
				if len(node.ResolvedOutputs) != 0 {
					t.Fatalf("%s stale outputs should be cleared, got %v", nodeID, node.ResolvedOutputs)
				}
			}
		})
	}
}

// TestUpstreamRerunKeepsInFlightDownstream pins the runtime-owned exception:
// a running dependant must not be rewound while its container is live, even
// though its own descendants are still invalidated.
func TestUpstreamRerunKeepsInFlightDownstream(t *testing.T) {
	persisted := []*types.AnalysisNode{
		{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:a", ParamsMD5: "stale", IOSchemaMD5: "io:a"},
		{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusRunning},
		{AnalysisNodeID: "node-c", NodeID: "c", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ResolvedOutputs: types.JSONMap{"out": "c.out"}},
	}
	fixture := newReconcileFixture(t, types.CacheTypeReuseWhenScriptAndParamsUnchanged, persisted...)

	if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	statuses := nodeStatuses(fixture.repo.nodes)
	if statuses["a"] != types.AnalysisNodeStatusReady {
		t.Fatalf("a should be queued for rerun, got %q", statuses["a"])
	}
	if statuses["b"] != types.AnalysisNodeStatusRunning {
		t.Fatalf("in-flight node b must stay running, got %q", statuses["b"])
	}
	if statuses["c"] != types.AnalysisNodeStatusPending {
		t.Fatalf("descendant c must still be invalidated to pending, got %q", statuses["c"])
	}
}

// TestUnsatisfiedUpstreamDemotesDownstreamRegardlessOfStatus pins the
// derived-readiness invariant when the upstream is already queued (for example
// after a manual node rerun or a crash resume): persisted downstream rows in
// any non-in-flight state are rolled back to pending instead of waiting with a
// stale result.
func TestUnsatisfiedUpstreamDemotesDownstreamRegardlessOfStatus(t *testing.T) {
	persisted := []*types.AnalysisNode{
		{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusReady},
		{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusFailed, ErrorMessage: "stale failure"},
		{AnalysisNodeID: "node-c", NodeID: "c", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ResolvedOutputs: types.JSONMap{"out": "c.out"}},
	}
	fixture := newReconcileFixture(t, types.CacheTypeReuseExistingNode, persisted...)

	if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}

	statuses := nodeStatuses(fixture.repo.nodes)
	if statuses["a"] != types.AnalysisNodeStatusReady {
		t.Fatalf("a should stay queued, got %q", statuses["a"])
	}
	for _, nodeID := range []string{"b", "c"} {
		if statuses[nodeID] != types.AnalysisNodeStatusPending {
			t.Fatalf("%s status = %q, want pending (all=%v)", nodeID, statuses[nodeID], statuses)
		}
		node := fixture.repo.nodes[indexOfNode(fixture.repo.nodes, nodeID)]
		if !strings.Contains(node.RerunReason, upstreamNotSatisfiedReason) {
			t.Fatalf("%s rerun_reason = %q, want %q", nodeID, node.RerunReason, upstreamNotSatisfiedReason)
		}
	}
}

func indexOfNode(nodes []*types.AnalysisNode, nodeID string) int {
	for i, node := range nodes {
		if node.NodeID == nodeID {
			return i
		}
	}
	return -1
}

// TestReconcileDemotesReadyNodeWhenUpstreamIsNotSatisfied pins the
// derived-readiness invariant: a stale ready node must not stay claimable when
// its ancestor is being rerun.
func TestReconcileDemotesReadyNodeWhenUpstreamIsNotSatisfied(t *testing.T) {
	persisted := []*types.AnalysisNode{
		{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusDone, ScriptMD5: "cmd:a", ParamsMD5: "stale", IOSchemaMD5: "io:a"},
		{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusReady},
	}
	fixture := newReconcileFixture(t, types.CacheTypeReuseWhenScriptAndParamsUnchanged, persisted...)

	if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
	statuses := nodeStatuses(fixture.repo.nodes)
	if statuses["a"] != types.AnalysisNodeStatusReady {
		t.Fatalf("a should be queued for rerun, got %q", statuses["a"])
	}
	if statuses["b"] != types.AnalysisNodeStatusPending {
		t.Fatalf("b must be demoted to pending while a reruns, got %q", statuses["b"])
	}
}

// TestReconcileMarksReusedNodesCached pins the rerun marker: a node the cache
// policy keeps becomes cached, while a node this run executed stays done.
func TestReconcileMarksReusedNodesCached(t *testing.T) {
	cases := []struct {
		name      string
		attempted []string
		want      map[string]types.AnalysisNodeStatus
	}{
		{
			name: "inherited successful nodes become cached",
			want: map[string]types.AnalysisNodeStatus{
				"a": types.AnalysisNodeStatusCached,
				"b": types.AnalysisNodeStatusCached,
				"c": types.AnalysisNodeStatusCached,
			},
		},
		{
			name:      "a node executed by this run stays done",
			attempted: []string{"a"},
			want: map[string]types.AnalysisNodeStatus{
				"a": types.AnalysisNodeStatusDone,
				"b": types.AnalysisNodeStatusCached,
				"c": types.AnalysisNodeStatusCached,
			},
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			fixture := newReconcileFixture(t, types.CacheTypeReuseExistingNode,
				&types.AnalysisNode{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusDone},
				&types.AnalysisNode{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusDone},
				&types.AnalysisNode{AnalysisNodeID: "node-c", NodeID: "c", AnalysisID: 7, Status: types.AnalysisNodeStatusDone},
			)
			fixture.reconciler.markReusedAsCached = true
			for _, nodeID := range testCase.attempted {
				fixture.progress.markAttempted(nodeID)
			}

			if err := fixture.reconciler.Reconcile(context.Background(), fixture.progress); err != nil {
				t.Fatalf("reconcile failed: %v", err)
			}
			statuses := nodeStatuses(fixture.repo.nodes)
			for nodeID, want := range testCase.want {
				if statuses[nodeID] != want {
					t.Fatalf("node %s status = %q, want %q (all=%v)", nodeID, statuses[nodeID], want, statuses)
				}
			}
			for _, node := range fixture.repo.nodes {
				if node.Status != types.AnalysisNodeStatusCached {
					continue
				}
				if !node.CacheHit {
					t.Fatalf("cached node %s should have cache_hit=true", node.NodeID)
				}
			}
		})
	}
}

// TestPumpReadyQueueDoesNotClaimAfterFreeze pins the dispatch half of the freeze.
func TestPumpReadyQueueDoesNotClaimAfterFreeze(t *testing.T) {
	ctx := context.Background()
	repo := &stubAnalysisRepo{}
	orchestrator := &Orchestrator{repo: repo}
	runtimeEngine := dagruntime.NewRuntimeEngine(repo)
	pool := dagruntime.NewWorkerPool(nil, 1, 4)

	frozen := &runProgress{aborted: true}
	if err := orchestrator.pumpReadyQueue(ctx, runtimeEngine, 7, frozen, pool, 0); err != nil {
		t.Fatalf("frozen pump failed: %v", err)
	}
	if repo.claims != 0 {
		t.Fatalf("a frozen run must not claim, got %d claims", repo.claims)
	}

	if err := orchestrator.pumpReadyQueue(ctx, runtimeEngine, 7, newRunProgress(), pool, 0); err != nil {
		t.Fatalf("control pump failed: %v", err)
	}
	if repo.claims != 1 {
		t.Fatalf("control pump should claim once, got %d", repo.claims)
	}
}

// TestPumpReadyQueueRespectsFlowLimit verifies the per-analysis in-flight cap.
func TestPumpReadyQueueRespectsFlowLimit(t *testing.T) {
	ctx := context.Background()
	repo := &stubAnalysisRepo{nodes: []*types.AnalysisNode{
		{AnalysisNodeID: "node-a", NodeID: "a", AnalysisID: 7, Status: types.AnalysisNodeStatusReady},
		{AnalysisNodeID: "node-b", NodeID: "b", AnalysisID: 7, Status: types.AnalysisNodeStatusReady},
	}}
	orchestrator := &Orchestrator{repo: repo}
	runtimeEngine := dagruntime.NewRuntimeEngine(repo)
	pool := dagruntime.NewWorkerPool(nil, 4, 8)

	if err := orchestrator.pumpReadyQueue(ctx, runtimeEngine, 7, newRunProgress(), pool, 1); err != nil {
		t.Fatalf("pump failed: %v", err)
	}
	if repo.claims != 1 {
		t.Fatalf("flow limit 1 must allow a single claim, got %d", repo.claims)
	}
	if pool.QueueLen() != 1 {
		t.Fatalf("expected one queued node, got %d", pool.QueueLen())
	}
}

// TestScheduleRetryClearsAttemptedAndRequeues pins the retry path contract.
func TestScheduleRetryClearsAttemptedAndRequeues(t *testing.T) {
	node := failedNode("a")
	node.Retry = 0
	node.MaxRetry = 2
	fixture := newReconcileFixture(t, types.CacheTypeReuseExistingNode, node)
	fixture.progress.markAttempted("a")

	if err := fixture.reconciler.ScheduleRetry(context.Background(), fixture.progress, node); err != nil {
		t.Fatalf("ScheduleRetry failed: %v", err)
	}
	if node.Status != types.AnalysisNodeStatusReady {
		t.Fatalf("node status = %q, want ready", node.Status)
	}
	if node.Retry != 1 {
		t.Fatalf("node retry = %d, want 1", node.Retry)
	}
	if fixture.progress.hasAttemptedFailure(newPassState(fixture.graph, fixture.repo.nodes)) {
		t.Fatal("a scheduled retry must not look like a run-fatal failure")
	}
}

// TestRecoverSetsLeaseStaleHelper sanity-checks lease staleness on a zero timestamp.
func TestIsLeaseStale(t *testing.T) {
	orchestrator := &Orchestrator{opts: defaultOptions().normalise()}
	if !orchestrator.isLeaseStale(&types.AnalysisWorkflow{}) {
		t.Fatal("a zero updated_at should be treated as stale")
	}
	fresh := &types.AnalysisWorkflow{UpdatedAt: time.Now().UTC()}
	if orchestrator.isLeaseStale(fresh) {
		t.Fatal("a fresh updated_at must not be stale")
	}
}
