package dynamic2

import (
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
)

func newTestGraph(t *testing.T) *Graph {
	t.Helper()
	graph, err := NewGraph(1, compiledFixture())
	if err != nil {
		t.Fatalf("NewGraph returned error: %v", err)
	}
	return graph
}

func TestPassStateDerivedReadiness(t *testing.T) {
	graph := newTestGraph(t)
	state := newPassState(graph, nil)

	if !state.canRun("a1") {
		t.Fatal("root node should be runnable")
	}
	if state.canRun("b1") {
		t.Fatal("dependent node must wait for its upstream")
	}
	if state.isBlocked("b1") {
		t.Fatal("dependent node must not be blocked while upstream is pending")
	}
}

func TestPassStateReadsPersistedStatuses(t *testing.T) {
	graph := newTestGraph(t)

	cases := []struct {
		name       string
		upstream   *types.AnalysisNode
		wantCanRun bool
		wantBlock  bool
	}{
		{
			name:       "successful upstream unlocks dependant",
			upstream:   &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusDone},
			wantCanRun: true,
		},
		{
			name:       "cache hit counts as a reusable result",
			upstream:   &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusReady, CacheHit: true},
			wantCanRun: true,
		},
		{
			name:       "running upstream keeps dependant pending",
			upstream:   &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusRunning},
			wantCanRun: false,
		},
		{
			name:       "failed upstream blocks dependant",
			upstream:   &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusFailed},
			wantCanRun: false,
			wantBlock:  true,
		},
		{
			name:       "skipped upstream blocks dependant",
			upstream:   &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusSkipped},
			wantCanRun: false,
			wantBlock:  true,
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			state := newPassState(graph, []*types.AnalysisNode{testCase.upstream})
			if got := state.canRun("b1"); got != testCase.wantCanRun {
				t.Fatalf("canRun(b1) = %v, want %v", got, testCase.wantCanRun)
			}
			if got := state.isBlocked("b1"); got != testCase.wantBlock {
				t.Fatalf("isBlocked(b1) = %v, want %v", got, testCase.wantBlock)
			}
		})
	}
}

func TestPassStateSatisfactionIsTransitive(t *testing.T) {
	graph := newTestGraph(t)
	done := []*types.AnalysisNode{
		{NodeID: "a1", Status: types.AnalysisNodeStatusDone},
		{NodeID: "b1", Status: types.AnalysisNodeStatusDone},
	}
	state := newPassState(graph, done)
	if !state.satisfied("b1") {
		t.Fatal("b1 should be satisfied when its whole chain succeeded")
	}

	// A cache-invalidated ancestor stops its subtree from being satisfied even
	// though the dependant's own row still says done.
	done[0].Status = types.AnalysisNodeStatusReady
	state = newPassState(graph, done)
	if state.satisfied("b1") {
		t.Fatal("b1 must not be satisfied while an ancestor is queued for rerun")
	}
	if state.canRun("b1") {
		t.Fatal("b1 must not be runnable while an ancestor is queued for rerun")
	}
}

func TestRunProgressAttemptedFailure(t *testing.T) {
	graph := newTestGraph(t)
	state := newPassState(graph, []*types.AnalysisNode{
		{NodeID: "a1", Status: types.AnalysisNodeStatusFailed},
	})

	progress := newRunProgress()
	if progress.hasAttemptedFailure(state) {
		t.Fatal("an inherited failure must not count as produced by this run")
	}

	progress.markAttempted("a1")
	if !progress.hasAttemptedFailure(state) {
		t.Fatal("a failed node claimed by this run must trigger the freeze")
	}

	progress.clearAttempted("a1")
	if progress.hasAttemptedFailure(state) {
		t.Fatal("clearing the claim must release the freeze signal (retry path)")
	}
}
