// Package dynamic2 implements the refactored dynamic (Nextflow-like) DAG
// scheduler used by gobrave analyses.
//
// # Architecture
//
// The scheduler is a data-driven reconciliation loop over an immutable compiled
// graph:
//
//	Graph              immutable, indexed view of the compiled workflow
//	passState          derived readiness/blocking view over persisted rows
//	Reconciler         turns templates into analysis_node rows and applies cache policy
//	runProgress        the only per-run memory (claimed nodes + failure freeze)
//	RuntimeEngine      atomic ready-node claim + snapshot (internal/dag)
//	WorkerPool         bounded dispatch to the NodeDispatcher
//
// # Derived state, not replicated state
//
// Every reconcile pass re-reads the persisted analysis_node rows and derives
// "satisfied", "blocked" and "canRun" from them. Nothing about readiness is
// carried in memory between passes, so a cache-invalidated ancestor, a
// concurrent edit or a crash-restart can never leave the scheduler out of sync
// with the database. The only things remembered across passes are:
//
//   - which nodes this run claimed (so a failure produced by this run freezes
//     the run, while an inherited failure is still revivable by the cache
//     policy), and
//   - whether the run has frozen (so a failed node is never re-queued in a
//     livelock).
//
// # Event driven with a watchdog
//
// Node completion/failure events arrive through the shared process-wide
// EventRouter as an analysis-scoped AnalysisEventSink. They wake the loop for
// an immediate reconcile pass; the periodic watchdog repeats the same pass so
// a dropped or overflowed event can never stall a run. A sink overflow turns
// into a dirty flag + wake signal instead of losing the wake-up.
//
// # Request flow limit
//
// Dispatch respects analysis.EffectiveQueueSize(): submitted/running/stopping
// nodes count against the flow slot budget, so a wide graph cannot launch an
// unbounded number of containers at once.
//
// # Design patterns
//
//   - Facade:     Orchestrator hides the lifecycle from callers.
//   - Builder:    NodeBuilder adapts typed templates to internal/dag/nodebuild.
//   - Strategy:   cache policy (shared internal/dag registry) and RetryPolicy.
//   - Observer:   ReconcileObserver lets the reconciler trace decisions without
//     depending on the trace subsystem.
//   - State:      passState derives node readiness from persisted rows.
//
// # Extension points
//
// Dependencies are injected explicitly and tunables through functional Options,
// so behaviour can be replaced without touching the run loop.
package dynamic2
