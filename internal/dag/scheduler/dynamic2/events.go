package dynamic2

import (
	"time"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/event"
)

// Publisher emits DAG runtime events through the shared bus.
//
// Inbound events are delivered through the process-wide EventRouter (see
// orchestrator.go), so the scheduler subscribes only once and never leaks a
// bus subscriber per run. Publishing is the opposite direction and stays a thin
// wrapper so the bus dependency remains injectable.
type Publisher struct {
	bus event.Bus
}

// NewPublisher creates a publisher. A nil bus makes publishing a no-op.
func NewPublisher(bus event.Bus) *Publisher {
	return &Publisher{bus: bus}
}

// PublishDag emits a run level event.
func (p *Publisher) PublishDag(name string, analysisID int64, payload map[string]any) {
	p.publish(dagruntime.RuntimeEvent{
		Name:       name,
		AnalysisID: analysisID,
		OccurredAt: time.Now().UTC(),
		Payload:    payload,
	})
}

// PublishNode emits a node level event.
func (p *Publisher) PublishNode(name string, analysisID int64, nodeID string, analysisNodeID int64) {
	p.publish(dagruntime.RuntimeEvent{
		Name:           name,
		AnalysisID:     analysisID,
		AnalysisNodeID: analysisNodeID,
		NodeID:         nodeID,
		OccurredAt:     time.Now().UTC(),
	})
}

func (p *Publisher) publish(evt dagruntime.RuntimeEvent) {
	if p == nil || p.bus == nil {
		return
	}
	p.bus.Publish(evt)
}
