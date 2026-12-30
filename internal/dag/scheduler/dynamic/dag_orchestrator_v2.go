package dynamic

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/compiler"
	"github.com/biox-dev/gobrave/internal/dag/trace"
	"github.com/biox-dev/gobrave/internal/event"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/google/uuid"
)

const (
	// dynamicV2LeaseTTL is the staleness window for the DB running lease.
	// If updated_at is older than now-TTL, a new scheduler instance may take over.
	dynamicV2LeaseTTL = 90 * time.Second
	// dynamicV2Heartbeat is the interval for lease renewal while a run is active.
	dynamicV2Heartbeat = 15 * time.Second
	// dynamicV2DispatchQueueSize bounds both the worker pool queue and how many
	// nodes a single dispatch round may claim ahead of the workers.
	dynamicV2DispatchQueueSize = 64
	// dynamicV2StopCheckInterval is a lightweight stop-flag probe cadence.
	dynamicV2StopCheckInterval = 1 * time.Second
	// dynamicV2WatchdogInterval is a safety net in case runtime events are dropped.
	dynamicV2WatchdogInterval = 5 * time.Second
	// dynamicAbortReason is written on every node the failure freeze converges
	// without running, so a skipped node is traceable to the failure freeze and not
	// mistaken for a user stop or an unsatisfied dependency.
	dynamicAbortReason = "aborted after node failure"
)

// dynamicDagOrchestratorV2 provides a Nextflow-like dynamic materialization path
// on top of existing analysis/analysis_node tables.
//
// Design goals:
// 1) Keep existing JSON dag_definition contract.
// 2) Avoid changing legacy scheduler path.
// 3) Materialize analysis_node instances lazily when upstream data is ready.
// 4) Reuse existing RuntimeEngine + Dispatcher + Executors for long-term stability.
type dynamicDagOrchestratorV2 struct {
	// repo is the main persistence boundary for analysis, nodes, and edges.
	repo interfaces.AnalysisRepository
	// workflowRepo is used by runtime preparer/dispatcher for script/runtime metadata.
	workflowRepo interfaces.WorkflowRepository
	// workflowService rebuilds the DAG definition during recovery, using the same
	// source as the submit handler so recovered templates match the original run.
	workflowService interfaces.WorkflowService
	// containerRepo lets recovery tell nodes whose container is still alive (and must
	// therefore not be re-dispatched) apart from nodes abandoned by a crashed process.
	containerRepo interfaces.ContainerRepository
	// dispatcher is the DI-injected node dispatcher that performs actual node execution.
	dispatcher *dagruntime.NodeDispatcher
	// nodeStopper 是所有调度器共享的「停止节点」实现（闩锁 stopping + 停容器 + 兜底收敛），
	// 避免每个调度器各写一遍停止语义。
	nodeStopper *dagruntime.NodeStopSweeper
	// fingerprinter predicts the runtime artifacts (run.sh / params.json) of a
	// persisted node so the md5 cache policies can decide whether it is reusable.
	//
	// The scheduler deliberately does not hold a runtime preparer: preparing a node
	// for execution (including output cleanup) belongs to NodeDispatcher, and sharing
	// that capability here made every node pay for two preparations per run - one to
	// fingerprint, one to execute. Fingerprinting is now limited to the cache probe,
	// which is the only place a digest is actually needed to make a decision.
	fingerprinter dagruntime.NodeArtifactFingerprinter
	// cachePolicies resolves the analysis.cache_type strategy that decides whether
	// a node persisted by a previous run must be rerun. The registry is stateless
	// and shared with the other schedulers (internal/dag), so it is built here
	// instead of being injected by the DI container.
	cachePolicies *dagruntime.CachePolicyRegistry
	// bus emits runtime events using the existing event pipeline.
	bus event.Bus

	// requestParser optionally turns a SelectAssay input's original request form into
	// the structured resolved_inputs recipe at materialization / probe time (the
	// pull-side counterpart of the removed push propagation). nil skips parsing.
	requestParser dagruntime.NodeRequestParser

	// registry is the process-wide running registry injected by the container and
	// shared with the other schedulers, so "is this analysis running in this
	// process?" has exactly one answer for duplicate-run checks and stop state.
	registry *dagruntime.RunningRegistry

	// completions wakes WaitForAnalysis waiters after the terminal job_status is
	// persisted. It is shared by every scheduler through the container.
	completions *dagruntime.AnalysisCompletionWaiter

	// router is the process-wide runtime event subscriber injected by the
	// container. Each run registers its own analysis-scoped sink instead of
	// subscribing to the bus directly, so concurrent runs never add subscribers.
	router *dagruntime.EventRouter

	// traces holds the append-only run trace of every live run, keyed by analysis
	// id (see trace.go). It is created lazily through traceRegistry so an
	// orchestrator assembled directly - as the tests do - still works.
	traces *trace.Registry[int64]

	// mu guards the lazily initialised state above. It is deliberately not a run
	// lock: run state lives in the database, so this mutex only has to make the
	// trace registry visible to concurrent runs.
	mu sync.Mutex
}

// NewDynamicDagOrchestratorV2 wires a standalone dynamic scheduler entrypoint.
// It is intentionally separate from the legacy orchestrator to keep rollout safe.
//
// registry and router are process-wide singletons owned by the DI container:
// the router is subscribed to the bus exactly once there (event.Bus has no
// Unsubscribe, so a per-orchestrator subscription would leak a subscriber), and
// the shared registry keeps duplicate-run and stop lookups consistent across
// schedulers.
//
// fingerprinter is the only artifact-producing dependency of the scheduler and is
// used solely to probe cache candidates (see NodeArtifactFingerprinter).
func NewDynamicDagOrchestratorV2(
	repo interfaces.AnalysisRepository,
	workflowRepo interfaces.WorkflowRepository,
	workflowService interfaces.WorkflowService,
	containerRepo interfaces.ContainerRepository,
	dispatcher *dagruntime.NodeDispatcher,
	fingerprinter dagruntime.NodeArtifactFingerprinter,
	registry *dagruntime.RunningRegistry,
	router *dagruntime.EventRouter,
	bus event.Bus,
	requestParser dagruntime.NodeRequestParser,
	completionHub *dagruntime.AnalysisCompletionHub,
) interfaces.DagOrchestrator {
	return &dynamicDagOrchestratorV2{
		repo:            repo,
		workflowRepo:    workflowRepo,
		workflowService: workflowService,
		containerRepo:   containerRepo,
		dispatcher:      dispatcher,
		nodeStopper:     dagruntime.NewNodeStopSweeper(repo, dispatcher, containerRepo),
		fingerprinter:   fingerprinter,
		cachePolicies:   dagruntime.NewCachePolicyRegistry(),
		bus:             bus,
		registry:        registry,
		router:          router,
		requestParser:   requestParser,
		completions:     dagruntime.NewAnalysisCompletionWaiter(completionHub, repo),
		traces:          trace.NewRegistry[int64](),
	}
}

// Name implements interfaces.DagOrchestrator. It is the persisted
// analysis.scheduler_mode value and the registry key for this scheduler.
func (o *dynamicDagOrchestratorV2) Name() string { return types.SchedulerModeDynamic }

