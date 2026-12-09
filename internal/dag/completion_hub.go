package dag

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/biox-dev/gobrave/internal/types"
)

// AnalysisCompletionHub fans out analysis run completion notifications to waiters.
//
// It is an in-process signal, not an event bus: the scheduler calls Notify right
// after it has persisted the terminal job_status, so a waiter that wakes up can
// immediately read a consistent analysis row (status / node distribution /
// logs). Callers therefore never have to poll the database.
//
// The hub deliberately keeps no completion history. AnalysisCompletionWaiter
// compensates for a run that finished before a waiter registered by checking the
// persisted status once after registering; see AnalysisCompletionWaiter.Wait.
type AnalysisCompletionHub struct {
	mu      sync.Mutex
	waiters map[int64]map[chan string]struct{}
}

// NewAnalysisCompletionHub builds an empty hub. The caller owns one instance per
// process and injects it into every scheduler, so all schedulers share the same
// waiter set.
func NewAnalysisCompletionHub() *AnalysisCompletionHub {
	return &AnalysisCompletionHub{waiters: make(map[int64]map[chan string]struct{})}
}

// Register adds a waiter for analysisID and returns the channel that receives the
// terminal status, plus a cancel func that must be called when the waiter stops
// waiting. The cancel func is idempotent.
func (h *AnalysisCompletionHub) Register(analysisID int64) (<-chan string, func()) {
	if h == nil || analysisID <= 0 {
		return nil, func() {}
	}

	ch := make(chan string, 1)
	h.mu.Lock()
	set := h.waiters[analysisID]
	if set == nil {
		set = make(map[chan string]struct{})
		h.waiters[analysisID] = set
	}
	set[ch] = struct{}{}
	h.mu.Unlock()

	var once sync.Once
	cancel := func() {
		once.Do(func() {
			h.mu.Lock()
			set := h.waiters[analysisID]
			if set != nil {
				delete(set, ch)
				if len(set) == 0 {
					delete(h.waiters, analysisID)
				}
			}
			h.mu.Unlock()
		})
	}
	return ch, cancel
}

// Notify delivers the terminal status to every current waiter for analysisID.
//
// Delivery is non-blocking, so a slow waiter can never stall the scheduler: a
// waiter that misses the buffered send still observes the persisted terminal
// status when it re-reads the analysis row. Notifying twice is safe.
func (h *AnalysisCompletionHub) Notify(analysisID int64, status string) {
	if h == nil || analysisID <= 0 {
		return
	}

	h.mu.Lock()
	set := h.waiters[analysisID]
	delete(h.waiters, analysisID)
	h.mu.Unlock()

	for ch := range set {
		select {
		case ch <- status:
		default:
		}
	}
}

// AnalysisStatusReader reads the persisted status of one analysis. It is the
// only repository capability the waiter needs, which keeps it easy to fake in
// tests; interfaces.AnalysisRepository satisfies it.
type AnalysisStatusReader interface {
	GetAnalysisByID(ctx context.Context, analysisID int64) (*types.AnalysisWorkflow, error)
}

// AnalysisCompletionWaiter waits for one analysis run to complete.
//
// It pairs the hub with the analysis status reader so Wait can close the
// StartAsync → WaitForAnalysis race without polling: the scheduler persists the
// terminal status before calling Notify, so a single read after registering is
// enough to catch a run that already finished.
type AnalysisCompletionWaiter struct {
	hub  *AnalysisCompletionHub
	repo AnalysisStatusReader
}

// NewAnalysisCompletionWaiter builds a waiter over the shared hub.
func NewAnalysisCompletionWaiter(hub *AnalysisCompletionHub, repo AnalysisStatusReader) *AnalysisCompletionWaiter {
	return &AnalysisCompletionWaiter{hub: hub, repo: repo}
}

// Notify reports that analysisID reached status. Schedulers call it after
// persisting the terminal job_status.
func (w *AnalysisCompletionWaiter) Notify(analysisID int64, status string) {
	if w == nil || w.hub == nil {
		return
	}
	w.hub.Notify(analysisID, status)
}

// Wait blocks until analysisID reaches a terminal job_status and returns it.
//
// Registering before the persisted-state check means the two orderings are both
// safe:
//   - the run finishes before Wait is called: Notify has already run after the
//     status write, so the read sees the terminal status;
//   - the run finishes after registration: Notify wakes the waiter.
//
// err is non-nil only when the wait could not be served (missing hub, repository
// error) or ctx ended (timeout / cancellation).
func (w *AnalysisCompletionWaiter) Wait(ctx context.Context, analysisID int64) (string, error) {
	if analysisID <= 0 {
		return "", fmt.Errorf("analysis_id is required")
	}
	if w == nil || w.hub == nil {
		return "", fmt.Errorf("analysis completion hub is not configured")
	}

	done, cancel := w.hub.Register(analysisID)
	defer cancel()

	if w.repo != nil {
		analysis, err := w.repo.GetAnalysisByID(ctx, analysisID)
		if err != nil {
			return "", fmt.Errorf("load analysis %d: %w", analysisID, err)
		}
		if analysis != nil && IsAnalysisTerminalStatus(analysis.JobStatus) {
			return analysis.JobStatus, nil
		}
	}

	select {
	case status := <-done:
		if strings.TrimSpace(status) == "" {
			return "", fmt.Errorf("analysis %d completed without a status", analysisID)
		}
		return status, nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// IsAnalysisTerminalStatus reports whether status is a terminal analysis
// job_status (finished / failed / stopped).
func IsAnalysisTerminalStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case types.AnalysisStatusFinished, types.AnalysisStatusFailed, types.AnalysisStatusStopped:
		return true
	}
	return false
}
