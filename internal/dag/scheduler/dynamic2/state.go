package dynamic2

import (
	"strings"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
)

// normaliseStatus lowercases and trims a persisted node status.
func normaliseStatus(status string) string {
	return strings.ToLower(strings.TrimSpace(status))
}

// isSuccessNode reports whether the node holds a reusable successful result.
//
// A node that is still "ready" but flagged as a cache hit represents a reused
// result from a previous run, so it counts as successful for input propagation
// and readiness.
func isSuccessNode(node *types.AnalysisNode) bool {
	if node == nil {
		return false
	}
	status := node.Status.Canonical()
	if status == types.AnalysisNodeStatusReady && node.CacheHit {
		return true
	}
	return dagruntime.IsSuccessStatus(status)
}

// isInFlightNode reports whether the runtime owns the node's execution.
//
// Submitted, running and stopping nodes must never be rewound to pending by
// reconciliation: doing so would allow a second execution to race a live
// container.
func isInFlightNode(node *types.AnalysisNode) bool {
	if node == nil {
		return false
	}
	switch node.Status.Canonical() {
	case types.AnalysisNodeStatusSubmitted,
		types.AnalysisNodeStatusRunning,
		types.AnalysisNodeStatusStopping:
		return true
	default:
		return false
	}
}

// needsPendingReset reports whether a non-in-flight node still carries state
// that must be cleared when it is rolled back to an unsatisfied upstream.
func needsPendingReset(node *types.AnalysisNode) bool {
	if node == nil {
		return false
	}
	if node.Status.Canonical() != types.AnalysisNodeStatusPending {
		return true
	}
	if node.CacheHit || node.ErrorMessage != "" || node.ExitCode != 0 || node.DurationSeconds != 0 {
		return true
	}
	return len(node.ResolvedOutputs) > 0 || len(node.OutputFileIDs) > 0 || len(node.OutputValidationErrors) > 0
}

// isTerminalNode reports whether the node can no longer change on its own.
func isTerminalNode(node *types.AnalysisNode) bool {
	if node == nil {
		return false
	}
	if isSuccessNode(node) {
		return true
	}
	return dagruntime.IsTerminalStatus(node.Status.Canonical())
}

// isFailedNode reports whether a node ended without a reusable result.
//
// Terminal non-success statuses (failed / skipped / stopped) are exactly the
// ones that block every transitive dependant.
func isFailedNode(node *types.AnalysisNode) bool {
	if node == nil {
		return false
	}
	status := node.Status.Canonical()
	if status == "" || status == types.AnalysisNodeStatusPending {
		return false
	}
	return dagruntime.IsTerminalStatus(status) && !isSuccessNode(node)
}

// hasFailedStatus reports a hard execution failure of one node.
//
// It is deliberately narrower than isFailedNode: stopped and skipped are also
// terminal without a reusable result and must block dependants, but they must
// not freeze a run.
func hasFailedStatus(node *types.AnalysisNode) bool {
	return node.Status.Canonical() == types.AnalysisNodeStatusFailed
}

// runProgress is the only scheduling memory a run keeps outside the database.
//
// It exists to tell a failure produced by this run apart from one inherited
// from a previous run: an inherited failure is still the cache policy's
// business (a rerun may revive it), while a failure produced by this run
// freezes the run so it converges to failed instead of livelocking.
//
// It is only touched by the run loop goroutine, so it needs no locking.
type runProgress struct {
	attempted map[string]bool
	aborted   bool
}

// newRunProgress creates empty progress for one run.
func newRunProgress() *runProgress {
	return &runProgress{attempted: make(map[string]bool)}
}

// markAttempted records that this run claimed nodeID for execution.
//
// It is called at claim time, which is the latest moment still guaranteed to
// precede any execution of the node: the run loop is single-threaded.
func (p *runProgress) markAttempted(nodeID string) {
	if p == nil {
		return
	}
	if p.attempted == nil {
		p.attempted = make(map[string]bool)
	}
	p.attempted[strings.TrimSpace(nodeID)] = true
}

// clearAttempted releases nodeID from this run's ownership memory, used when a
// retry hands the node back to the scheduler.
func (p *runProgress) clearAttempted(nodeID string) {
	if p == nil {
		return
	}
	delete(p.attempted, strings.TrimSpace(nodeID))
}

// wasAttempted reports whether nodeID was claimed by this run.
func (p *runProgress) wasAttempted(nodeID string) bool {
	if p == nil {
		return false
	}
	return p.attempted[strings.TrimSpace(nodeID)]
}

