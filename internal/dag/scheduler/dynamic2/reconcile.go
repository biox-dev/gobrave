package dynamic2

import (
	"context"
	"fmt"
	"strings"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

const (
	// blockedReason explains a node that materialized as skipped because an
	// upstream failed.
	blockedReason = "blocked by failed upstream dependency"
	// abortReason explains a node that was converged without running because the
	// run froze after another node failed.
	abortReason = "aborted after node failure"
	// upstreamNotSatisfiedReason explains a downstream node reset because an
	// upstream stopped being satisfied (still in flight or queued for rerun).
	upstreamNotSatisfiedReason = "upstream node not satisfied"
)

// ReconcileObserver receives the scheduling decisions of one reconcile pass so
// the orchestrator can trace them without the reconciler depending on the trace
// subsystem. All methods may be nil-safe no-ops; a nil observer disables
// observation entirely.
type ReconcileObserver interface {
	NodeCreated(node *types.AnalysisNode)
	NodeDemoted(node *types.AnalysisNode)
	NodeRerun(node *types.AnalysisNode, reason string)
	NodeAborted(node *types.AnalysisNode)
}

// ReconcilerDeps wires the reconciler with its collaborators.
type ReconcilerDeps struct {
	// Analyses is the persistence boundary for analysis nodes.
	Analyses interfaces.AnalysisRepository
	// Workflows resolves script metadata for cache fingerprints.
	Workflows interfaces.WorkflowRepository
	// Analysis is the run being scheduled.
	Analysis *types.AnalysisWorkflow
	// Graph is the compiled template graph.
	Graph *Graph
	// Builder assembles analysis node rows.
	Builder *NodeBuilder
	// Fingerprinter computes run script / params digests for cache decisions.
	Fingerprinter dagruntime.NodeArtifactFingerprinter
	// Policies resolves cache strategies per analysis cache type.
	Policies *dagruntime.CachePolicyRegistry
	// Observer receives scheduling decisions; optional.
	Observer ReconcileObserver
	// MarkReusedAsCached rewrites inherited successful nodes to cached once the
	// cache policy confirms reuse. It is true for a new run and false for crash
	// recovery, so a resumed run keeps the nodes it already completed as done.
	MarkReusedAsCached bool
}

// Reconciler materializes compiled templates into analysis_node rows and
// applies the analysis cache policy.
//
// It holds no scheduling state: every Reconcile pass loads the persisted rows
// and derives readiness from them (see passState), which makes the pass
// idempotent and immune to state drift after reruns, concurrent edits or
// crash-restarts. It is the only component allowed to create nodes.
type Reconciler struct {
	analyses           interfaces.AnalysisRepository
	workflows          interfaces.WorkflowRepository
	analysis           *types.AnalysisWorkflow
	graph              *Graph
	builder            *NodeBuilder
	fingerprinter      dagruntime.NodeArtifactFingerprinter
	policies           *dagruntime.CachePolicyRegistry
	observer           ReconcileObserver
	markReusedAsCached bool
}

// NewReconciler builds a reconciler.
func NewReconciler(deps ReconcilerDeps) *Reconciler {
	return &Reconciler{
		analyses:           deps.Analyses,
		workflows:          deps.Workflows,
		analysis:           deps.Analysis,
		graph:              deps.Graph,
		builder:            deps.Builder,
		fingerprinter:      deps.Fingerprinter,
		policies:           deps.Policies,
		observer:           deps.Observer,
		markReusedAsCached: deps.MarkReusedAsCached,
	}
}

// Reconcile performs one upstream-first pass over the compiled graph.
//
// The pass is a single derived-reconciliation: every template is checked in
// topological order against the persistent rows and only rows that disagree
// with the derived decision are written.
//
//   - Failure freeze comes first: once a node this run dispatched has failed,
//     the run latches aborted and every not-yet-started node is converged to
//     skipped so completion can report the failure instead of livelocking.
//   - A claimable node whose upstream is no longer satisfied is demoted to
//     pending so it cannot overtake an ancestor that is being rerun.
//   - A blocked node (failed upstream) is materialized once as skipped so the
//     completion gate converges; the skip blocks its own dependants through the
//     same derived query on later iterations.
//   - A ready node whose upstreams are satisfied is materialized or evaluated
//     by the cache policy and queued for rerun when its artifacts changed.
func (r *Reconciler) Reconcile(ctx context.Context, progress *runProgress) error {
	if r == nil || r.graph == nil || r.analysis == nil {
		return nil
	}
	if progress == nil {
		progress = newRunProgress()
	}

	persisted, err := r.analyses.ListAnalysisNodesByAnalysisID(ctx, r.analysis.ID)
	if err != nil {
		return fmt.Errorf("list analysis nodes failed: %w", err)
	}
	state := newPassState(r.graph, persisted)

	// Failure freeze outranks every other decision in this pass.
	if progress.aborted || progress.hasAttemptedFailure(state) {
		progress.aborted = true
		return r.abortRemaining(ctx, state)
	}

	newNodes := make([]*types.AnalysisNode, 0)
	for _, nodeID := range r.graph.Order() {
		spec, ok := r.graph.Node(nodeID)
		if !ok {
			continue
		}
		current := state.nodes[nodeID]

		// Derived-readiness invariant: while an upstream is in flight or queued
		// for rerun, every downstream node is stale whatever status it carries
		// (done, cached, cache-hit, ready, failed, skipped, stopped, pending).
		// Resetting it to pending prevents the dispatch pump from claiming stale
		// work and stops the UI from reporting a result produced by the previous
		// upstream generation.
		//
		// Two exceptions:
		//   - in-flight nodes are owned by the runtime and must not be rewound;
		//   - blocked nodes (failed upstream) keep their skipped marker so a
		//     failed branch still converges to a terminal state.
		if current != nil && !isInFlightNode(current) && !state.canRun(nodeID) {
			if state.isBlocked(nodeID) {
				continue
			}
			if !needsPendingReset(current) {
				continue
			}
			if err := r.invalidateDownstreamNode(ctx, state, current, upstreamNotSatisfiedReason); err != nil {
				return err
			}
			continue
		}

		if state.isBlocked(nodeID) {
			if current != nil {
				continue
			}
			node, err := r.materialize(ctx, state, spec, types.AnalysisNodeStatusSkipped, blockedReason)
			if err != nil {
				return err
			}
			newNodes = append(newNodes, node)
			continue
		}

		if !state.canRun(nodeID) {
			// Upstream is still in flight or queued for a rerun: leave the node
			// untouched.
			continue
		}

		if current == nil {
			node, err := r.materialize(ctx, state, spec, types.AnalysisNodeStatusReady, "")
			if err != nil {
				return err
			}
			newNodes = append(newNodes, node)
			continue
		}

		switch current.Status.Canonical() {
		case types.AnalysisNodeStatusRunning, types.AnalysisNodeStatusSubmitted:
			// The runtime owns this node.
			continue
		case types.AnalysisNodeStatusReady:
			if !current.CacheHit {
				// Already queued for execution.
				continue
			}
		}

		probe, decision, err := r.decideExisting(ctx, state, spec, current)
		if err != nil {
			return err
		}
		if !decision.Rerun {
			if err := r.markReusedNodeAsCached(ctx, state, progress, current); err != nil {
				return err
			}
			continue
		}
		if err := r.markReadyForRerun(ctx, state, current, probe, decision.Reason); err != nil {
			return err
		}
	}

	if len(newNodes) == 0 {
		return nil
	}
	if err := r.analyses.CreateAnalysisNodes(ctx, newNodes); err != nil {
		return fmt.Errorf("create analysis nodes failed: %w", err)
	}
	return nil
}

// abortRemaining converges a frozen run without launching anything else.
//
// Templates that were never materialized become skipped, and materialized nodes
// that have not started (pending, or ready without a cache hit) move to skipped.
// In-flight nodes (submitted / running) and ready cache hits are left alone:
// the runtime owns the former, the latter are reusable results.
func (r *Reconciler) abortRemaining(ctx context.Context, state *passState) error {
	newNodes := make([]*types.AnalysisNode, 0)
	for _, nodeID := range r.graph.Order() {
		spec, ok := r.graph.Node(nodeID)
		if !ok {
			continue
		}
		current := state.nodes[nodeID]
		if current == nil {
			node, err := r.materialize(ctx, state, spec, types.AnalysisNodeStatusSkipped, abortReason)
			if err != nil {
				return err
			}
			newNodes = append(newNodes, node)
			continue
		}

		switch current.Status.Canonical() {
		case types.AnalysisNodeStatusPending:
			if err := r.markNodeAborted(ctx, state, current); err != nil {
				return err
			}
		case types.AnalysisNodeStatusReady:
			if current.CacheHit {
				// A cache hit is a reusable result, never claimed.
				continue
			}
			if err := r.markNodeAborted(ctx, state, current); err != nil {
				return err
			}
		}
	}

	if len(newNodes) == 0 {
		return nil
	}
	if err := r.analyses.CreateAnalysisNodes(ctx, newNodes); err != nil {
		return fmt.Errorf("create analysis nodes failed: %w", err)
	}
	return nil
}

// materialize creates the node row for one template and registers it in the
// pass state so later dependants observe it immediately.
//
// No runtime artifacts are produced here on purpose: NodeDispatcher prepares
// run.sh / params.json once at execution, and skipped nodes never execute. The
// digests cache policies compare are captured by the dispatcher after it
// prepares a node.
func (r *Reconciler) materialize(
	ctx context.Context,
	state *passState,
	spec *NodeSpec,
	status types.AnalysisNodeStatus,
	errorMessage string,
) (*types.AnalysisNode, error) {
	scriptID, err := r.resolveScriptPK(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("resolve node script failed: node_id=%s: %w", spec.NodeID, err)
	}

	node, err := r.builder.Materialize(MaterializeRequest{
		Analysis:     r.analysis,
		Spec:         spec,
		ScriptID:     scriptID,
		Status:       status,
		ErrorMessage: errorMessage,
		Incoming:     r.graph.Incoming(spec.NodeID),
		Upstream:     state.nodes,
		Ctx:          ctx,
	})
	if err != nil {
		return nil, err
	}
	state.registerNode(node)
	if r.observer != nil {
		r.observer.NodeCreated(node)
	}
	return node, nil
}

// decideExisting applies the analysis cache policy to a node persisted by a
// previous run and returns the probe payload used to reset it when a rerun is
// required.
func (r *Reconciler) decideExisting(
	ctx context.Context,
	state *passState,
	spec *NodeSpec,
	existing *types.AnalysisNode,
) (*types.AnalysisNode, dagruntime.CacheDecision, error) {
	policy := r.policies.Resolve(r.analysis.CacheType)

	// Policies that do not compare fingerprints decide from the persisted node
	// alone: the decision needs neither the script lookup nor fingerprints.
	if !policy.RequiresFingerprint() {
		decision := policy.Decide(dagruntime.CacheFacts{
			CacheType: r.analysis.CacheType,
			Existing:  existing,
		})
		if !decision.Rerun {
			return existing, decision, nil
		}
		// The rerun reset below persists probe.ResolvedInputs, and the probe is
		// the only step that re-pulls upstream resolved_outputs / output_file_ids
		// into the downstream resolved_inputs (nodebuild.MergeUpstreamInputs).
		// A downstream persisted while its upstream had not succeeded yet (e.g.
		// materialized as skipped after an upstream failure) carries the stale
		// snapshot taken at that moment; resetting it without probing would rerun
		// it against inputs that never received the upstream output. A probe
		// failure degrades to the persisted node: probing must never fail the run.
		probe, err := r.buildProbe(ctx, state, spec, existing)
		if err != nil || probe == nil {
			return existing, decision, nil
		}
		return probe, decision, nil
	}

	probe, err := r.buildProbe(ctx, state, spec, existing)
	if err != nil {
		return nil, dagruntime.CacheDecision{}, err
	}
	if r.fingerprinter == nil {
		return nil, dagruntime.CacheDecision{}, fmt.Errorf("node artifact fingerprinter is not configured")
	}
	if err := r.fingerprinter.Fingerprint(ctx, probe); err != nil {
		return nil, dagruntime.CacheDecision{}, fmt.Errorf("fingerprint node artifacts failed: %w", err)
	}

	decision := policy.Decide(dagruntime.CacheFacts{
		CacheType:        r.analysis.CacheType,
		Existing:         existing,
		ProbeScriptMD5:   probe.ScriptMD5,
		ProbeParamsMD5:   probe.ParamsMD5,
		ProbeIOSchemaMD5: probe.IOSchemaMD5,
	})
	return probe, decision, nil
}

// buildProbe rebuilds the node payload from the freshly compiled template.
func (r *Reconciler) buildProbe(
	ctx context.Context,
	state *passState,
	spec *NodeSpec,
	existing *types.AnalysisNode,
) (*types.AnalysisNode, error) {
	scriptID, err := r.resolveScriptPK(ctx, spec)
	if err != nil {
		return nil, fmt.Errorf("resolve node script failed: node_id=%s: %w", spec.NodeID, err)
	}
	probe := r.builder.Probe(ProbeRequest{
		Analysis: r.analysis,
		Spec:     spec,
		Existing: existing,
		ScriptID: scriptID,
		Incoming: r.graph.Incoming(spec.NodeID),
		Upstream: state.nodes,
		Ctx:      ctx,
	})
	if probe == nil {
		return existing, nil
	}
	return probe, nil
}

// markReusedNodeAsCached rewrites an inherited successful result to cached once
// the cache policy confirms it is reused by this run.
//
// The marker lives here (instead of before scheduling starts) because only the
// policy decision knows whether a node's fingerprints still match: a node whose
// script/params changed is reset to ready instead. Nodes this run claimed are
// skipped so a result produced by the current run stays done.
func (r *Reconciler) markReusedNodeAsCached(
	ctx context.Context,
	state *passState,
	progress *runProgress,
	node *types.AnalysisNode,
) error {
	if r == nil || !r.markReusedAsCached || node == nil || !isValidNodeIdentity(node.AnalysisNodeID) {
		return nil
	}
	switch node.Status.Canonical() {
	case types.AnalysisNodeStatusCached:
		if node.CacheHit {
			return nil
		}
	case types.AnalysisNodeStatusDone:
	case types.AnalysisNodeStatusReady:
		if !node.CacheHit {
			return nil
		}
	default:
		return nil
	}
	if progress.wasAttempted(node.NodeID) {
		return nil
	}
	if err := r.analyses.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
		"status":    types.AnalysisNodeStatusCached.String(),
		"cache_hit": true,
	}); err != nil {
		return fmt.Errorf("mark analysis node cached failed: %w", err)
	}
	node.Status = types.AnalysisNodeStatusCached
	node.CacheHit = true
	if state != nil {
		state.invalidate()
	}
	return nil
}

