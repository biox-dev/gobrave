package dynamic2

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/trace"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// errRunStopped marks a loop exit caused by a stop request rather than by a
// scheduling failure. The supervisor maps it to the "stopped" status.
var errRunStopped = errors.New("dag run stopped")

// runExecution groups the per-run collaborators of one scheduling loop.
type runExecution struct {
	analysis   *types.AnalysisWorkflow
	graph      *Graph
	progress   *runProgress
	reconciler *Reconciler
}

// execute runs the scheduling loop for one analysis and returns when the run
// completed, failed or was asked to stop.
//
// Loop shape:
//
//	prepare  -> persist edges, build per-run collaborators
//	schedule -> reconcile derived readiness, claim + dispatch ready nodes
//	wait     -> react to runtime events, stop flags and the watchdog ticker
func (o *Orchestrator) execute(
	ctx context.Context,
	analysis *types.AnalysisWorkflow,
	graph *Graph,
	sink *dagruntime.AnalysisEventSink,
	resume bool,
) error {
	if err := o.persistEdges(ctx, graph); err != nil {
		return err
	}

	exec := o.newRunExecution(analysis, graph, !resume)
	if sink == nil {
		// Defensive: without a sink the loop still converges through the watchdog.
		sink = dagruntime.NewAnalysisEventSink()
	}

	runtime := dagruntime.NewRuntimeEngine(o.repo)
	pool := dagruntime.NewWorkerPool(o.dispatcher, o.opts.Workers, o.opts.ReadyQueueSize)
	pool.Start(ctx)
	defer pool.Stop()

	flowLimit := analysis.EffectiveQueueSize()

	if err := exec.reconciler.Reconcile(ctx, exec.progress); err != nil {
		return err
	}
	if err := o.pumpReadyQueue(ctx, runtime, analysis.ID, exec.progress, pool, flowLimit); err != nil {
		return err
	}

	stopTicker := time.NewTicker(o.opts.StopCheckInterval)
	defer stopTicker.Stop()
	watchdog := time.NewTicker(o.opts.WatchdogInterval)
	defer watchdog.Stop()

	for {
		done, err := o.isRunComplete(ctx, analysis.ID, graph, runtime, pool)
		if err != nil {
			return err
		}
		if done {
			return nil
		}

		select {
		case <-ctx.Done():
			// Cancellation always means "stop asked", never "run finished".
			return errRunStopped
		case <-stopTicker.C:
			if stopping, err := o.stopRequested(ctx, analysis.ID); err == nil && stopping {
				return errRunStopped
			}
		case <-watchdog.C:
			// Safety net: a dropped event can never stall the run.
			if err := o.reconcileAndPump(ctx, runtime, analysis.ID, exec, pool, flowLimit); err != nil {
				return err
			}
		case evt := <-sink.Events():
			o.traceNodeEvent(ctx, analysis.ID, evt)
			// A dirty buffer means events may have been lost, so the pass must run
			// even for a running transition that cannot change readiness.
			dirty := sink.ConsumeDirty()
			if isNodeRunningEvent(evt) && !dirty {
				continue
			}
			if err := o.handleNodeEvent(ctx, exec, evt); err != nil {
				return err
			}
			if err := o.reconcileAndPump(ctx, runtime, analysis.ID, exec, pool, flowLimit); err != nil {
				return err
			}
		case <-sink.Wake():
			// Event buffer overflowed: reconcile immediately instead of waiting
			// for the watchdog tick.
			_ = sink.ConsumeDirty()
			if err := o.reconcileAndPump(ctx, runtime, analysis.ID, exec, pool, flowLimit); err != nil {
				return err
			}
		}
	}
}

// newRunExecution builds the per-run collaborators.
func (o *Orchestrator) newRunExecution(analysis *types.AnalysisWorkflow, graph *Graph, markReusedAsCached bool) *runExecution {
	return &runExecution{
		analysis: analysis,
		graph:    graph,
		progress: newRunProgress(),
		reconciler: NewReconciler(ReconcilerDeps{
			Analyses:           o.repo,
			Workflows:          o.workflowRepo,
			Analysis:           analysis,
			Graph:              graph,
			Builder:            NewNodeBuilder(o.requestParser),
			Fingerprinter:      o.fingerprinter,
			Policies:           o.opts.CachePolicies,
			Observer:           o,
			MarkReusedAsCached: markReusedAsCached,
		}),
	}
}

