package fsm

import (
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
)

func TestTransition_AllowsSuccessfulRetryAndMergedStates(t *testing.T) {
	f := &FSM{}

	allowed := [][2]types.ContainerStatus{
		{types.ContainerFailed, types.ContainerCreating},
		{types.ContainerFailed, types.ContainerStarting},
		{types.ContainerFailed, types.ContainerReCreating},
		{types.ContainerReCreating, types.ContainerCreating},
		{types.ContainerStopped, types.ContainerStarting},
		{types.ContainerCreating, types.ContainerDeleting},
		{types.ContainerRunning, types.ContainerReCreating},
		{types.ContainerStarting, types.ContainerRunning},
	}
	for _, pair := range allowed {
		if err := f.Transition(pair[0], pair[1]); err != nil {
			t.Fatalf("expected transition %s -> %s allowed, got %v", pair[0], pair[1], err)
		}
	}
}

func TestTransition_RejectsInvalidAndDeletedTerminal(t *testing.T) {
	f := &FSM{}

	if err := f.Transition(types.ContainerRunning, types.ContainerCreating); err == nil {
		t.Fatalf("expected running -> creating to be rejected")
	}
	if err := f.Transition(types.ContainerDeleted, types.ContainerCreating); err == nil {
		t.Fatalf("expected deleted to be terminal")
	}
}