// PersistsGraphOnSave implements interfaces.DagOrchestrator: the dynamic
// scheduler materializes analysis nodes at runtime, so no graph is persisted at
// save time.
func (o *dynamicDagOrchestratorV2) PersistsGraphOnSave() bool { return false }

// StartAsync implements interfaces.DagOrchestrator and starts a dynamic DAG run
// in the background, returning immediately.
//
// High-level flow:
// 1) Validate analysis id and prevent duplicate local starts.
// 2) Acquire DB running lease (cross-instance guard).
// 3) Compile templates from current JSON dag_definition.
// 4) Register running state + heartbeat renewer.
// 5) Spawn run loop goroutine that performs dynamic materialization and dispatch.
func (o *dynamicDagOrchestratorV2) StartAsync(ctx context.Context, analysisID int64, parseAnalysisResult map[string]any, dagDefinition map[string]any) error {
	return o.startAsyncV2(ctx, analysisID, parseAnalysisResult, dagDefinition, false)
}

// WaitForAnalysis implements interfaces.DagOrchestrator and blocks until the run
// reaches a terminal state, waking up on the shared completion hub instead of
// polling the database.
func (o *dynamicDagOrchestratorV2) WaitForAnalysis(ctx context.Context, analysisID int64) (string, error) {
	return o.completions.Wait(ctx, analysisID)
}

// startAsyncV2 is the single entry shared by fresh submissions (resume=false) and
// crash recovery (resume=true), so both paths keep identical lease and sink semantics.
//
// resume=true means "adopt an analysis that already exists":
//   - prepareAnalysisForCacheRerun is skipped. Otherwise CacheTypeRerunAll would delete
//     every existing node and turn a restart into a full rerun from scratch.
//   - After winning the lease, in-flight nodes abandoned by the crashed process are
//     rolled back so they can be dispatched again.
func (o *dynamicDagOrchestratorV2) startAsyncV2(ctx context.Context, analysisID int64, parseAnalysisResult map[string]any, dagDefinition map[string]any, resume bool) error {
	if analysisID <= 0 {
		return fmt.Errorf("analysis_id is required")
	}
	if o.registry.IsRunning(analysisID) {
		// Already running in this process.
		return nil
	}

	now := time.Now().UTC()
	locked, err := o.repo.TryMarkAnalysisRunning(ctx, analysisID, now, now.Add(-dynamicV2LeaseTTL))
	if err != nil {
		return err
	}
	if !locked {
		// Lease is already held by another active scheduler.
		// Returning here is also what protects a live run's node states from being rewritten.
		return nil
	}

	// The analysis row is the source of both the trace destination (TraceFile is
	// hydrated from the workspace directory) and the cache policy inputs, so it is
	// read once here - before anything that can fail - and reused below.
	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return o.failStart(analysisID, "load analysis failed", err)
	}

	// The trace opens before the first scheduling decision is taken, so a run that
	// never reaches its loop (cache preparation, compile) still explains itself.
	o.openRunTrace(analysis, resume)

	// Register the analysis-scoped sink before the first event is published so no
	// runtime event for this run can be observed without a sink. The filter keeps
	// this loop's own echoes (node.submitted, dag.*) and the node.state_changed
	// noise out of the sink, while still delivering the node lifecycle events the
	// trace records - see nodeTraceFilter.
	sink := o.router.RegisterWithFilter(analysisID, nodeTraceFilter)

	o.publishDagRuntimeEvent(dagruntime.EventDagStarted, analysisID, nil)

	if resume {
		// In-flight nodes left by the crashed process are neither re-dispatchable nor
		// terminal, so they would deadlock the graph. They must be rolled back first.
		if err := o.prepareNodesForResume(ctx, analysisID); err != nil {
			return o.failStart(analysisID, "prepare nodes for resume failed", err)
		}
	} else if err := o.prepareAnalysisForCacheRerun(ctx, analysis); err != nil {
		return o.failStart(analysisID, "prepare cached analysis rerun failed", err)
	}

	compiled, err := compiler.BuildRuntimeTasks(analysisID, dynamicCloneAnyMap(parseAnalysisResult), dynamicAnalysisRequestParam(analysis), dynamicCloneAnyMap(dagDefinition))
	if err != nil {
		// Compile failure is terminal for current submission; mark analysis failed.
		return o.failStart(analysisID, "compile runtime dag for dynamic v2 failed", err)
	}

	nodeTemplates := dynamicToMapSlice(compiled["analysis_nodes"])
	edgeRows := dynamicToMapSlice(compiled["analysis_edges"])

	runCtx, runCancel := context.WithCancel(context.Background())
	o.registry.Register(&dagruntime.RunningEntry{
		AnalysisID:     analysisID,
		TaskName:       "dag-v2-run-" + fmt.Sprint(analysisID),
		MaxConcurrency: 1,
		QueueSize:      analysis.EffectiveQueueSize(),
		PollIntervalMs: 500,
		Status:         types.AnalysisStatusRunning,
		Cancel:         runCancel,
	})

	heartbeatStop := make(chan struct{})
	// Lease renewer runs independently of dispatch loop.
	go o.renewRunningLease(analysisID, heartbeatStop)

	go func() {
		// Ensure the trace, heartbeat, sink and context are cleaned up no matter how
		// the run exits. Defers run in reverse order, so registering the trace close
		// first makes it run last and guarantees the file is still open while the rest
		// of the cleanup reports its outcome. Among the others the sink is retired
		// last: late events (for example from deferred container completions) are then
		// safely discarded instead of leaking a subscriber.
		defer o.closeRunTrace(analysisID)
		defer o.router.Unregister(analysisID)
		defer close(heartbeatStop)
		defer runCancel()
		finalStatus := types.AnalysisStatusFinished
		var finalErr error
		if err := o.runDynamicLoop(runCtx, analysisID, sink, nodeTemplates, edgeRows); err != nil {
			finalStatus = types.AnalysisStatusFailed
			finalErr = err
			logger.Warnf(context.Background(), "[DynamicDagOrchestratorV2] run failed, analysis_id=%d err=%v", analysisID, err)
		}
		if o.isStopRequested(analysisID) {
			// A stop request wins over the loop result, whether it arrived through the
			// in-process registry (RequestStop) or as a persisted job_status written by
			// another instance that owns this analysis.
			//
			// 停止必须在循环退出后兜底收敛节点，而不是只退出循环：
			//   - runCtx 已被 cancel，所以这里用新的 context；
			//   - 此刻 runDynamicLoop 的 defer pool.Stop() 已返回，不可能再有 Dispatch
			//     在途中创建容器，因此不需要额外的闩锁/drain 顺序保护。
			o.nodeStopper.StopActiveNodes(context.Background(), analysisID, dagruntime.ReasonStoppedByUser)
			finalStatus = types.AnalysisStatusStopped
			finalErr = nil
		}
		o.registry.MarkFinished(analysisID, finalStatus)
		if finalStatus == types.AnalysisStatusFinished {
			o.publishDagRuntimeEvent(dagruntime.EventDagCompleted, analysisID, map[string]any{"status": finalStatus})
		} else {
			payload := map[string]any{"status": finalStatus}
			if finalErr != nil {
				payload["reason"] = finalErr.Error()
			}
			if finalStatus == types.AnalysisStatusStopped {
				payload["reason"] = "stopped"
			}
			o.publishDagRuntimeEvent(dagruntime.EventDagFailed, analysisID, payload)
		}
		if finalStatus == types.AnalysisStatusStopped {
			// 兜底：把剩下的非终态节点（含刚置成 stopping 的）收敛为 stopped。这一步不能省：
			// 分析马上写成终态 stopped，恢复扫描不会再碰它，少了它节点会永远停在 stopping
			// 等一个可能永远不来的容器停止事件。
			_ = o.nodeStopper.MarkNodesStopped(context.Background(), analysisID, dagruntime.ReasonStoppedByUser)
		}
		_ = o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
			"job_status": finalStatus,
			"updated_at": time.Now().UTC(),
		})
		// Wake WaitForAnalysis only after the terminal status is persisted, so the
		// waiter reads a consistent analysis row on wake-up.
		o.completions.Notify(analysisID, finalStatus)
		o.trace(analysisID, trace.New(trace.LevelInfo, traceEventRunEnd).
			Set(trace.ColumnStatus, finalStatus).
			SetError(finalErr))
	}()

	return nil
}