// markReadyForRerun resets a persisted node so the runtime can claim it again.
func (r *Reconciler) markReadyForRerun(
	ctx context.Context,
	state *passState,
	existing *types.AnalysisNode,
	probe *types.AnalysisNode,
	reason string,
) error {
	if existing == nil || probe == nil {
		return nil
	}
	if !isValidNodeIdentity(existing.AnalysisNodeID) {
		return fmt.Errorf("analysis node identity is required")
	}

	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "node cache invalidated"
	}

	updates := map[string]any{
		"node_name":                probe.Name,
		"sample_id":                probe.SampleID,
		"request_param":            probe.RequestParam,
		"input_hash":               probe.InputHash,
		"script_id":                probe.ScriptID,
		"inputs_patterns":          probe.InputsPatterns,
		"resolved_inputs":          probe.ResolvedInputs,
		"output_patterns":          probe.OutputPatterns,
		"resolved_outputs":         types.JSONMap{},
		"output_file_ids":          types.JSONMap{},
		"status":                   types.AnalysisNodeStatusReady,
		"cache_hit":                false,
		"script_md5":               probe.ScriptMD5,
		"params_md5":               probe.ParamsMD5,
		"io_schema_md5":            probe.IOSchemaMD5,
		"rerun_reason":             reason,
		"error_message":            "",
		"exit_code":                0,
		"duration_seconds":         0,
		"output_validation_errors": types.JSONSlice{},
	}
	if err := r.analyses.UpdateAnalysisNodeByAnalysisNodeID(ctx, existing.AnalysisNodeID, updates); err != nil {
		return fmt.Errorf("reset analysis node for rerun failed: %w", err)
	}

	applyRerunToNode(existing, probe, reason)
	if state != nil {
		// Reset every transitive dependant to pending so the next pass re-evaluates
		if err := r.invalidateReusableDownstream(ctx, state, existing.NodeID, reason); err != nil {
			return err
		}
		state.invalidate()
	}
	if r.observer != nil {
		r.observer.NodeRerun(existing, reason)
	}
	return nil
}