// hasAttemptedFailure reports whether a node this run dispatched came back
// failed. Failures inherited from a previous run are excluded on purpose.
func (p *runProgress) hasAttemptedFailure(state *passState) bool {
	if p == nil || state == nil {
		return false
	}
	for nodeID := range p.attempted {
		if hasFailedStatus(state.nodes[nodeID]) {
			return true
		}
	}
	return false
}

// passState is the derived readiness view over the persisted nodes of one
// reconcile pass.
//
// Every readiness query is a pure function of the persisted rows and the
// compiled graph. Memoisation is safe because the pass walks nodes in
// topological order and invalidates its caches after every mutation.
type passState struct {
	graph *Graph
	nodes map[string]*types.AnalysisNode

	satisfiedCache map[string]bool
	blockedCache   map[string]bool

	satisfying map[string]bool
	visiting   map[string]bool
}

// newPassState builds the view from persisted analysis_node rows.
func newPassState(graph *Graph, persisted []*types.AnalysisNode) *passState {
	nodes := make(map[string]*types.AnalysisNode, len(persisted))
	for _, node := range persisted {
		if node == nil {
			continue
		}
		nodeID := strings.TrimSpace(node.NodeID)
		if nodeID == "" {
			continue
		}
		nodes[nodeID] = node
	}
	return &passState{
		graph:          graph,
		nodes:          nodes,
		satisfiedCache: make(map[string]bool),
		blockedCache:   make(map[string]bool),
		satisfying:     make(map[string]bool),
		visiting:       make(map[string]bool),
	}
}

// registerNode adds a freshly materialized node to the view.
func (s *passState) registerNode(node *types.AnalysisNode) {
	if s == nil || node == nil {
		return
	}
	nodeID := strings.TrimSpace(node.NodeID)
	if nodeID == "" {
		return
	}
	s.nodes[nodeID] = node
	s.invalidate()
}

// invalidate drops memoised derived answers after a mutation.
func (s *passState) invalidate() {
	if s == nil {
		return
	}
	clear(s.satisfiedCache)
	clear(s.blockedCache)
}

// satisfied reports whether nodeID has a result a dependant may consume now.
//
// Satisfaction is transitive: the node itself must be reusable (successful or
// ready cache hit) AND every upstream must be satisfied too. Flipping an
// ancestor back to ready therefore invalidates its whole subtree without any
// explicit re-arm pass.
func (s *passState) satisfied(nodeID string) bool {
	nodeID = strings.TrimSpace(nodeID)
	if value, ok := s.satisfiedCache[nodeID]; ok {
		return value
	}
	if !isSuccessNode(s.nodes[nodeID]) {
		s.satisfiedCache[nodeID] = false
		return false
	}
	if s.satisfying[nodeID] {
		// Defensive: a malformed cyclic graph is treated as not satisfied.
		return false
	}
	s.satisfying[nodeID] = true
	defer delete(s.satisfying, nodeID)

	for _, upstream := range s.graph.UpstreamDependencies(nodeID) {
		if !s.satisfied(upstream) {
			s.satisfiedCache[nodeID] = false
			return false
		}
	}
	s.satisfiedCache[nodeID] = true
	return true
}

// isBlocked reports whether any upstream of nodeID failed, directly or
// transitively, in which case nodeID can never run.
func (s *passState) isBlocked(nodeID string) bool {
	nodeID = strings.TrimSpace(nodeID)
	if value, ok := s.blockedCache[nodeID]; ok {
		return value
	}
	if s.visiting[nodeID] {
		// Defensive: a malformed cyclic graph is treated as not blocked.
		return false
	}
	s.visiting[nodeID] = true
	defer delete(s.visiting, nodeID)

	blocked := false
	for _, upstream := range s.graph.UpstreamDependencies(nodeID) {
		if s.failedOrBlocked(upstream) {
			blocked = true
			break
		}
	}
	s.blockedCache[nodeID] = blocked
	return blocked
}

// failedOrBlocked reports whether nodeID itself failed or is blocked.
func (s *passState) failedOrBlocked(nodeID string) bool {
	nodeID = strings.TrimSpace(nodeID)
	if isFailedNode(s.nodes[nodeID]) {
		return true
	}
	return s.isBlocked(nodeID)
}

// canRun reports whether every upstream of nodeID is satisfied and none is
// blocked. It is the derived definition of "ready".
func (s *passState) canRun(nodeID string) bool {
	nodeID = strings.TrimSpace(nodeID)
	if s.isBlocked(nodeID) {
		return false
	}
	for _, upstream := range s.graph.UpstreamDependencies(nodeID) {
		if !s.satisfied(upstream) {
			return false
		}
	}
	return true
}