// failStart converges a run that could not be started.
//
// It exists so the start-time failure paths cannot drift apart: retiring the sink,
// persisting the failure, announcing it and recording it in the trace are all
// required, and missing one is easy to overlook - a missed status write would
// leave the analysis claimed as running with no scheduler owning it.
func (o *dynamicDagOrchestratorV2) failStart(analysisID int64, wrap string, cause error) error {
	o.router.Unregister(analysisID)
	_ = o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
		"job_status": types.AnalysisStatusFailed,
		"updated_at": time.Now().UTC(),
	})
	o.publishDagRuntimeEvent(dagruntime.EventDagFailed, analysisID, map[string]any{"reason": cause.Error()})
	o.trace(analysisID, trace.New(trace.LevelError, traceEventRunEnd).
		Set(trace.ColumnStatus, types.AnalysisStatusFailed).
		SetError(cause))
	o.closeRunTrace(analysisID)
	o.completions.Notify(analysisID, types.AnalysisStatusFailed)
	return fmt.Errorf("%s: %w", wrap, cause)
}

// runDynamicLoop uses runtime events as the primary driver:
// 1) NodeCompleted/NodeFailed events update dependency state.
// 2) Only affected downstream templates are re-evaluated/materialized.
// 3) Ready nodes are claimed and handed straight to the worker pool for dispatch.
func (o *dynamicDagOrchestratorV2) runDynamicLoop(ctx context.Context, analysisID int64, sink *dagruntime.AnalysisEventSink, nodeTemplates []map[string]any, edgeRows []map[string]any) error {
	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return err
	}

	edges := buildAnalysisEdges(analysisID, edgeRows)
	// Replace edges atomically for current run topology snapshot.
	if err := o.repo.DeleteAnalysisEdgesByAnalysisID(ctx, analysisID); err != nil {
		return err
	}
	if err := o.repo.CreateAnalysisEdges(ctx, edges); err != nil {
		return err
	}

	runtime := dagruntime.NewRuntimeEngine(o.repo)

	pool := dagruntime.NewWorkerPool(o.dispatcher, 1, dynamicV2DispatchQueueSize)
	pool.Start(ctx)
	defer pool.Stop()

	// The compiled node list is already in the compiler's topological order, so it
	// doubles as the run schedule: one upstream-first pass over it reconciles the
	// graph, and readiness is derived from persisted state rather than maintained.
	plan := newDynamicExecutionPlan(nodeTemplates, edges)

	// Runtime events reach this loop through the process-wide router via the
	// analysis-scoped sink; no per-run bus subscription is created here.
	if sink == nil {
		// Defensive: without a sink the loop still converges through the watchdog.
		sink = dagruntime.NewAnalysisEventSink()
	}

	if err := o.reconcilePlan(ctx, analysis, plan); err != nil {
		return err
	}
	flowLimit := analysis.EffectiveQueueSize()
	if err := o.pumpReadyQueue(ctx, runtime, analysisID, plan, pool, flowLimit); err != nil {
		return err
	}

	stopTicker := time.NewTicker(dynamicV2StopCheckInterval)
	defer stopTicker.Stop()
	watchdogTicker := time.NewTicker(dynamicV2WatchdogInterval)
	defer watchdogTicker.Stop()

	for {
		finished, finishedErr := o.checkDynamicCompletion(ctx, analysisID, len(plan.order), runtime, pool)
		if finishedErr != nil {
			return finishedErr
		}
		if finished {
			return nil
		}

		select {
		case <-ctx.Done():
			// Context cancellation is treated as graceful exit; caller sets final status.
			return nil
		case <-stopTicker.C:
			if shouldStop, stopErr := o.shouldStopByJobStatus(ctx, analysisID); stopErr == nil && shouldStop {
				return nil
			}
		case <-watchdogTicker.C:
			if err := o.reconcilePlan(ctx, analysis, plan); err != nil {
				return err
			}
			if err := o.pumpReadyQueue(ctx, runtime, analysisID, plan, pool, flowLimit); err != nil {
				return err
			}
		case evt := <-sink.Events():
			// The sink is registered with nodeTraceFilter, so this arm only sees node
			// lifecycle events. Tracing here is what puts a node's running / done / failed
			// status in the run table: the dispatcher and the completion coordinator drive
			// those states, and this event is the only notice the scheduler gets of them.
			o.traceNodeEvent(ctx, analysisID, evt)
			// 事件缓冲区溢出意味着本批事件可能已丢失，但全量对账本身就是幂等的，无需特殊处理。
			dirty := sink.ConsumeDirty()
			// Readiness is derived from persisted state, so the event is also the wake signal
			// for a full upstream-first pass that advances whichever dependants the node
			// unlocked. A running transition cannot change that readiness - every readiness
			// query treats running and submitted alike - so it skips the pass, which is what
			// keeps the extra delivery the trace asked for almost free. A dirty buffer still
			// forces the pass, because events may have been lost.
			if isNodeRunningEvent(evt) && !dirty {
				continue
			}
			if err := o.reconcilePlan(ctx, analysis, plan); err != nil {
				return err
			}
			// 第二段负责“把可以跑的节点真正送去执行”：把数据库里当前可执行的 ready 节点
			// “领取（claim）并直接推入 worker pool 队列”，交给 worker 实际执行。
			if err := o.pumpReadyQueue(ctx, runtime, analysisID, plan, pool, flowLimit); err != nil {
				return err
			}
		case <-sink.Wake():
			// 事件溢出唤醒：不等 watchdog，立即做一次全量对账与派发。
			_ = sink.ConsumeDirty()
			if err := o.reconcilePlan(ctx, analysis, plan); err != nil {
				return err
			}
			if err := o.pumpReadyQueue(ctx, runtime, analysisID, plan, pool, flowLimit); err != nil {
				return err
			}
		}
	}
}

