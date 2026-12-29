package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// fakeSessionReader 是最小的 SessionReader 实现，用于验证 get_session 工具行为。
type fakeSessionReader struct {
	called       bool
	gotSessionID int64
	gotUserID    int64
	snapshot     runtimecontext.SessionSnapshot
	err          error
}

func (f *fakeSessionReader) GetSession(_ context.Context, sessionID, userID int64) (runtimecontext.SessionSnapshot, error) {
	f.called = true
	f.gotSessionID = sessionID
	f.gotUserID = userID
	return f.snapshot, f.err
}

func TestGetSessionReturnsSnapshot(t *testing.T) {
	reader := &fakeSessionReader{snapshot: runtimecontext.SessionSnapshot{
		SessionID:             42,
		Title:                 "差异分析 v2",
		Resources:             []string{string(agenttypes.SessionResourceTypeScript), string(agenttypes.SessionResourceTypePlan)},
		ContainerTemplateID:   555,
		ContainerTemplateName: "RStudio Server",
	}}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	out, err := GetSession(reader).Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !reader.called {
		t.Fatal("reader should be called")
	}
	if reader.gotSessionID != 42 || reader.gotUserID != 7 {
		t.Fatalf("session/user = %d/%d, want 42/7", reader.gotSessionID, reader.gotUserID)
	}
	result, ok := out.(GetSessionOutput)
	if !ok {
		t.Fatalf("output type = %T", out)
	}
	if result.SessionID != 42 || result.Title != "差异分析 v2" {
		t.Fatalf("output = %+v", result)
	}
	wantResources := []agenttypes.SessionResourceType{agenttypes.SessionResourceTypeScript, agenttypes.SessionResourceTypePlan}
	if !slices.Equal(result.Resources, wantResources) {
		t.Fatalf("output resources = %v, want %v", result.Resources, wantResources)
	}
	if result.ContainerTemplateID != 555 || result.ContainerTemplateName != "RStudio Server" {
		t.Fatalf("container template = %d/%q, want 555/%q", result.ContainerTemplateID, result.ContainerTemplateName, "RStudio Server")
	}
	if result.Error != "" {
		t.Fatalf("unexpected error field: %q", result.Error)
	}
}

func TestGetSessionReaderErrorReportedInOutput(t *testing.T) {
	reader := &fakeSessionReader{err: errors.New("session 42 does not belong to the current user")}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	out, err := GetSession(reader).Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	result, ok := out.(GetSessionOutput)
	if !ok {
		t.Fatalf("output type = %T", out)
	}
	if result.Error == "" {
		t.Fatal("error should be reported in output, not returned as tool error")
	}
	if result.SessionID != 42 {
		t.Fatalf("session id = %d, want 42", result.SessionID)
	}
}

func TestGetSessionMissingSessionID(t *testing.T) {
	reader := &fakeSessionReader{}
	ctx := context.Background()

	if _, err := GetSession(reader).Execute(ctx, json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error when session_id is missing")
	}
	if reader.called {
		t.Fatal("reader should not be called without session facts")
	}
}

func TestGetSessionPermissionDenied(t *testing.T) {
	reader := &fakeSessionReader{}
	requester := &denySessionUpdateRequester{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})
	ctx = tool.WithPermissionRequester(ctx, requester)

	if _, err := GetSession(reader).Execute(ctx, json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected permission denied error")
	}
	if reader.called {
		t.Fatal("reader should not be called on denial")
	}
	if requester.got.ToolName != GetSessionToolName || requester.got.Action != "read" {
		t.Fatalf("permission request = %+v", requester.got)
	}
}
