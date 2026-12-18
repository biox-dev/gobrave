package dag

import (
	"fmt"

	"github.com/biox-dev/gobrave/internal/types"
)

// 节点状态常量统一由 types.AnalysisNodeStatus 定义，这里只做兼容别名。
//
// 新代码请直接使用 types.AnalysisNodeStatus*；历史调用方保留 dag.Status* 名称，
// 但取值与 types 枚举完全一致，不再维护第二份字面量。
const (
	StatusPending   = types.AnalysisNodeStatusPending
	StatusReady     = types.AnalysisNodeStatusReady
	StatusSubmitted = types.AnalysisNodeStatusSubmitted
	StatusRunning   = types.AnalysisNodeStatusRunning
	StatusStopping  = types.AnalysisNodeStatusStopping
	StatusStopped   = types.AnalysisNodeStatusStopped
	StatusDone      = types.AnalysisNodeStatusDone
	StatusFailed    = types.AnalysisNodeStatusFailed
	StatusCached    = types.AnalysisNodeStatusCached
	StatusSkipped   = types.AnalysisNodeStatusSkipped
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