// GetRunningInfo exposes the in-memory running entry for analysisID so that
// the /analysis-runtime/snapshot endpoint can report running_info like Python.
func (o *dynamicDagOrchestratorV2) GetRunningInfo(_ context.Context, analysisID int64) (*interfaces.DagRunningInfo, error) {
	if analysisID <= 0 || o.registry == nil {
		return nil, nil
	}
	entry := o.registry.Get(analysisID)
	if entry == nil {
		return nil, nil
	}
	return &interfaces.DagRunningInfo{
		AnalysisID:     entry.AnalysisID,
		TaskName:       entry.TaskName,
		Status:         entry.Status,
		StartedAt:      entry.StartedAt,
		UpdatedAt:      entry.UpdatedAt,
		MaxConcurrency: entry.MaxConcurrency,
		QueueSize:      entry.QueueSize,
		PollIntervalMs: entry.PollIntervalMs,
		TimeoutSeconds: entry.TimeoutSeconds,
		StopRequested:  entry.StopRequested,
	}, nil
}

// StopAsync implements interfaces.DagOrchestrator. It persists the "stopping"
// signal first (the cross-instance stop flag) and then either cancels the live
// in-process run or converges the analysis to a terminal stopped state.
func (o *dynamicDagOrchestratorV2) StopAsync(ctx context.Context, analysisID int64) error {
	if analysisID <= 0 {
		return fmt.Errorf("analysis_id is required")
	}

	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return err
	}
	if analysis != nil && strings.EqualFold(strings.TrimSpace(analysis.JobStatus), types.AnalysisStatusStopped) {
		return nil
	}

	if err := o.repo.UpdateAnalysisByID(ctx, analysisID, map[string]any{
		"job_status": types.AnalysisStatusStopping,
		"updated_at": time.Now().UTC(),
	}); err != nil {
		return err
	}

	if o.registry != nil && o.registry.RequestStop(analysisID) {
		// A live run in this process was cancelled; its loop writes the terminal status.
		return nil
	}

	// go o.finalizeStop(analysisID)
	return nil
}

// RequestStop asks the in-process run to stop and reports whether this process
// owned a live run for analysisID.
//
// It is used internally by StopAsync and by recovery. Returning false means the
// run is either already finished here or owned by another instance, in which
// case the caller must fall back to the persisted job_status stop path.
func (o *dynamicDagOrchestratorV2) RequestStop(analysisID int64) bool {
	if analysisID <= 0 || o.registry == nil || !o.registry.IsRunning(analysisID) {
		return false
	}

	// Persist "stopping" first: it is the cross-instance signal and keeps the
	// runtime snapshot observable while the run winds down. Writing before the
	// registry mutation guarantees the terminal status resolution below can only
	// observe a stop that was already durable.
	if o.repo != nil {
		if err := o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
			"job_status": types.AnalysisStatusStopping,
			"updated_at": time.Now().UTC(),
		}); err != nil {
			logger.Warnf(context.Background(), "[DynamicDagOrchestratorV2] mark analysis stopping failed, analysis_id=%d err=%v", analysisID, err)
		}
	}

	// Cancels runCtx, which unblocks the run loop through its ctx.Done() arm.
	return o.registry.RequestStop(analysisID)
}

// isStopRequested reports whether the run was stopped, either by an in-process
// RequestStop or by a persisted stopping/stopped job status set by another
// instance. It must be evaluated before registry.MarkFinished, which drops the
// in-memory entry.
func (o *dynamicDagOrchestratorV2) isStopRequested(analysisID int64) bool {
	if o.registry != nil && o.registry.IsStopping(analysisID) {
		return true
	}
	stopped, err := o.shouldStopByJobStatus(context.Background(), analysisID)
	if err != nil {
		logger.Warnf(context.Background(), "[DynamicDagOrchestratorV2] resolve stop flag failed, analysis_id=%d err=%v", analysisID, err)
		return false
	}
	return stopped
}

// prepareAnalysisForCacheRerun resets persisted runtime graph for reruns when
// cache_type requires full rerun.
//
// Whether a cache type resets the graph is asked of the shared policy registry instead
// of comparing analysis.CacheType here, so "what a cache type means" keeps exactly one
// definition (internal/dag/cache_policy.go) across every scheduler. For the declared
// cache types the answer is unchanged: only rerun_all resets.
func (o *dynamicDagOrchestratorV2) prepareAnalysisForCacheRerun(ctx context.Context, analysis *types.AnalysisWorkflow) error {
	if analysis == nil || !o.cachePolicies.ShouldResetGraph(analysis.CacheType) {
		return nil
	}

	// Recorded before the delete: a trace that only showed the nodes reappearing
	// would not explain why the previous results were thrown away.
	o.trace(analysis.ID, trace.New(trace.LevelWarn, traceEventCacheReset).
		Set(trace.ColumnRerunReason, fmt.Sprintf("cache_type=%d resets the persisted graph", analysis.CacheType)))

	return o.repo.WithTransaction(ctx, func(tx interfaces.AnalysisRepository) error {
		if err := tx.DeleteAnalysisNodesByAnalysisID(ctx, analysis.ID); err != nil {
			return err
		}
		if err := tx.DeleteAnalysisEdgesByAnalysisID(ctx, analysis.ID); err != nil {
			return err
		}
		return nil
	})
}

func (o *dynamicDagOrchestratorV2) checkDynamicCompletion(
	ctx context.Context,
	analysisID int64,
	templateCount int,
	runtime *dagruntime.RuntimeEngine,
	pool *dagruntime.WorkerPool,
) (bool, error) {
	snapshot, err := runtime.GetSnapshot(ctx, analysisID)
	if err != nil {
		return false, err
	}
	allCreated, err := o.allCandidateNodesCreated(ctx, analysisID, templateCount)
	if err != nil {
		return false, err
	}
	// pool.QueueLen() covers every claimed node that is not running yet: dispatch is a
	// direct handoff into the pool, so there is no second queue left to account for.
	if allCreated && snapshot.IsFinished && pool.QueueLen() == 0 {
		if snapshot.StatusCount[types.AnalysisNodeStatusFailed] > 0 {
			return true, fmt.Errorf("one or more dynamic dag nodes failed")
		}
		return true, nil
	}
	return false, nil
}

