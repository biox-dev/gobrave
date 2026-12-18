package dynamic2

import (
	"context"
	"strconv"
	"strings"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/trace"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
)

// Run tracing for the dynamic2 scheduler.
//
// Every run appends rows to analysis.TraceFile (<workspace_dir>/trace.log):
// a header line, then one row per scheduling observation. Tracing is best
// effort - a blank path or an unwritable file only warns, because a missing
// trace must never fail a run.
const (
	traceEventRunBegin        = "run.begin"
	traceEventRunResume       = "run.resume"
	traceEventRunEnd          = "run.end"
	traceEventNodeCreate      = "node.create"
	traceEventNodeDemote      = "node.demote"
	traceEventNodeRerun       = "node.rerun"
	traceEventNodeAbort       = "node.abort"
	traceEventNodeSubmit      = "node.submit"
	traceEventNodeRunning     = "node.running"
	traceEventNodeCompleted   = "node.completed"
	traceEventNodeFailed      = "node.failed"
	traceEventSubmitCancelled = "node.submit_cancelled"
	traceEventNodeResumeReset = "node.resume_reset"
	traceEventCacheReset      = "cache.reset"
)

// Compile-time proof that the orchestrator can observe reconcile decisions.
var _ ReconcileObserver = (*Orchestrator)(nil)

// traceRegistry returns the per-run tracer registry, creating it lazily so an
// orchestrator assembled directly in tests still works.
func (o *Orchestrator) traceRegistry() *trace.Registry[int64] {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.traces == nil {
		o.traces = trace.NewRegistry[int64]()
	}
	return o.traces
}

// tracer returns the tracer of one run, or nil when the run is not traced.
func (o *Orchestrator) tracer(analysisID int64) *trace.Tracer {
	o.mu.Lock()
	registry := o.traces
	o.mu.Unlock()
	return registry.Get(analysisID)
}

// trace appends one record to the run's trace. A nil tracer drops the row, so
// callers can trace unconditionally.
func (o *Orchestrator) trace(analysisID int64, record *trace.Record) {
	o.tracer(analysisID).Log(record)
}

// openRunTrace starts a fresh trace for one run.
func (o *Orchestrator) openRunTrace(analysis *types.AnalysisWorkflow, resume bool) {
	if analysis == nil {
		return
	}
	path := strings.TrimSpace(analysis.TraceFile())
	if _, err := o.traceRegistry().Open(analysis.ID, path, trace.NodeSchema()); err != nil {
		logger.Warnf(context.Background(),
			"[Dynamic2DagOrchestrator] open run trace failed, analysis_id=%d path=%s err=%v",
			analysis.ID, path, err)
		return
	}

	event := traceEventRunBegin
	if resume {
		event = traceEventRunResume
	}
	o.trace(analysis.ID, trace.New(trace.LevelInfo, event))
}

// closeRunTrace flushes and forgets the trace of a run.
func (o *Orchestrator) closeRunTrace(analysisID int64) {
	o.mu.Lock()
	registry := o.traces
	o.mu.Unlock()
	registry.Close(analysisID)
}

// nodeRecord starts a record carrying the node's identifying columns.
func nodeRecord(level string, event string, node *types.AnalysisNode) *trace.Record {
	record := trace.New(level, event)
	if node == nil {
		return record
	}
	return record.
		Set(trace.ColumnAnalysisNodeID, node.AnalysisNodeID).
		Set(trace.ColumnNodeID, node.NodeID).
		Set(trace.ColumnNodeName, node.Name).
		Set(trace.ColumnSampleID, node.SampleID).
		SetInt(trace.ColumnScriptID, node.ScriptID)
}

// nodeEventLevel rates a node transition: a skipped node is worth noticing.
func nodeEventLevel(status types.AnalysisNodeStatus) string {
	if status.Canonical() == types.AnalysisNodeStatusSkipped {
		return trace.LevelWarn
	}
	return trace.LevelInfo
}

// nodeTraceFilter is the dynamic2 sink whitelist: terminal transitions (which
// can change derived readiness) plus the running transition (needed for trace).
func nodeTraceFilter(evt dagruntime.RuntimeEvent) bool {
	if dagruntime.SchedulerEventFilter(evt) {
		return true
	}
	return isNodeRunningEvent(evt)
}

// isNodeRunningEvent reports whether evt is the running transition.
func isNodeRunningEvent(evt dagruntime.RuntimeEvent) bool {
	return strings.TrimSpace(evt.Name) == dagruntime.EventNodeRunning
}