// invalidateReusableDownstream resets every transitive dependant to pending,
// whatever status it carries, clearing its cache-hit flag and produced outputs.
//
// A rerun of an upstream node can change the contents of its outputs even when
// their paths stay the same, so a downstream cache lookup based on the paths
// alone would wrongly reuse a stale result. A failed or skipped dependant is
// equally stale after an upstream rerun: keeping its terminal status would
// block its own descendants until the failed ancestor is revived again.
//
// In-flight nodes (submitted / running / stopping) are skipped because the
// runtime owns them; resetting them would allow a second execution to race a
// live container. Resetting the subtree here makes the next reconcile pass
// re-evaluate each dependant and queue it once its upstream is satisfied again.
func (r *Reconciler) invalidateReusableDownstream(
	ctx context.Context,
	state *passState,
	sourceNodeID string,
	cause string,
) error {
	if r.graph == nil || state == nil {
		return nil
	}

	cause = strings.TrimSpace(cause)
	if cause == "" {
		cause = "upstream node rerun"
	} else {
		cause = "upstream rerun: " + cause
	}

	visited := map[string]bool{strings.TrimSpace(sourceNodeID): true}
	queue := []string{strings.TrimSpace(sourceNodeID)}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		for _, downstreamID := range r.graph.DownstreamNodes(current) {
			if visited[downstreamID] {
				continue
			}
			visited[downstreamID] = true
			queue = append(queue, downstreamID)

			node := state.nodes[downstreamID]
			if node == nil || isInFlightNode(node) || !needsPendingReset(node) {
				continue
			}
			if err := r.invalidateDownstreamNode(ctx, state, node, cause); err != nil {
				return err
			}
		}
	}
	return nil
}