// countFlowInflightNodes 统计本流程当前占用流程队列额度的节点数：
// submitted（已提交，等容器或等启动）+ running（容器已启动）+ stopping（容器尚未退出）。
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
// persisted ready -> submitted transition, so a claimed node must land in the pool
// in the same step. Dispatching from this goroutine, which is the one that owns
// pool.Stop(), also means an enqueue can never race with the pool being closed.
//
// Every claim is recorded on the plan as attempted. That record is the only thing that
// distinguishes a failure this run produced (which freezes the run) from one inherited
// from a previous run (which the cache policy may legitimately rerun).
//
// plan.aborted is checked before the first claim: after the failure freeze the run
// launches nothing else, so nodes already claimed stay in flight and everything that has
// not started is converged by reconcilePlan instead of being handed to a worker.
//
// flowLimit 是本流程同时在途的节点上限（analysis.QueueSize，默认 10）：
// submitted/running/stopping 总数达到上限后剩余节点保持 ready，等节点完成事件再补位。
// 它只限制“单个流程一次提交多少任务”，与容器层的全局额度
// create_queue_max_concurrency（全系统同时存在的一次性容器数）互不冲突。
func (o *dynamicDagOrchestratorV2) pumpReadyQueue(ctx context.Context, runtime *dagruntime.RuntimeEngine, analysisID int64, plan *dynamicExecutionPlan, pool *dagruntime.WorkerPool, flowLimit int) error {
	if plan != nil && plan.aborted {
		return nil
	}
	inflight := 0
	if flowLimit > 0 {
		snapshot, err := runtime.GetSnapshot(ctx, analysisID)
		if err != nil {
			return err
		}
		inflight = countFlowInflightNodes(snapshot)
	}
	for claimed := 0; claimed < pool.Cap(); claimed++ {
		// Queue saturation is the backpressure signal: stop claiming ahead and let the
		// next node event or watchdog tick resume dispatch.
		if pool.QueueLen() >= pool.Cap() {
			return nil
		}
		if flowLimit > 0 && inflight >= flowLimit {
			return nil
		}
		node, err := runtime.ClaimNextReadyNode(ctx, analysisID)
		if err != nil {
			return err
		}
		if node == nil {
			return nil
		}
		// claim 已把节点持久化为 submitted，占用一个流程队列槽位。
		inflight++
		// The claim is what makes this node "this run's work": recording it here, before
		// the handoff, is what lets the next reconcile pass tell a failure produced by this
		// run apart from one inherited from a previous run.
		plan.markAttempted(node.NodeID)
		o.trace(analysisID, nodeRecord(trace.LevelInfo, traceEventNodeSubmit, node).
			Set(trace.ColumnStatus, types.AnalysisNodeStatusSubmitted.String()))
		if o.bus != nil {
			o.bus.Publish(dagruntime.RuntimeEvent{
				Name:           dagruntime.EventNodeSubmitted,
				AnalysisID:     analysisID,
				AnalysisNodeID: node.ID,
				NodeID:         node.NodeID,
				OccurredAt:     time.Now().UTC(),
			})
		}
		if !pool.EnqueueWait(ctx, node.ID) {
			// ctx was cancelled while handing the node over. It stays claimed
			// (submitted) and is rolled back by prepareNodesForResume on a later start.
			o.trace(analysisID, nodeRecord(trace.LevelWarn, traceEventSubmitCancelled, node).
				Set(trace.ColumnStatus, types.AnalysisNodeStatusSubmitted.String()).
				Set(trace.ColumnError, "cancelled before the node reached a worker"))
			return nil
		}
	}
	return nil
}

// 给定 plan（静态模板）+ 数据库当前节点行，重新推导每个节点此刻应该是什么状态，并只对"不一致的节点"做最小修正。

// reconcilePlan materializes and re-decides the compiled graph in a single
// upstream-first pass.
//
// Readiness is derived from persisted state on every pass, so there is no mutable
// waiting set to keep in sync: a cache-invalidated node that is flipped back to ready
// is simply not "satisfied", and every dependant therefore stops being runnable in the
// same pass - no re-arm, no hold-back. Iterating plan.order (the compiler's
// topological order) guarantees ancestors are settled before their dependants are
// queried, which is the only ordering requirement this relies on.
func (o *dynamicDagOrchestratorV2) reconcilePlan(ctx context.Context, analysis *types.AnalysisWorkflow, plan *dynamicExecutionPlan) error {
	if plan == nil || len(plan.order) == 0 {
		return nil
	}

	persisted, err := o.repo.ListAnalysisNodesByAnalysisID(ctx, analysis.ID)
	if err != nil {
		return err
	}
	state := newDynamicState(plan, persisted)

	// Failure freeze comes first, before any other decision can be taken.
	//
	// A failure this run produced outranks everything else in this pass, and evaluating
	// it here is what keeps the run from livelocking: the cache policy answers "rerun"
	// for every terminal non-success node (that is how a retry of a previous run starts),
	// so without this check the failed node would be flipped back to ready on every pass
	// and re-dispatched forever instead of letting the run converge to failed.
	if plan.aborted || plan.hasAttemptedFailure(state) {
		plan.aborted = true
		return o.abortRemainingNodes(ctx, analysis, plan, state)
	}

	newItems := make([]*types.AnalysisNode, 0)
	for _, nodeID := range plan.order {
		current := state.nodes[nodeID]

		// Derived-readiness invariant, replacing the old hold-back pass: a claimable
		// node (ready, not a cache hit) whose upstream is not satisfied must not stay
		// claimable. The dispatch pump claims purely by persisted status, so leaving it
		// ready would let it overtake the upstream it consumes.
		if current != nil &&
			current.Status == types.AnalysisNodeStatusReady &&
			!current.CacheHit &&
			!state.canRun(nodeID) {
			if err := o.demoteNodeToPending(ctx, current); err != nil {
				return err
			}
			continue
		}

		// state.isBlocked(nodeID) 判断该节点的上游（祖先）里是否存在“失败/跳过”的节点：
		// 只要有一条上游链断了，这个节点就永远不可能满足执行条件，因此应被判定为 blocked。
		if state.isBlocked(nodeID) {
			// 被阻塞的节点只在数据库里“落一次”skipped 记录，目的不是传播失败，
			// 而是让整个 DAG 能收敛到终态（完成判定要求每个节点都是终态）：
			// A blocked node is materialized once as skipped so completion converges; the
			// skip then blocks its own dependants through the same derived query on the
			// following iterations, without an explicit failure cascade.
			//
			// 这里不显式做“失败级联”：它自己的下游会在后续迭代里，通过同一个
			// isBlocked 派生查询（看到本节点是 skipped）被自动判定为 blocked，
			// 雪崩式地向后传播，无需为每个节点单独写级联逻辑。
			if current != nil {
				// 该节点已有持久化记录（无论之前是什么状态），无需重复落库，直接跳过。
				continue
			}
			// 首次遇到：以 skipped 状态物化（materialize）这一行，
			// error_message 标注为“被失败的上游依赖阻塞”，便于回溯原因。
			node, err := o.materializePlannedNode(ctx, analysis, plan, state, nodeID, types.AnalysisNodeStatusSkipped, "blocked by failed upstream dependency")
			if err != nil {
				return err
			}
			// 收集到本轮待创建列表，函数末尾统一调用 CreateAnalysisNodes 批量落库。
			newItems = append(newItems, node)
			continue
		}

		if !state.canRun(nodeID) {
			// Upstream is still in flight or queued for a rerun: leave the node alone.
			continue
		}

		if current == nil {
			node, err := o.materializePlannedNode(ctx, analysis, plan, state, nodeID, types.AnalysisNodeStatusReady, "")
			if err != nil {
				return err
			}
			newItems = append(newItems, node)
			continue
		}

		// The node exists and its upstream is satisfied: decide whether its persisted
		// result is reusable, or whether it must be flipped back to ready.
		switch current.Status {
		case types.AnalysisNodeStatusRunning, types.AnalysisNodeStatusSubmitted:
			// Already executing; the runtime owns it.
			continue
		case types.AnalysisNodeStatusReady:
			if !current.CacheHit {
				// Already queued for execution.
				continue
			}
		}

		probe, decision, err := o.decideExistingNode(ctx, analysis, plan, state, current)
		if err != nil {
			return err
		}
		if !decision.Rerun {
			continue
		}
		if err := o.markExistingNodeReadyForRerun(ctx, current, probe, decision.Reason); err != nil {
			return err
		}
	}

	if len(newItems) == 0 {
		return nil
	}
	return o.repo.CreateAnalysisNodes(ctx, newItems)
}

