package dag

import (
	"context"
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// refreshReadyStubRepo implements only the repository methods RefreshReadyStatus
// touches; every other method panics through the embedded nil interface.
type refreshReadyStubRepo struct {
	interfaces.AnalysisRepository

	analysis *types.AnalysisWorkflow
	nodes    []*types.AnalysisNode
	edges    []*types.AnalysisEdge
	updates  map[string]map[string]any
}

func (r *refreshReadyStubRepo) GetAnalysisByID(_ context.Context, _ int64) (*types.AnalysisWorkflow, error) {
	return r.analysis, nil
}

func (r *refreshReadyStubRepo) ListAnalysisNodesByAnalysisID(_ context.Context, _ int64) ([]*types.AnalysisNode, error) {
	return r.nodes, nil
}

func (r *refreshReadyStubRepo) ListAnalysisEdgesByAnalysisID(_ context.Context, _ int64) ([]*types.AnalysisEdge, error) {
	return r.edges, nil
}

func (r *refreshReadyStubRepo) UpdateAnalysisNodeByAnalysisNodeID(_ context.Context, analysisNodeID string, values map[string]any) error {
	if r.updates == nil {
		r.updates = map[string]map[string]any{}
	}
	r.updates[analysisNodeID] = values
	return nil
}

// newRefreshReadyFixture builds upstream(done) -> downstream(pending).
func newRefreshReadyFixture(schedulerMode string) *refreshReadyStubRepo {
	return &refreshReadyStubRepo{
		analysis: &types.AnalysisWorkflow{ID: 1, SchedulerMode: schedulerMode},
		nodes: []*types.AnalysisNode{
			{AnalysisNodeID: "up", NodeID: "up", Status: types.AnalysisNodeStatusDone},
			{AnalysisNodeID: "down", NodeID: "down", Status: types.AnalysisNodeStatusPending},
		},
		edges: []*types.AnalysisEdge{
			{SourceNode: "up", TargetNode: "down", SourceHandle: "out", TargetHandle: "in"},
		},
	}
}

// dynamic2 derives readiness in its own reconciler and must be able to probe a
// pending node (which is where resolved_inputs are rebuilt from the upstream's
// latest output_file_ids) before it is queued. Promoting it here would let the
// reconciler treat it as already queued and dispatch a stale input snapshot.
func TestRefreshReadyStatusSkipsDynamic2(t *testing.T) {
	repo := newRefreshReadyFixture(types.SchedulerModeDynamic2)
	engine := NewRuntimeEngine(repo)

	if err := engine.RefreshReadyStatus(context.Background(), 1); err != nil {
		t.Fatalf("RefreshReadyStatus returned error: %v", err)
	}
	if len(repo.updates) != 0 {
		t.Fatalf("dynamic2 pending node must not be promoted, updates = %#v", repo.updates)
	}
}

// The legacy static scheduler (explicit mode) still relies on this refresh.
func TestRefreshReadyStatusPromotesLegacyDag(t *testing.T) {
	repo := newRefreshReadyFixture(types.SchedulerModeDag)
	engine := NewRuntimeEngine(repo)

	if err := engine.RefreshReadyStatus(context.Background(), 1); err != nil {
		t.Fatalf("RefreshReadyStatus returned error: %v", err)
	}
	update, ok := repo.updates["down"]
	if !ok {
		t.Fatalf("expected downstream node to be promoted, updates = %#v", repo.updates)
	}
	if got, _ := update["status"].(types.AnalysisNodeStatus); got != types.AnalysisNodeStatusReady {
		t.Fatalf("promoted status = %v, want %v", update["status"], types.AnalysisNodeStatusReady)
	}
}

// Rows without a persisted scheduler_mode fall back to the legacy behavior, so
// historical analyses keep working.
func TestRefreshReadyStatusPromotesEmptySchedulerMode(t *testing.T) {
	repo := newRefreshReadyFixture("")
	engine := NewRuntimeEngine(repo)

	if err := engine.RefreshReadyStatus(context.Background(), 1); err != nil {
		t.Fatalf("RefreshReadyStatus returned error: %v", err)
	}
	if _, ok := repo.updates["down"]; !ok {
		t.Fatalf("expected downstream node to be promoted for empty scheduler_mode, updates = %#v", repo.updates)
	}
}
