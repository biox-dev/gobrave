package dynamic2

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/biox-dev/gobrave/internal/dag/compiler"
	dagruntime "github.com/biox-dev/gobrave/internal/dag"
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
	// Fingerprinter is the shared artifact fingerprinter defined in
	// internal/dag/fingerprint.go.
	Fingerprinter dagruntime.NodeArtifactFingerprinter
	// Registry is the process-wide running registry shared by every scheduler.
	Registry *dagruntime.RunningRegistry
	// CompletionHub wakes WaitForAnalysis callers after the terminal status is
	// persisted.
	CompletionHub *dagruntime.AnalysisCompletionHub
	// Bus is the shared runtime event bus.
	Bus event.Bus
}

// Orchestrator is the dynamic DAG scheduler facade.
//
// It implements the dynamic scheduler contract and is safe for concurrent
// use: every run owns its own execution state, while the lease, event bridge
// and running registry are shared.
type Orchestrator struct {
	repo            interfaces.AnalysisRepository
	workflowRepo    interfaces.WorkflowRepository
	workflowService interfaces.WorkflowService
	containerRepo   interfaces.ContainerRepository
	dispatcher      *dagruntime.NodeDispatcher
	fingerprinter   dagruntime.NodeArtifactFingerprinter
	nodeStopper     *dagruntime.NodeStopSweeper

	opts        Options
	lease       LeaseKeeper
	events      *EventBridge
	publisher   *Publisher
	registry    *dagruntime.RunningRegistry
	completions *dagruntime.AnalysisCompletionWaiter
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
	bus event.Bus,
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
		CompletionHub:   completionHub,
		Bus:             bus,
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

	return &Orchestrator{
		repo:            deps.Analyses,
		workflowRepo:    deps.Workflows,
		workflowService: deps.WorkflowService,
		containerRepo:   deps.Containers,
		dispatcher:      deps.Dispatcher,
		fingerprinter:   deps.Fingerprinter,
		nodeStopper:     dagruntime.NewNodeStopSweeper(deps.Analyses, deps.Dispatcher, deps.Containers),
		opts:            resolved,
		lease:           NewRepositoryLease(deps.Analyses, resolved.LeaseTTL, resolved.HeartbeatInterval),
		events:          NewEventBridge(deps.Bus),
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

	if resume {
		if err := o.prepareNodesForResume(ctx, analysisID); err != nil {
			o.failSubmission(analysisID, err)
			return fmt.Errorf("prepare nodes for resume failed: %w", err)
		}
	}

	graph, err := compileGraph(analysisID, parseAnalysisResult, o.analysisRequestParam(ctx, analysisID), dagDefinition)
	if err != nil {
		o.failSubmission(analysisID, err)
		return fmt.Errorf("compile dynamic dag failed: %w", err)
	}

	runCtx, cancel := context.WithCancel(context.Background())
	o.registry.Register(&dagruntime.RunningEntry{
		AnalysisID:     analysisID,
		TaskName:       fmt.Sprintf("dag-dynamic2-run-%d", analysisID),
		MaxConcurrency: o.opts.Workers,
		QueueSize:      o.opts.ReadyQueueSize,
		PollIntervalMs: o.opts.StopCheckInterval.Milliseconds(),
		Status:         types.AnalysisStatusRunning,
		Cancel:         cancel,
	})

	go o.supervise(runCtx, cancel, analysisID, graph, resume)
	return nil
}

// GetRunningInfo exposes the in-memory running entry so the runtime snapshot
// endpoint can report running_info like the Python implementation.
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

// RequestStop asks the in-process run to stop. It satisfies
// the dynamic scheduler contract; the persisted job_status flag remains the
// cross-instance stop mechanism.
func (o *Orchestrator) RequestStop(analysisID int64) bool {
	if o.registry == nil {
		return false
	}
	return o.registry.RequestStop(analysisID)
}

// supervise owns the run lifecycle: lease heartbeat, terminal status
// resolution, runtime events and persistence of the final job status.
func (o *Orchestrator) supervise(runCtx context.Context, cancel context.CancelFunc, analysisID int64, graph *Graph, resume bool) {
	defer cancel()

	heartbeatStop := make(chan struct{})
	go o.lease.KeepAlive(runCtx, analysisID, heartbeatStop)
	defer close(heartbeatStop)

	o.publisher.PublishDag(dagruntime.EventDagStarted, analysisID, nil)

	status := types.AnalysisStatusFinished
	var runErr error
	switch err := o.execute(runCtx, analysisID, graph, resume); {
	case errors.Is(err, errRunStopped):
		status = types.AnalysisStatusStopped
	case err != nil:
		status = types.AnalysisStatusFailed
		runErr = err
		logger.Warnf(context.Background(), "[Dynamic2DagOrchestrator] run failed, analysis_id=%d err=%v", analysisID, err)
	}
	if o.registry.IsStopping(analysisID) {
		// An explicit in-process stop request wins over the loop result.
		status = types.AnalysisStatusStopped
		runErr = nil
	}

	o.registry.MarkFinished(analysisID, status)
	o.publishTerminalStatus(analysisID, status, runErr)
	o.persistJobStatus(analysisID, status)
	o.completions.Notify(analysisID, status)
}

// publishTerminalStatus emits dag.completed or dag.failed and notifies users.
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

// failSubmission marks a rejected submission as failed.
func (o *Orchestrator) failSubmission(analysisID int64, cause error) {
	if err := o.repo.UpdateAnalysisByID(context.Background(), analysisID, map[string]any{
		"job_status": types.AnalysisStatusFailed,
		"updated_at": time.Now().UTC(),
	}); err != nil {
		logger.Warnf(context.Background(), "[Dynamic2DagOrchestrator] persist failed job status failed, analysis_id=%d err=%v", analysisID, err)
	}
	o.publisher.PublishDag(dagruntime.EventDagFailed, analysisID, map[string]any{"reason": cause.Error()})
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

// analysisRequestParam 返回 analysis 的编译期参数（request_param + analysis_name），
// 供编译器为节点生成 analysis_node.request_param。读取失败时返回空 map（不阻断调度）。
func (o *Orchestrator) analysisRequestParam(ctx context.Context, analysisID int64) map[string]any {
	if o.repo == nil {
		return map[string]any{}
	}
	analysis, err := o.repo.GetAnalysisByID(ctx, analysisID)
	if err != nil {
		return map[string]any{}
	}
	return analysis.CompileParams()
}