// abortRemainingNodes converges a frozen run without launching anything else.
//
// It is the whole of the frozen pass, and it is deliberately the same shape as the
// normal pass: one upstream-first walk that only writes what is still inconsistent
// with "this run is over". Two kinds of node need work:
//
//   - A template that was never materialized becomes skipped. Topological order is what
//     makes this safe: every ancestor is registered in state.nodes before its dependant
//     is built, so the skipped row resolves its inputs from the same rows it would have
//     seen had the run continued.
//   - A node that was materialized but has not started (pending, or ready without a
//     cache hit) is moved to the same skipped state. It cannot be left alone: neither
//     status is terminal, and completion requires every node to be terminal, so leaving
//     one behind would turn a failure into a permanently running analysis.
//
// In-flight nodes (submitted / running) are not touched: the runtime owns them, their
// containers are already paid for, and rewriting them here would both lose the failure
// evidence and risk orphaning a live container. Ready cache hits are preserved as well:
// they are reusable results, not pending work, and already count as finished.
func (o *dynamicDagOrchestratorV2) abortRemainingNodes(ctx context.Context, analysis *types.AnalysisWorkflow, plan *dynamicExecutionPlan, state *dynamicState) error {
	newItems := make([]*types.AnalysisNode, 0)
	for _, nodeID := range plan.order {
		current := state.nodes[nodeID]
		if current == nil {
			node, err := o.materializePlannedNode(ctx, analysis, plan, state, nodeID, types.AnalysisNodeStatusSkipped, dynamicAbortReason)
			if err != nil {
				return err
			}
			newItems = append(newItems, node)
			continue
		}

		switch normaliseNodeStatus(current) {
		case types.AnalysisNodeStatusPending:
			if err := o.markNodeAborted(ctx, current); err != nil {
				return err
			}
		case types.AnalysisNodeStatusReady:
			if current.CacheHit {
				// A cache hit is a reusable result: it is satisfied, never claimed, and
				// already terminal for the completion gate.
				continue
			}
			if err := o.markNodeAborted(ctx, current); err != nil {
				return err
			}
		}
	}

	if len(newItems) == 0 {
		return nil
	}
	return o.repo.CreateAnalysisNodes(ctx, newItems)
}

// markNodeAborted converges one not-yet-started node to skipped so the frozen run can
// reach a terminal state, and mirrors the write onto the in-pass node.
func (o *dynamicDagOrchestratorV2) markNodeAborted(ctx context.Context, node *types.AnalysisNode) error {
	if node == nil || strings.TrimSpace(node.AnalysisNodeID) == "" {
		return nil
	}
	if err := o.repo.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
		"status":           types.AnalysisNodeStatusSkipped,
		"error_message":    dynamicAbortReason,
		"duration_seconds": 0,
		"exit_code":        0,
	}); err != nil {
		return err
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelWarn, traceEventNodeAbort, node).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusSkipped.String()).
		Set(trace.ColumnError, dynamicAbortReason))
	node.Status = types.AnalysisNodeStatusSkipped
	node.ErrorMessage = dynamicAbortReason
	return nil
}

// materializePlannedNode creates the analysis_node row for one compiled template and
// registers it in the pass state so its dependants observe it immediately.
func (o *dynamicDagOrchestratorV2) materializePlannedNode(
	ctx context.Context,
	analysis *types.AnalysisWorkflow,
	plan *dynamicExecutionPlan,
	state *dynamicState,
	nodeID string,
	status types.AnalysisNodeStatus,
	errorMessage string,
) (*types.AnalysisNode, error) {
	planned, ok := plan.nodes[nodeID]
	if !ok {
		return nil, fmt.Errorf("node %s is not part of the compiled plan", nodeID)
	}

	script, err := o.workflowRepo.GetScriptByScriptID(ctx, analysis.ProjectID, dynamicToString(planned.template["script_id"]))
	if err != nil {
		return nil, err
	}

	node, err := o.buildDynamicAnalysisNode(ctx, script, analysis, nodeID, planned.template, planned.incoming, state.nodes, status, errorMessage)
	if err != nil {
		return nil, err
	}
	// No runtime artifacts are produced here on purpose. The node is about to be
	// claimed and handed to NodeDispatcher, which prepares run.sh / params.json
	// exactly once (and cleans the output directory right before executing).
	// Preparing here as well would duplicate that work for every node, and for a
	// skipped node - which never executes - it would be pure waste.
	// The digests the cache policies compare against are captured by the
	// dispatcher after it prepares the node for execution.
	state.nodes[nodeID] = node
	// Traced after the row is built: a node created straight into a non-runnable
	// state (skipped) never reaches a claim, so this row is the only evidence it
	// was ever considered.
	o.trace(analysis.ID, nodeRecord(nodeEventLevel(status), traceEventNodeCreate, node).
		Set(trace.ColumnStatus, status.String()))
	return node, nil
}

// demoteNodeToPending rolls a claimable node back to pending so the dispatch pump
// cannot hand it to a worker before the upstream it consumes has produced anything.
func (o *dynamicDagOrchestratorV2) demoteNodeToPending(ctx context.Context, node *types.AnalysisNode) error {
	if node == nil {
		return nil
	}
	if err := o.repo.UpdateAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID, map[string]any{
		"status":           types.AnalysisNodeStatusPending,
		"duration_seconds": 0,
		"error_message":    "",
		"exit_code":        0,
	}); err != nil {
		return err
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelInfo, traceEventNodeDemote, node).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusPending.String()).
		Set(trace.ColumnRerunReason, "upstream not satisfied"))
	node.Status = types.AnalysisNodeStatusPending
	return nil
}