// invalidateDownstreamNode resets one non-in-flight dependant to pending so the
// cache policy re-evaluates it instead of treating the old result as still
// valid.
func (r *Reconciler) invalidateDownstreamNode(
	ctx context.Context,
	state *passState,
	node *types.AnalysisNode,
	reason string,
) error {
	if node == nil || !isValidNodeIdentity(node.AnalysisNodeID) {
		return nil
	}
	if err := r.analyses.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
		"status":                   types.AnalysisNodeStatusPending,
		"cache_hit":                false,
		"resolved_outputs":         types.JSONMap{},
		"output_file_ids":          types.JSONMap{},
		"output_validation_errors": types.JSONSlice{},
		"error_message":            "",
		"exit_code":                0,
		"duration_seconds":         0,
		"rerun_reason":             reason,
	}); err != nil {
		return fmt.Errorf("invalidate downstream node for upstream rerun failed: %w", err)
	}

	node.Status = types.AnalysisNodeStatusPending
	node.CacheHit = false
	node.ResolvedOutputs = types.JSONMap{}
	node.OutputFileIDs = types.JSONMap{}
	node.OutputValidationErrors = types.JSONSlice{}
	node.ErrorMessage = ""
	node.ExitCode = 0
	node.DurationSeconds = 0
	node.RerunReason = reason
	if state != nil {
		state.invalidate()
	}
	if r.observer != nil {
		r.observer.NodeDemoted(node)
	}
	return nil
}

