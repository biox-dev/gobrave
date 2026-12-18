package dynamic2

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/compiler"
	"github.com/biox-dev/gobrave/internal/dag/trace"
	"github.com/biox-dev/gobrave/internal/event"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
)

// Dependencies is the explicit dependency set of the orchestrator.
//
// It exists so the package can be constructed from a DI container (see
// NewDynamic2DagOrchestrator) as well as from tests, without a long positional
// constructor.
type Dependencies struct {
	// Analyses owns analysis / analysis_node / analysis_edge persistence.
	Analyses interfaces.AnalysisRepository
	// Workflows resolves script metadata.
	Workflows interfaces.WorkflowRepository
	// WorkflowService rebuilds the DAG definition during crash recovery.
	WorkflowService interfaces.WorkflowService
	// Containers reports live node containers during crash recovery.
	Containers interfaces.ContainerRepository
	// Dispatcher executes a single claimed node.
	Dispatcher *dagruntime.NodeDispatcher
	// Fingerprinter computes artifact digests for cache decisions.
	Fingerprinter dagruntime.NodeArtifactFingerprinter
	// Registry is the process-wide running registry shared by every scheduler.
	Registry *dagruntime.RunningRegistry
	// Router is the process-wide runtime event router shared by every scheduler.
	// It must already be subscribed to Bus by the DI container; when nil the
	// scheduler still converges through its watchdog but receives no events.
	Router *dagruntime.EventRouter
	// CompletionHub wakes WaitForAnalysis callers after the terminal status is
	// persisted.
	CompletionHub *dagruntime.AnalysisCompletionHub
	// Bus is the shared runtime event bus.
	Bus event.Bus
	// RequestParser turns a node's raw request_param into structured
	// resolved_inputs when the node is materialized.
	RequestParser dagruntime.NodeRequestParser
}

// Orchestrator is the dynamic DAG scheduler facade.
//
// It implements the dynamic scheduler contract and is safe for concurrent
// use: every run owns its own execution state, while the lease, event sink,
// running registry and trace registry are shared.
type Orchestrator struct {
	repo            interfaces.AnalysisRepository
	workflowRepo    interfaces.WorkflowRepository
	workflowService interfaces.WorkflowService
	containerRepo   interfaces.ContainerRepository
	dispatcher      *dagruntime.NodeDispatcher
	fingerprinter   dagruntime.NodeArtifactFingerprinter
	nodeStopper     *dagruntime.NodeStopSweeper
	requestParser   dagruntime.NodeRequestParser

	opts        Options
	lease       LeaseKeeper
	router      *dagruntime.EventRouter
	publisher   *Publisher
	registry    *dagruntime.RunningRegistry
	completions *dagruntime.AnalysisCompletionWaiter

	// mu guards the lazily initialised trace registry. Run state lives in the
	// database, so this mutex only makes the registry visible to concurrent runs.
	mu     sync.Mutex
	traces *trace.Registry[int64]
}

// Compile-time proof that the orchestrator satisfies the shared scheduler
// contract registered in internal/dag/scheduler.Registry.
var _ interfaces.DagOrchestrator = (*Orchestrator)(nil)

// NewDynamic2DagOrchestrator is the DI entry point registered by the
// application container.
func NewDynamic2DagOrchestrator(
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
	return New(Dependencies{
		Analyses:        repo,
		Workflows:       workflowRepo,
		WorkflowService: workflowService,
		Containers:      containerRepo,
		Dispatcher:      dispatcher,
		Fingerprinter:   fingerprinter,
		Registry:        registry,
		Router:          router,
		CompletionHub:   completionHub,
		Bus:             bus,
		RequestParser:   requestParser,
	})
}

// New builds an Orchestrator with the given dependencies and options.
func New(deps Dependencies, opts ...Option) *Orchestrator {
	resolved := defaultOptions()
	resolved.apply(opts...)
	resolved = resolved.normalise()

	registry := deps.Registry
	if registry == nil {
		registry = dagruntime.NewRunningRegistry()
	}
	router := deps.Router
	if router == nil {
		router = dagruntime.NewEventRouter()
	}

	return &Orchestrator{
		repo:            deps.Analyses,
		workflowRepo:    deps.Workflows,
		workflowService: deps.WorkflowService,
		containerRepo:   deps.Containers,
		dispatcher:      deps.Dispatcher,
		fingerprinter:   deps.Fingerprinter,
		nodeStopper:     dagruntime.NewNodeStopSweeper(deps.Analyses, deps.Dispatcher, deps.Containers),
		requestParser:   deps.RequestParser,
		opts:            resolved,
		lease:           NewRepositoryLease(deps.Analyses, resolved.LeaseTTL, resolved.HeartbeatInterval),
		router:          router,
		publisher:       NewPublisher(deps.Bus),
		registry:        registry,
		completions:     dagruntime.NewAnalysisCompletionWaiter(deps.CompletionHub, deps.Analyses),
	}
}