// decideExistingNode applies the analysis cache policy to a node persisted by a
// previous run and reports whether it must be rerun, together with the probe payload
// the rerun must be written with.
//
// Only the fingerprint policies need the scheduler to produce artifacts, and they do
// so through the narrow NodeArtifactFingerprinter, never through the execution-time
// preparer.
func (o *dynamicDagOrchestratorV2) decideExistingNode(
	ctx context.Context,
	analysis *types.AnalysisWorkflow,
	plan *dynamicExecutionPlan,
	state *dynamicState,
	existing *types.AnalysisNode,
) (*types.AnalysisNode, dagruntime.CacheDecision, error) {
	if analysis == nil || existing == nil {
		return nil, dagruntime.CacheDecision{}, nil
	}
	planned, ok := plan.nodes[strings.TrimSpace(existing.NodeID)]
	if !ok {
		return nil, dagruntime.CacheDecision{}, nil
	}

	policy := o.cachePolicies.Resolve(analysis.CacheType)

	// Policies that do not compare fingerprints decide from the persisted node alone:
	// the decision needs neither the script query nor fingerprints.
	if !policy.RequiresFingerprint() {
		decision := policy.Decide(dagruntime.CacheFacts{CacheType: analysis.CacheType, Existing: existing})
		if !decision.Rerun {
			return nil, decision, nil
		}
		// The rerun reset below persists probe.ResolvedInputs, and the probe is the
		// only step that re-pulls upstream resolved_outputs / output_file_ids into
		// the downstream resolved_inputs (nodebuild.MergeUpstreamInputs). A
		// downstream persisted while its upstream had not succeeded yet (e.g.
		// materialized as skipped after an upstream failure) carries the stale
		// snapshot taken at that moment; resetting it without probing would rerun
		// it against inputs that never received the upstream output. The decision
		// itself stays fingerprint-free, and a probe failure degrades to the
		// persisted node: probing must never fail the run.
		script, err := o.workflowRepo.GetScriptByScriptID(ctx, analysis.ProjectID, dynamicToString(planned.template["script_id"]))
		if err != nil {
			return existing, decision, nil
		}
		probe := o.buildCacheProbe(ctx, script, existing, strings.TrimSpace(existing.NodeID), planned.template, planned.incoming, state.nodes)
		if probe == nil {
			return existing, decision, nil
		}
		return probe, decision, nil
	}

	// The script is only loaded for the fingerprint policies: it is the input the
	// probe needs, and loading it here keeps reuse_existing free of that query.
	script, err := o.workflowRepo.GetScriptByScriptID(ctx, analysis.ProjectID, dynamicToString(planned.template["script_id"]))
	if err != nil {
		return nil, dagruntime.CacheDecision{}, err
	}
	// probe 是「假设现在按当前模板/上游输入再跑一次」会得到的节点快照：由旧节点 + 本次
	// 计划的模板与输入重建而成。它不是数据库里的真实节点（不落库、不派发），唯一用途是
	// 交给 fingerprinter 算出本次的 script_md5 / params_md5 / io_schema_md5，供 cache policy
	// 与旧节点落盘的 md5 比较；若判定要重跑，它的字段就是重置旧节点时写入的新数据。
	probe := o.buildCacheProbe(ctx, script, existing, strings.TrimSpace(existing.NodeID), planned.template, planned.incoming, state.nodes)

	// 在 probe 上计算本次要跑的 script / params / io_schema 指纹（不产生执行副作用，也不清理旧输出）。
	if err := o.fingerprintNodeArtifacts(ctx, probe); err != nil {
		return nil, dagruntime.CacheDecision{}, err
	}
	// 按 cache_type 选择的策略做判定：把「本次要跑的 script/params 指纹」
	// 与「上次落库的 script_md5 / params_md5 / io_schema_md5」比较，决定旧节点能否复用。
	// 具体比较规则在 internal/dag/cache_policy.go 的 Decide 里：
	//   - reuse_when_script_unchanged             只看 script_md5
	//   - reuse_when_script_and_params_unchanged  同时看 script_md5 与 params（含 io_schema）
	decision := policy.Decide(dagruntime.CacheFacts{
		CacheType:        analysis.CacheType,
		Existing:         existing,
		ProbeScriptMD5:   probe.ScriptMD5,
		ProbeParamsMD5:   probe.ParamsMD5,
		ProbeIOSchemaMD5: probe.IOSchemaMD5,
	})
	return probe, decision, nil
}

// markExistingNodeReadyForRerun resets a persisted node so the runtime can claim it
// again, and mirrors the reset onto the in-pass state so its dependants stop seeing it
// as satisfied immediately.
func (o *dynamicDagOrchestratorV2) markExistingNodeReadyForRerun(ctx context.Context, existing *types.AnalysisNode, probe *types.AnalysisNode, rerunReason string) error {
	if existing == nil || probe == nil {
		return nil
	}
	if strings.TrimSpace(existing.AnalysisNodeID) == "" {
		return nil
	}
	rerunReason = strings.TrimSpace(rerunReason)
	if rerunReason == "" {
		rerunReason = "node cache invalidated"
	}
	if err := o.repo.UpdateAnalysisNodeByAnalysisNodeID(ctx, existing.AnalysisNodeID, map[string]any{
		"node_name":                probe.Name,
		"sample_id":                probe.SampleID,
		"request_param":            probe.RequestParam,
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
		"rerun_reason":             rerunReason,
		"error_message":            "",
		"exit_code":                0,
		"duration_seconds":         0,
		"output_validation_errors": types.JSONSlice{},
	}); err != nil {
		return err
	}
	o.trace(existing.AnalysisID, nodeRecord(trace.LevelWarn, traceEventNodeRerun, existing).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusReady.String()).
		Set(trace.ColumnRerunReason, rerunReason))
	applyRerunToNode(existing, probe, rerunReason)
	return nil
}

// applyRerunToNode mirrors a rerun reset onto the in-memory node. The probe is
// normally a freshly probed payload (upstream outputs re-pulled); it is the node
// itself only when the probe could not be built, in which case the field copies
// are no-ops.
func applyRerunToNode(node *types.AnalysisNode, probe *types.AnalysisNode, reason string) {
	if node == nil || probe == nil {
		return
	}
	node.Name = probe.Name
	node.SampleID = probe.SampleID
	node.RequestParam = probe.RequestParam
	node.ScriptID = probe.ScriptID
	node.InputsPatterns = probe.InputsPatterns
	node.ResolvedInputs = probe.ResolvedInputs
	node.OutputPatterns = probe.OutputPatterns
	node.ResolvedOutputs = types.JSONMap{}
	node.OutputFileIDs = types.JSONMap{}
	node.ScriptMD5 = probe.ScriptMD5
	node.ParamsMD5 = probe.ParamsMD5
	node.IOSchemaMD5 = probe.IOSchemaMD5
	node.RerunReason = reason
	node.ErrorMessage = ""
	node.ExitCode = 0
	node.DurationSeconds = 0
	node.OutputValidationErrors = types.JSONSlice{}
	node.CacheHit = false
	node.Status = types.AnalysisNodeStatusReady
}

// fingerprintNodeArtifacts fills a probe node's ScriptMD5 / ParamsMD5 / IOSchemaMD5
// so the md5 cache policies can compare the artifacts that would run now against
// the ones that ran last time.
//
// The probe never inherits the execution-time side effects of the preparer: the
// fingerprinter prepares with output cleanup disabled, because a node that turns
// out to be reusable must keep the results its downstream nodes already reference.
func (o *dynamicDagOrchestratorV2) fingerprintNodeArtifacts(ctx context.Context, node *types.AnalysisNode) error {
	if o.fingerprinter == nil {
		return fmt.Errorf("node artifact fingerprinter is not configured")
	}
	return o.fingerprinter.Fingerprint(ctx, node)
}

// allCandidateNodesCreated compares persisted nodes with compiled template count.
// It is used as one half of the loop completion gate.
func (o *dynamicDagOrchestratorV2) allCandidateNodesCreated(ctx context.Context, analysisID int64, total int) (bool, error) {
	nodes, err := o.repo.ListAnalysisNodesByAnalysisID(ctx, analysisID)
	if err != nil {
		return false, err
	}
	return len(nodes) >= total, nil
}