// markNodeAborted converges one not-yet-started node to skipped so a frozen
// run can reach a terminal state.
func (r *Reconciler) markNodeAborted(ctx context.Context, state *passState, node *types.AnalysisNode) error {
	if node == nil || !isValidNodeIdentity(node.AnalysisNodeID) {
		return nil
	}
	if err := r.analyses.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
		"status":           types.AnalysisNodeStatusSkipped,
		"error_message":    abortReason,
		"duration_seconds": 0,
		"exit_code":        0,
	}); err != nil {
		return fmt.Errorf("abort analysis node failed: %w", err)
	}
	node.Status = types.AnalysisNodeStatusSkipped
	node.ErrorMessage = abortReason
	node.DurationSeconds = 0
	node.ExitCode = 0
	if state != nil {
		state.invalidate()
	}
	if r.observer != nil {
		r.observer.NodeAborted(node)
	}
	return nil
}

// ScheduleRetry moves a failed node back to ready and bumps its retry counter.
//
// The node's claim memory is cleared so the next pass does not mistake the
// retry for a permanent failure; the next claim marks it attempted again.
func (r *Reconciler) ScheduleRetry(ctx context.Context, progress *runProgress, node *types.AnalysisNode) error {
	if node == nil {
		return fmt.Errorf("analysis node is nil")
	}
	if !isValidNodeIdentity(node.AnalysisNodeID) {
		return fmt.Errorf("analysis node identity is required")
	}

	attempt := node.Retry + 1
	if err := r.analyses.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
		"status":           types.AnalysisNodeStatusReady,
		"retry":            attempt,
		"cache_hit":        false,
		"error_message":    "",
		"exit_code":        0,
		"duration_seconds": 0,
		"rerun_reason":     retryReason(attempt, node.MaxRetry),
	}); err != nil {
		return fmt.Errorf("schedule node retry failed: %w", err)
	}

	node.Retry = attempt
	node.Status = types.AnalysisNodeStatusReady
	node.CacheHit = false
	node.ErrorMessage = ""
	node.ExitCode = 0
	node.DurationSeconds = 0
	node.RerunReason = retryReason(attempt, node.MaxRetry)
	progress.clearAttempted(node.NodeID)
	return nil
}

