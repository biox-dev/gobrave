package dag

import (
	"fmt"

	"github.com/biox-dev/gobrave/internal/types"
)

var terminalStatuses = map[types.AnalysisNodeStatus]struct{}{
	types.AnalysisNodeStatusStopped: {},
	types.AnalysisNodeStatusDone:    {},
	types.AnalysisNodeStatusFailed:  {},
	types.AnalysisNodeStatusCached:  {},
	types.AnalysisNodeStatusSkipped: {},
}

var successStatuses = map[types.AnalysisNodeStatus]struct{}{
	types.AnalysisNodeStatusDone:   {},
	types.AnalysisNodeStatusCached: {},
}

var allowedTransitions = map[types.AnalysisNodeStatus]map[types.AnalysisNodeStatus]struct{}{
	types.AnalysisNodeStatusPending: {
		types.AnalysisNodeStatusReady:    {},
		types.AnalysisNodeStatusStopping: {},
		types.AnalysisNodeStatusFailed:   {},
		types.AnalysisNodeStatusSkipped:  {},
	},
	types.AnalysisNodeStatusReady: {
		types.AnalysisNodeStatusSubmitted: {},
		types.AnalysisNodeStatusStopping:  {},
		types.AnalysisNodeStatusFailed:    {},
	},
	types.AnalysisNodeStatusSubmitted: {
		types.AnalysisNodeStatusRunning:  {},
		types.AnalysisNodeStatusStopping: {},
		types.AnalysisNodeStatusFailed:   {},
	},
	types.AnalysisNodeStatusRunning: {
		types.AnalysisNodeStatusStopping: {},
		types.AnalysisNodeStatusDone:     {},
		types.AnalysisNodeStatusFailed:   {},
		types.AnalysisNodeStatusCached:   {},
	},
	types.AnalysisNodeStatusStopping: {
		types.AnalysisNodeStatusStopped: {},
		types.AnalysisNodeStatusFailed:  {},
	},
}

func CanTransition(from types.AnalysisNodeStatus, to types.AnalysisNodeStatus) bool {
	normalizedFrom := from.Canonical()
	normalizedTo := to.Canonical()
	if normalizedFrom == normalizedTo {
		return true
	}
	next, ok := allowedTransitions[normalizedFrom]
	if !ok {
		return false
	}
	_, ok = next[normalizedTo]
	return ok
}

func EnsureTransition(from types.AnalysisNodeStatus, to types.AnalysisNodeStatus) error {
	if !CanTransition(from, to) {
		return fmt.Errorf("invalid dag node transition: %s -> %s", from, to)
	}
	return nil
}

func IsTerminalStatus(status types.AnalysisNodeStatus) bool {
	_, ok := terminalStatuses[status.Canonical()]
	return ok
}

func IsSuccessStatus(status types.AnalysisNodeStatus) bool {
	_, ok := successStatuses[status.Canonical()]
	return ok
}
