package dag

import (
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
)

func TestResumeNodeStatusForRestart(t *testing.T) {
	cases := []struct {
		name         string
		status       types.AnalysisNodeStatus
		hasContainer bool
		wantStatus   types.AnalysisNodeStatus
		wantReset    bool
	}{
		{name: "submitted always rolls back", status: types.AnalysisNodeStatusSubmitted, hasContainer: false, wantStatus: types.AnalysisNodeStatusReady, wantReset: true},
		{name: "submitted rolls back even with a container", status: types.AnalysisNodeStatusSubmitted, hasContainer: true, wantStatus: types.AnalysisNodeStatusReady, wantReset: true},
		{name: "running without container rolls back", status: types.AnalysisNodeStatusRunning, hasContainer: false, wantStatus: types.AnalysisNodeStatusReady, wantReset: true},
		{name: "running with live container is left alone", status: types.AnalysisNodeStatusRunning, hasContainer: true, wantStatus: "", wantReset: false},
		{name: "ready is untouched", status: types.AnalysisNodeStatusReady, wantStatus: "", wantReset: false},
		{name: "done is untouched", status: types.AnalysisNodeStatusDone, wantStatus: "", wantReset: false},
		{name: "failed is untouched", status: types.AnalysisNodeStatusFailed, wantStatus: "", wantReset: false},
		{name: "skipped is untouched", status: types.AnalysisNodeStatusSkipped, wantStatus: "", wantReset: false},
		{name: "empty status is untouched", status: "", wantStatus: "", wantReset: false},
		{name: "status is case insensitive", status: "RUNNING", wantStatus: types.AnalysisNodeStatusReady, wantReset: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotStatus, gotReset := ResumeNodeStatusForRestart(tc.status, tc.hasContainer)
			if gotReset != tc.wantReset {
				t.Fatalf("ResumeNodeStatusForRestart(%q, %v) reset = %v, want %v", tc.status, tc.hasContainer, gotReset, tc.wantReset)
			}
			if gotStatus != tc.wantStatus {
				t.Fatalf("ResumeNodeStatusForRestart(%q, %v) status = %q, want %q", tc.status, tc.hasContainer, gotStatus, tc.wantStatus)
			}
		})
	}
}