// runtimeEventToTraceEvent maps a bus event to its trace name and level.
func runtimeEventToTraceEvent(name string) (string, string) {
	switch strings.TrimSpace(name) {
	case dagruntime.EventNodeRunning:
		return traceEventNodeRunning, trace.LevelInfo
	case dagruntime.EventNodeFailed:
		return traceEventNodeFailed, trace.LevelError
	default:
		return traceEventNodeCompleted, trace.LevelInfo
	}
}

// traceNodeEvent records one runtime node transition delivered to the sink.
func (o *Orchestrator) traceNodeEvent(ctx context.Context, analysisID int64, evt dagruntime.RuntimeEvent) {
	tracer := o.tracer(analysisID)
	if tracer == nil {
		return
	}

	event, level := runtimeEventToTraceEvent(evt.Name)
	node, err := o.repo.GetAnalysisNodeByID(ctx, evt.AnalysisNodeID)
	if err != nil || node == nil {
		logger.Debugf(ctx,
			"[Dynamic2DagOrchestrator] resolve traced node failed, analysis_id=%d analysis_node_pk=%d err=%v",
			analysisID, evt.AnalysisNodeID, err)
		tracer.Log(trace.New(level, event).
			Set(trace.ColumnNodeID, evt.NodeID).
			Set(trace.ColumnStatus, toString(evt.Payload["status"])).
			Set(trace.ColumnError, toString(evt.Payload["error"])))
		return
	}

	status := strings.TrimSpace(toString(evt.Payload["status"]))
	if status == "" {
		status = node.Status.String()
	}
	errorMessage := strings.TrimSpace(toString(evt.Payload["error"]))
	if errorMessage == "" {
		errorMessage = strings.TrimSpace(node.ErrorMessage)
	}

	tracer.Log(nodeRecord(level, event, node).
		Set(trace.ColumnStatus, status).
		Set(trace.ColumnError, errorMessage))
}

// NodeCreated implements ReconcileObserver.
func (o *Orchestrator) NodeCreated(node *types.AnalysisNode) {
	if node == nil {
		return
	}
	o.trace(node.AnalysisID, nodeRecord(nodeEventLevel(node.Status), traceEventNodeCreate, node).
		Set(trace.ColumnStatus, node.Status.String()))
}

// NodeDemoted implements ReconcileObserver.
func (o *Orchestrator) NodeDemoted(node *types.AnalysisNode) {
	if node == nil {
		return
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelInfo, traceEventNodeDemote, node).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusPending.String()).
		Set(trace.ColumnRerunReason, "upstream not satisfied"))
}

// NodeRerun implements ReconcileObserver.
func (o *Orchestrator) NodeRerun(node *types.AnalysisNode, reason string) {
	if node == nil {
		return
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelWarn, traceEventNodeRerun, node).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusReady.String()).
		Set(trace.ColumnRerunReason, reason))
}

// NodeAborted implements ReconcileObserver.
func (o *Orchestrator) NodeAborted(node *types.AnalysisNode) {
	if node == nil {
		return
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelWarn, traceEventNodeAbort, node).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusSkipped.String()).
		Set(trace.ColumnError, abortReason))
}

// traceResumeReset records a node rolled back by crash recovery.
func (o *Orchestrator) traceResumeReset(node *types.AnalysisNode, fromStatus, toStatus types.AnalysisNodeStatus) {
	if node == nil {
		return
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelWarn, traceEventNodeResumeReset, node).
		Set(trace.ColumnStatus, toStatus.String()).
		Set(trace.ColumnRerunReason, "reset from "+fromStatus.String()+" after crash recovery"))
}

// traceCacheReset records that the persisted graph was cleared for rerun_all.
func (o *Orchestrator) traceCacheReset(analysisID int64, cacheType int) {
	o.trace(analysisID, trace.New(trace.LevelWarn, traceEventCacheReset).
		Set(trace.ColumnRerunReason, "cache_type "+strconv.Itoa(cacheType)+" resets the persisted graph"))
}

// traceNodeSubmit records a claimed node handed to the worker pool.
func (o *Orchestrator) traceNodeSubmit(node *types.AnalysisNode) {
	if node == nil {
		return
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelInfo, traceEventNodeSubmit, node).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusSubmitted.String()))
}

// traceSubmitCancelled records a claim that was cancelled before reaching a worker.
func (o *Orchestrator) traceSubmitCancelled(node *types.AnalysisNode) {
	if node == nil {
		return
	}
	o.trace(node.AnalysisID, nodeRecord(trace.LevelWarn, traceEventSubmitCancelled, node).
		Set(trace.ColumnStatus, types.AnalysisNodeStatusSubmitted.String()).
		Set(trace.ColumnError, "cancelled before the node reached a worker"))
}