// shouldStopByJobStatus checks persistent stop flags set by external control APIs.
func (o *dynamicDagOrchestratorV2) shouldStopByJobStatus(ctx context.Context, analysisID int64) (bool, error) {
	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return false, err
	}
	status := strings.ToLower(strings.TrimSpace(analysis.JobStatus))
	return status == types.AnalysisStatusStopping || status == types.AnalysisStatusStopped, nil
}

// renewRunningLease periodically updates analysis.updated_at so stale lock recovery
// can distinguish live scheduler from abandoned runs.
func (o *dynamicDagOrchestratorV2) renewRunningLease(analysisID int64, stop <-chan struct{}) {
	ticker := time.NewTicker(dynamicV2Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			_ = o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
				"updated_at": time.Now().UTC(),
			})
		}
	}
}

func (o *dynamicDagOrchestratorV2) publishDagRuntimeEvent(name string, analysisID int64, payload map[string]any) {
	if o.bus == nil {
		return
	}
	evt := dagruntime.RuntimeEvent{
		Name:       name,
		AnalysisID: analysisID,
		OccurredAt: time.Now().UTC(),
	}
	if len(payload) > 0 {
		evt.Payload = payload
	}
	o.bus.Publish(evt)
}

// buildAnalysisEdges converts compiled edge rows into persistence entities.
func buildAnalysisEdges(analysisID int64, edgeRows []map[string]any) []*types.AnalysisEdge {
	out := make([]*types.AnalysisEdge, 0, len(edgeRows))
	for _, row := range edgeRows {
		out = append(out, &types.AnalysisEdge{
			AnalysisEdgeID: dynamicFallbackString(dynamicToString(row["analysis_edge_id"]), uuid.NewString()),
			AnalysisID:     analysisID,
			SourceNode:     dynamicToString(row["source_node"]),
			TargetNode:     dynamicToString(row["target_node"]),
			SourceHandle:   dynamicToString(row["source_handle"]),
			TargetHandle:   dynamicToString(row["target_handle"]),
		})
	}
	return out
}

// buildIncomingEdgeMap indexes target node -> incoming edges for fast input merge.
func buildIncomingEdgeMap(edges []*types.AnalysisEdge) map[string][]*types.AnalysisEdge {
	incoming := make(map[string][]*types.AnalysisEdge)
	for _, edge := range edges {
		if edge == nil {
			continue
		}
		incoming[edge.TargetNode] = append(incoming[edge.TargetNode], edge)
	}
	return incoming
}

// buildOutgoingNodeMap indexes source node -> direct downstream node ids.
func buildOutgoingNodeMap(edges []*types.AnalysisEdge) map[string][]string {
	outgoing := make(map[string][]string)
	for _, edge := range edges {
		if edge == nil {
			continue
		}
		source := strings.TrimSpace(edge.SourceNode)
		target := strings.TrimSpace(edge.TargetNode)
		if source == "" || target == "" {
			continue
		}
		outgoing[source] = append(outgoing[source], target)
	}
	return outgoing
}

// isSuccessNode normalizes success checks and preserves cache-hit behavior.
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

// normaliseNodeStatus lowercases and trims a persisted node status.
func normaliseNodeStatus(node *types.AnalysisNode) types.AnalysisNodeStatus {
	if node == nil {
		return ""
	}
	return node.Status.Canonical()
}

// dynamicToMapSlice converts mixed JSON-decoded list values into []map[string]any.
func dynamicToMapSlice(value any) []map[string]any {
	if value == nil {
		return []map[string]any{}
	}
	if rows, ok := value.([]map[string]any); ok {
		return rows
	}
	raw, ok := value.([]any)
	if !ok {
		return []map[string]any{}
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		if m, ok := item.(map[string]any); ok {
			rows = append(rows, m)
		}
	}
	return rows
}

// dynamicToString performs tolerant scalar-to-string conversion for map values.
func dynamicToString(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprintf("%v", v)
}

// dynamicFallbackString returns fallback when value is blank after trimming.
func dynamicFallbackString(value string, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

// dynamicIntFromAny is a tolerant converter for numeric fields coming from decoded JSON.
func dynamicIntFromAny(v any, fallback int) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case string:
		n, err := strconvAtoi(strings.TrimSpace(t))
		if err == nil {
			return n
		}
	}
	return fallback
}

// dynamicToJSONMap converts various map-like payloads to types.JSONMap.
func dynamicToJSONMap(v any) types.JSONMap {
	if v == nil {
		return types.JSONMap{}
	}
	if m, ok := v.(types.JSONMap); ok {
		return m
	}
	if m, ok := v.(map[string]any); ok {
		return types.JSONMap(dynamicCloneAnyMap(m))
	}
	if m, ok := v.(map[string]interface{}); ok {
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return types.JSONMap(out)
	}
	return types.JSONMap{}
}

// dynamicToJSONSlice converts various slice-like payloads to types.JSONSlice.
func dynamicToJSONSlice(v any) types.JSONSlice {
	if v == nil {
		return types.JSONSlice{}
	}
	if s, ok := v.(types.JSONSlice); ok {
		return s
	}
	if s, ok := v.([]any); ok {
		return types.JSONSlice(s)
	}
	rv := reflect.ValueOf(v)
	if rv.IsValid() && (rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array) {
		out := make([]any, 0, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			out = append(out, rv.Index(i).Interface())
		}
		return types.JSONSlice(out)
	}
	return types.JSONSlice{}
}

// dynamicCloneAnyMap does a shallow clone to avoid unintended mutation of source maps.
func dynamicCloneAnyMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return map[string]any{}
	}
	out := make(map[string]any, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

// dynamicAnalysisRequestParam 返回编译期参数（request_param + analysis_name），
// 供编译器把它作为每个 runtime 节点的 analysis_node.request_param 下发。
// 解析失败或为空时返回空 map，让下游落库保持空值而不是报错。
func dynamicAnalysisRequestParam(analysis *types.AnalysisWorkflow) map[string]any {
	return analysis.CompileParams()
}

// dynamicToStringSlice converts a mixed array payload into normalized []string.
func dynamicToStringSlice(v any) []string {
	if v == nil {
		return []string{}
	}
	if arr, ok := v.([]string); ok {
		out := make([]string, 0, len(arr))
		for _, s := range arr {
			s = strings.TrimSpace(s)
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	if arr, ok := v.([]any); ok {
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			s := strings.TrimSpace(dynamicToString(item))
			if s != "" {
				out = append(out, s)
			}
		}
		return out
	}
	return []string{}
}

// strconvAtoi is a small local parser to avoid extra import coupling in this file.
func strconvAtoi(v string) (int, error) {
	neg := false
	if strings.HasPrefix(v, "-") {
		neg = true
		v = strings.TrimPrefix(v, "-")
	}
	if v == "" {
		return 0, fmt.Errorf("empty")
	}
	n := 0
	for _, ch := range v {
		if ch < '0' || ch > '9' {
			return 0, fmt.Errorf("invalid")
		}
		n = n*10 + int(ch-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}