// StartAsync implements interfaces.DagOrchestrator: it compiles the workflow
// and starts the scheduling loop in the background.
//
// Duplicate submissions are absorbed: an in-process run or a live cross
// instance lease makes the call a no-op.
func (o *Orchestrator) StartAsync(
	ctx context.Context,
	analysisID int64,
	parseAnalysisResult map[string]any,
	dagDefinition map[string]any,
) error {
	return o.startAsync(ctx, analysisID, parseAnalysisResult, dagDefinition, false)
}

// startAsync is the single entry shared by fresh submissions (resume=false) and
// crash recovery (resume=true), so both paths keep identical lease, event sink
// and trace semantics.
func (o *Orchestrator) startAsync(
	ctx context.Context,
	analysisID int64,
	parseAnalysisResult map[string]any,
	dagDefinition map[string]any,
	resume bool,
) error {
	if analysisID <= 0 {
		return fmt.Errorf("analysis_id is required")
	}
	if o.registry.IsRunning(analysisID) {
		return nil
	}

	acquired, err := o.lease.Acquire(ctx, analysisID)
	if err != nil {
		return fmt.Errorf("acquire dag running lease failed: %w", err)
	}
	if !acquired {
		// Another live scheduler owns this analysis.
		return nil
	}

	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return o.failStart(analysisID, "load analysis failed", err)
	}
	if analysis == nil {
		return o.failStart(analysisID, "load analysis failed", fmt.Errorf("analysis %d not found", analysisID))
	}

	// Open the trace before the first scheduling decision so a run that fails
	// during preparation still explains itself.
	o.openRunTrace(analysis, resume)

	// Register the analysis-scoped sink before publishing anything, so no
	// runtime event for this run is observed without a sink.
	sink := o.router.RegisterWithFilter(analysisID, nodeTraceFilter)
	o.publisher.PublishDag(dagruntime.EventDagStarted, analysisID, nil)

	if resume {
		// A resumed run must keep the rows left by the crashed process: resetting
		// a rerun_all analysis would turn a restart into a full rerun.
		if err := o.prepareNodesForResume(ctx, analysisID); err != nil {
			return o.failStart(analysisID, "prepare nodes for resume failed", err)
		}
	} else if err := o.resetForRerun(ctx, analysis); err != nil {
		return o.failStart(analysisID, "reset cached analysis rows failed", err)
	}

	graph, err := compileGraph(analysisID, parseAnalysisResult, analysis.CompileParams(), dagDefinition)
	if err != nil {
		return o.failStart(analysisID, "compile dynamic dag failed", err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	o.registry.Register(&dagruntime.RunningEntry{
		AnalysisID:     analysisID,
		TaskName:       fmt.Sprintf("dag-dynamic2-run-%d", analysisID),
		MaxConcurrency: o.opts.Workers,
		QueueSize:      analysis.EffectiveQueueSize(),
		PollIntervalMs: o.opts.StopCheckInterval.Milliseconds(),
		Status:         types.AnalysisStatusRunning,
		Cancel:         cancel,
	})

	go o.supervise(runCtx, cancel, analysis, graph, resume, sink)
	return nil
}

// GetRunningInfo exposes the in-memory running entry so the runtime snapshot
// endpoint can report running_info.
func (o *Orchestrator) GetRunningInfo(_ context.Context, analysisID int64) (*interfaces.DagRunningInfo, error) {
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

// RequestStop asks the in-process run to stop and reports whether this process
// owned a live run for analysisID.
//
// The persisted "stopping" status is written first because it is the
// cross-instance stop signal and keeps the runtime snapshot observable while the
// run winds down.
func (o *Orchestrator) RequestStop(analysisID int64) bool {
	if analysisID <= 0 || o.registry == nil || !o.registry.IsRunning(analysisID) {
		return false
	}
	if o.repo != nil {
		if err := o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
			"job_status": types.AnalysisStatusStopping,
			"updated_at": time.Now().UTC(),
		}); err != nil {
			logger.Warnf(context.Background(), "[Dynamic2DagOrchestrator] mark analysis stopping failed, analysis_id=%d err=%v", analysisID, err)
		}
	}
	return o.registry.RequestStop(analysisID)
}