// resolveScriptPK translates the compiler emitted component id (spec.ScriptID)
// into the pipeline_components primary key stored in analysis_nodes.script_id.
func (r *Reconciler) resolveScriptPK(ctx context.Context, spec *NodeSpec) (int64, error) {
	if spec == nil {
		return 0, fmt.Errorf("node spec is required")
	}
	componentID := strings.TrimSpace(spec.ScriptID)
	if componentID == "" {
		return 0, fmt.Errorf("node template has no script_id")
	}
	if r.workflows == nil {
		return 0, fmt.Errorf("workflow repository is not configured")
	}

	script, err := r.workflows.GetScriptByScriptID(ctx, r.analysis.ProjectID, componentID)
	if err != nil {
		return 0, fmt.Errorf("load script failed: project_id=%d script_id=%s: %w", r.analysis.ProjectID, componentID, err)
	}
	if script == nil {
		return 0, fmt.Errorf("script %s is not registered in project %d", componentID, r.analysis.ProjectID)
	}
	return script.ID, nil
}

// applyRerunToNode mirrors a rerun reset onto the in-memory node so the rest of
// the pass observes the same state as the database.
func applyRerunToNode(existing *types.AnalysisNode, probe *types.AnalysisNode, reason string) {
	existing.Name = probe.Name
	existing.SampleID = probe.SampleID
	existing.RequestParam = probe.RequestParam
	existing.InputHash = probe.InputHash
	existing.ScriptID = probe.ScriptID
	existing.InputsPatterns = probe.InputsPatterns
	existing.ResolvedInputs = probe.ResolvedInputs
	existing.OutputPatterns = probe.OutputPatterns
	existing.ResolvedOutputs = types.JSONMap{}
	existing.OutputFileIDs = types.JSONMap{}
	existing.Status = types.AnalysisNodeStatusReady
	existing.CacheHit = false
	existing.ScriptMD5 = probe.ScriptMD5
	existing.ParamsMD5 = probe.ParamsMD5
	existing.IOSchemaMD5 = probe.IOSchemaMD5
	existing.RerunReason = reason
	existing.ErrorMessage = ""
	existing.ExitCode = 0
	existing.DurationSeconds = 0
	existing.OutputValidationErrors = types.JSONSlice{}
}