// reconcileAndPump runs one derived reconcile pass followed by one dispatch pass.
func (o *Orchestrator) reconcileAndPump(
	ctx context.Context,
	runtime *dagruntime.RuntimeEngine,
	analysisID int64,
	exec *runExecution,
	pool *dagruntime.WorkerPool,
	flowLimit int,
) error {
	if err := exec.reconciler.Reconcile(ctx, exec.progress); err != nil {
		return err
	}
	return o.pumpReadyQueue(ctx, runtime, analysisID, exec.progress, pool, flowLimit)
}

// handleNodeEvent applies optional in-place retry to a failed node.
//
// Retries are attempted before the failure freeze is evaluated: scheduling the
// retry clears the node's claim memory, so the next reconcile pass sees it as a
// ready node instead of a run-fatal failure. When the retry budget is exhausted
// the failure stays attempted and the next reconcile pass freezes the run.
func (o *Orchestrator) handleNodeEvent(ctx context.Context, exec *runExecution, evt dagruntime.RuntimeEvent) error {
	if strings.TrimSpace(evt.Name) != dagruntime.EventNodeFailed {
		return nil
	}
	node, err := o.repo.GetAnalysisNodeByID(ctx, evt.AnalysisNodeID)
	if err != nil || node == nil {
		return nil
	}
	if !o.opts.Retry.ShouldRetry(node) {
		return nil
	}
	if err := exec.reconciler.ScheduleRetry(ctx, exec.progress, node); err != nil {
		logger.Warnf(ctx, "[Dynamic2DagOrchestrator] schedule retry failed, analysis_id=%d node_id=%s err=%v",
			evt.AnalysisID, node.NodeID, err)
		return nil
	}
	logger.Infof(ctx, "[Dynamic2DagOrchestrator] retrying node, analysis_id=%d node_id=%s attempt=%d/%d",
		evt.AnalysisID, node.NodeID, node.Retry, node.MaxRetry)
	return nil
}

// countFlowInflightNodes counts the nodes currently occupying a flow slot:
// submitted (claimed, waiting for a container), running, and stopping.
func countFlowInflightNodes(snapshot *dagruntime.RuntimeSnapshot) int {
	if snapshot == nil {
		return 0
	}
	return snapshot.StatusCount[types.AnalysisNodeStatusSubmitted] +
		snapshot.StatusCount[types.AnalysisNodeStatusRunning] +
		snapshot.StatusCount[types.AnalysisNodeStatusStopping]
}

// pumpReadyQueue claims ready nodes and hands them straight to the worker pool.
//
// There is deliberately no intermediate ready-queue goroutine: a claim is a
// persisted ready -> submitted transition, so a claimed node must land in the
// pool in the same step. Dispatching from the goroutine that owns pool.Stop()
// also means an enqueue can never race with the pool being closed.
//
// flowLimit caps the nodes of this analysis that may be in flight at once
// (analysis.EffectiveQueueSize()); remaining ready nodes wait for a completion
// event to free a slot. The pool queue capacity is the claim-ahead backpressure.
func (o *Orchestrator) pumpReadyQueue(
	ctx context.Context,
	runtime *dagruntime.RuntimeEngine,
	analysisID int64,
	progress *runProgress,
	pool *dagruntime.WorkerPool,
	flowLimit int,
) error {
	if progress != nil && progress.aborted {
		// After the failure freeze the run launches nothing else: nodes already
		// claimed stay in flight and the rest was converged by the reconciler.
		return nil
	}

	inflight := 0
	if flowLimit > 0 {
		snapshot, err := runtime.GetSnapshot(ctx, analysisID)
		if err != nil {
			return fmt.Errorf("read runtime snapshot failed: %w", err)
		}
		inflight = countFlowInflightNodes(snapshot)
	}

	for claimed := 0; claimed < pool.Cap(); claimed++ {
		if pool.QueueLen() >= pool.Cap() {
			return nil
		}
		if flowLimit > 0 && inflight >= flowLimit {
			return nil
		}
		node, err := runtime.ClaimNextReadyNode(ctx, analysisID)
		if err != nil {
			return fmt.Errorf("claim ready node failed: %w", err)
		}
		if node == nil {
			return nil
		}
		inflight++
		// The claim is what makes this node "this run's work"; recording it before
		// the handoff lets the next reconcile pass tell a failure produced by this
		// run apart from one inherited from a previous run.
		progress.markAttempted(node.NodeID)
		o.traceNodeSubmit(node)
		o.publisher.PublishNode(dagruntime.EventNodeSubmitted, analysisID, node.NodeID, node.ID)
		if !pool.EnqueueWait(ctx, node.ID) {
			// ctx was cancelled while handing the node over. It stays claimed
			// (submitted) and is rolled back by prepareNodesForResume on restart.
			o.traceSubmitCancelled(node)
			return nil
		}
	}
	return nil
}