// supervise owns the run lifecycle: lease heartbeat, terminal status
// resolution, stop convergence and persistence of the final job status.
func (o *Orchestrator) supervise(
	runCtx context.Context,
	cancel context.CancelFunc,
	analysis *types.AnalysisWorkflow,
	graph *Graph,
	resume bool,
	sink *dagruntime.AnalysisEventSink,
) {
	// Defers run in reverse order: cancel, close heartbeat, unregister sink,
	// close trace. The sink is retired before the trace closes so late events
	// are discarded rather than routed to a retired run.
	defer o.closeRunTrace(analysis.ID)
	defer o.router.Unregister(analysis.ID)

	heartbeatStop := make(chan struct{})
	go o.lease.KeepAlive(runCtx, analysis.ID, heartbeatStop)
	defer close(heartbeatStop)
	defer cancel()

	status := types.AnalysisStatusFinished
	var runErr error
	switch err := o.execute(runCtx, analysis, graph, sink, resume); {
	case errors.Is(err, errRunStopped):
		status = types.AnalysisStatusStopped
	case err != nil:
		status = types.AnalysisStatusFailed
		runErr = err
		logger.Warnf(context.Background(), "[Dynamic2DagOrchestrator] run failed, analysis_id=%d err=%v", analysis.ID, err)
	}
	if o.isStopRequested(analysis.ID) {
		// An explicit stop request wins over the loop result.
		status = types.AnalysisStatusStopped
		runErr = nil
	}
	if status == types.AnalysisStatusStopped && o.nodeStopper != nil {
		// Stopping must converge active nodes instead of only leaving the loop:
		// runCtx is already cancelled and the pool has drained, so no new
		// container can be created while we converge.
		stopCtx := context.Background()
		o.nodeStopper.StopActiveNodes(stopCtx, analysis.ID, dagruntime.ReasonStoppedByUser)
		if err := o.nodeStopper.MarkNodesStopped(stopCtx, analysis.ID, dagruntime.ReasonStoppedByUser); err != nil {
			logger.Warnf(stopCtx, "[Dynamic2DagOrchestrator] mark nodes stopped failed, analysis_id=%d err=%v", analysis.ID, err)
		}
	}

	o.registry.MarkFinished(analysis.ID, status)
	o.publishTerminalStatus(analysis.ID, status, runErr)
	o.persistJobStatus(analysis.ID, status)
	o.completions.Notify(analysis.ID, status)
	o.traceRunEnd(analysis.ID, status, runErr)
}

// isStopRequested reports whether the run was stopped through the in-process
// registry or a persisted stopping/stopped status set by another instance.
func (o *Orchestrator) isStopRequested(analysisID int64) bool {
	if o.registry != nil && o.registry.IsStopping(analysisID) {
		return true
	}
	stopping, err := o.stopRequested(context.Background(), analysisID)
	if err != nil {
		logger.Warnf(context.Background(), "[Dynamic2DagOrchestrator] resolve stop flag failed, analysis_id=%d err=%v", analysisID, err)
		return false
	}
	return stopping
}

// publishTerminalStatus emits dag.completed or dag.failed.
func (o *Orchestrator) publishTerminalStatus(analysisID int64, status string, runErr error) {
	if status == types.AnalysisStatusFinished {
		o.publisher.PublishDag(dagruntime.EventDagCompleted, analysisID, map[string]any{"status": status})
		return
	}
	payload := map[string]any{"status": status}
	switch {
	case status == types.AnalysisStatusStopped:
		payload["reason"] = "stopped"
	case runErr != nil:
		payload["reason"] = runErr.Error()
	}
	o.publisher.PublishDag(dagruntime.EventDagFailed, analysisID, payload)
}

// persistJobStatus writes the terminal job status onto the analysis row.
func (o *Orchestrator) persistJobStatus(analysisID int64, status string) {
	if err := o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
		"job_status": status,
		"updated_at": time.Now().UTC(),
	}); err != nil {
		logger.Warnf(context.Background(), "[Dynamic2DagOrchestrator] persist job status failed, analysis_id=%d status=%s err=%v", analysisID, status, err)
	}
}

// failStart converges a run that could not be started, resetting the sink,
// trace and analysis status so nothing is left claimed with no owner.
func (o *Orchestrator) failStart(analysisID int64, wrap string, cause error) error {
	o.router.Unregister(analysisID)
	if err := o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
		"job_status": types.AnalysisStatusFailed,
		"updated_at": time.Now().UTC(),
	}); err != nil {
		logger.Warnf(context.Background(), "[Dynamic2DagOrchestrator] persist failed job status failed, analysis_id=%d err=%v", analysisID, err)
	}
	o.publisher.PublishDag(dagruntime.EventDagFailed, analysisID, map[string]any{"reason": cause.Error()})
	o.trace(analysisID, trace.New(trace.LevelError, traceEventRunEnd).
		Set(trace.ColumnStatus, types.AnalysisStatusFailed).
		SetError(cause))
	o.closeRunTrace(analysisID)
	o.completions.Notify(analysisID, types.AnalysisStatusFailed)
	return fmt.Errorf("%s: %w", wrap, cause)
}

// compileGraph runs the runtime compiler and wraps the result in a Graph.
func compileGraph(analysisID int64, parseAnalysisResult, requestParam, dagDefinition map[string]any) (*Graph, error) {
	compiled, err := compiler.BuildRuntimeTasks(
		analysisID,
		cloneAnyMap(parseAnalysisResult),
		cloneAnyMap(requestParam),
		cloneAnyMap(dagDefinition),
	)
	if err != nil {
		return nil, err
	}
	return NewGraph(analysisID, compiled)
}