// isRunComplete reports whether no further work can be produced for this run.
func (o *Orchestrator) isRunComplete(
	ctx context.Context,
	analysisID int64,
	graph *Graph,
	runtime *dagruntime.RuntimeEngine,
	pool *dagruntime.WorkerPool,
) (bool, error) {
	if graph != nil && graph.Len() == 0 {
		return true, nil
	}
	snapshot, err := runtime.GetSnapshot(ctx, analysisID)
	if err != nil {
		return false, fmt.Errorf("read runtime snapshot failed: %w", err)
	}
	if graph != nil && snapshot.TotalNodes < graph.Len() {
		return false, nil
	}
	if !snapshot.IsFinished {
		return false, nil
	}
	if pool.QueueLen() > 0 {
		return false, nil
	}
	if failed := snapshot.StatusCount[types.AnalysisNodeStatusFailed]; failed > 0 {
		return true, fmt.Errorf("%d dynamic dag node(s) failed", failed)
	}
	return true, nil
}

// resetForRerun clears persisted runtime rows when the analysis cache policy
// asks for a full graph reset (rerun_all).
//
// It asks the shared policy registry so "what a cache type means" keeps exactly
// one definition across schedulers.
func (o *Orchestrator) resetForRerun(ctx context.Context, analysis *types.AnalysisWorkflow) error {
	if analysis == nil || !o.opts.CachePolicies.ShouldResetGraph(analysis.CacheType) {
		return nil
	}
	o.traceCacheReset(analysis.ID, analysis.CacheType)
	err := o.repo.WithTransaction(ctx, func(tx interfaces.AnalysisRepository) error {
		if err := tx.DeleteAnalysisNodesByAnalysisID(ctx, analysis.ID); err != nil {
			return err
		}
		return tx.DeleteAnalysisEdgesByAnalysisID(ctx, analysis.ID)
	})
	if err != nil {
		return fmt.Errorf("reset cached analysis rows failed: %w", err)
	}
	return nil
}

// persistEdges replaces the persisted edge set with the compiled topology.
func (o *Orchestrator) persistEdges(ctx context.Context, graph *Graph) error {
	if graph == nil {
		return nil
	}
	if err := o.repo.DeleteAnalysisEdgesByAnalysisID(ctx, graph.AnalysisID); err != nil {
		return fmt.Errorf("delete analysis edges failed: %w", err)
	}
	if err := o.repo.CreateAnalysisEdges(ctx, graph.AnalysisEdges()); err != nil {
		return fmt.Errorf("create analysis edges failed: %w", err)
	}
	return nil
}

// stopRequested checks the persisted stop flags set by the control API.
func (o *Orchestrator) stopRequested(ctx context.Context, analysisID int64) (bool, error) {
	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return false, err
	}
	if analysis == nil {
		return false, nil
	}
	status := normaliseStatus(analysis.JobStatus)
	return status == types.AnalysisStatusStopping || status == types.AnalysisStatusStopped, nil
}

// traceRunEnd records the terminal outcome of a run when tracing is enabled.
func (o *Orchestrator) traceRunEnd(analysisID int64, status string, runErr error) {
	o.trace(analysisID, trace.New(trace.LevelInfo, traceEventRunEnd).
		Set(trace.ColumnStatus, status).
		SetError(runErr))
}
