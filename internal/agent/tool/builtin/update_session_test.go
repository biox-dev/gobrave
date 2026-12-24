package builtin

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/biox-dev/gobrave/internal/agent/runtimecontext"
	"github.com/biox-dev/gobrave/internal/agent/tool"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
)

// fakeSessionUpdater 是最小的 SessionUpdater 实现，用于验证工具行为。
type fakeSessionUpdater struct {
	called       bool
	gotSessionID int64
	gotUserID    int64
	gotParams    runtimecontext.SessionUpdateParams
}

func (f *fakeSessionUpdater) UpdateSession(_ context.Context, sessionID, userID int64, params runtimecontext.SessionUpdateParams) (runtimecontext.SessionUpdateResult, error) {
	f.called = true
	f.gotSessionID = sessionID
	f.gotUserID = userID
	f.gotParams = params
	result := runtimecontext.SessionUpdateResult{SessionID: sessionID}
	if params.Title != nil {
		result.TitleUpdated = true
		result.Title = *params.Title
	}
	if params.Resources != nil {
		result.ResourcesUpdated = true
		result.Resources = *params.Resources
	}
	if params.ContainerTemplateID != nil {
		result.ContainerTemplateUpdated = true
		result.ContainerTemplateID = *params.ContainerTemplateID
	}
	return result, nil
}

// denySessionUpdateRequester 记录授权请求并一律拒绝。
type denySessionUpdateRequester struct {
	got tool.PermissionRequest
}

func (d *denySessionUpdateRequester) RequestPermission(_ context.Context, req tool.PermissionRequest) bool {
	d.got = req
	return false
}

func TestUpdateSessionTitleOnlyKeepsResources(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	out, err := UpdateSession(u).Execute(ctx,
		json.RawMessage(`{"title":"  \"差异分析  v2\"。\n"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if u.gotSessionID != 42 || u.gotUserID != 7 {
		t.Fatalf("session/user = %d/%d, want 42/7", u.gotSessionID, u.gotUserID)
	}
	if u.gotParams.Title == nil || *u.gotParams.Title != "差异分析 v2" {
		t.Fatalf("title = %v, want %q", u.gotParams.Title, "差异分析 v2")
	}
	if u.gotParams.Resources != nil {
		t.Fatalf("resources should stay untouched, got %v", *u.gotParams.Resources)
	}
	result, ok := out.(UpdateSessionOutput)
	if !ok {
		t.Fatalf("output type = %T", out)
	}
	if result.SessionID != 42 || result.Title != "差异分析 v2" {
		t.Fatalf("output = %+v", result)
	}
	if result.Resources != nil {
		t.Fatalf("output resources should be empty, got %v", result.Resources)
	}
}

func TestUpdateSessionResourcesOnlyKeepsTitle(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	out, err := UpdateSession(u).Execute(ctx,
		json.RawMessage(`{"resources":["script"," plan ","script"]}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if u.gotParams.Title != nil {
		t.Fatalf("title should stay untouched, got %q", *u.gotParams.Title)
	}
	if u.gotParams.Resources == nil {
		t.Fatal("resources should be updated")
	}
	want := []string{string(agenttypes.SessionResourceTypeScript), string(agenttypes.SessionResourceTypePlan)}
	if !slices.Equal(*u.gotParams.Resources, want) {
		t.Fatalf("resources = %v, want %v", *u.gotParams.Resources, want)
	}
	result, ok := out.(UpdateSessionOutput)
	if !ok {
		t.Fatalf("output type = %T", out)
	}
	if result.Title != "" {
		t.Fatalf("output title should be empty, got %q", result.Title)
	}
	wantOutput := []agenttypes.SessionResourceType{agenttypes.SessionResourceTypeScript, agenttypes.SessionResourceTypePlan}
	if !slices.Equal(result.Resources, wantOutput) {
		t.Fatalf("output resources = %v, want %v", result.Resources, wantOutput)
	}
}

func TestUpdateSessionClearsResourcesWithEmptyList(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{"resources":[]}`)); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if u.gotParams.Resources == nil || len(*u.gotParams.Resources) != 0 {
		t.Fatalf("resources = %v, want empty non-nil list", u.gotParams.Resources)
	}
}

func TestUpdateSessionUpdatesBoth(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	out, err := UpdateSession(u).Execute(ctx,
		json.RawMessage(`{"title":"新标题","resources":["workflow"]}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if u.gotParams.Title == nil || *u.gotParams.Title != "新标题" {
		t.Fatalf("title = %v", u.gotParams.Title)
	}
	if u.gotParams.Resources == nil || !slices.Equal(*u.gotParams.Resources, []string{string(agenttypes.SessionResourceTypeWorkflow)}) {
		t.Fatalf("resources = %v", u.gotParams.Resources)
	}
	result := out.(UpdateSessionOutput)
	if result.Title != "新标题" || !slices.Equal(result.Resources, []agenttypes.SessionResourceType{agenttypes.SessionResourceTypeWorkflow}) {
		t.Fatalf("output = %+v", result)
	}
}

func TestUpdateSessionRequiresSessionID(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{UserID: 7})

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{"title":"x"}`)); err == nil {
		t.Fatal("expected error for missing session id")
	}
	if u.called {
		t.Fatal("updater should not be called")
	}
}

func TestUpdateSessionRequiresAtLeastOneField(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected error when neither title, resources nor container_template_id is provided")
	}
	if u.called {
		t.Fatal("updater should not be called")
	}
}

func TestUpdateSessionContainerTemplateID(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	out, err := UpdateSession(u).Execute(ctx,
		json.RawMessage(`{"container_template_id":"@container:777"}`))
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if u.gotParams.ContainerTemplateID == nil || *u.gotParams.ContainerTemplateID != 777 {
		t.Fatalf("container_template_id = %v, want 777", u.gotParams.ContainerTemplateID)
	}
	if u.gotParams.Title != nil || u.gotParams.Resources != nil {
		t.Fatalf("title / resources should stay untouched, got title=%v resources=%v", u.gotParams.Title, u.gotParams.Resources)
	}
	result, ok := out.(UpdateSessionOutput)
	if !ok {
		t.Fatalf("output type = %T", out)
	}
	if result.ContainerTemplateID != 777 {
		t.Fatalf("output container_template_id = %d, want 777", result.ContainerTemplateID)
	}
}

func TestUpdateSessionRejectsEmptyContainerTemplateID(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{"container_template_id":"  "}`)); err == nil {
		t.Fatal("expected error for empty container_template_id")
	}
	if u.called {
		t.Fatal("updater should not be called")
	}
}

func TestUpdateSessionRejectsInvalidContainerTemplateID(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{"container_template_id":"abc"}`)); err == nil {
		t.Fatal("expected error for invalid container_template_id")
	}
	if u.called {
		t.Fatal("updater should not be called")
	}
}

func TestUpdateSessionRejectsEmptyTitle(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{"title":"  \"\"  "}`)); err == nil {
		t.Fatal("expected error for empty title")
	}
	if u.called {
		t.Fatal("updater should not be called")
	}
}

func TestUpdateSessionRejectsInvalidResourceType(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{"resources":["script","unknown"]}`)); err == nil {
		t.Fatal("expected error for invalid resource type")
	}
	if u.called {
		t.Fatal("updater should not be called")
	}
}

func TestUpdateSessionTruncatesLongTitle(t *testing.T) {
	u := &fakeSessionUpdater{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})

	long := strings.Repeat("标", sessionTitleMaxRunes+10)
	if _, err := UpdateSession(u).Execute(ctx, mustJSON(t, map[string]string{"title": long})); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if u.gotParams.Title == nil {
		t.Fatal("title should be set")
	}
	if got := len([]rune(*u.gotParams.Title)); got != sessionTitleMaxRunes {
		t.Fatalf("title length = %d, want %d", got, sessionTitleMaxRunes)
	}
}

func TestUpdateSessionPermissionDenied(t *testing.T) {
	u := &fakeSessionUpdater{}
	requester := &denySessionUpdateRequester{}
	ctx := tool.WithTaskFacts(context.Background(), agenttypes.TaskFacts{SessionID: 42, UserID: 7})
	ctx = tool.WithPermissionRequester(ctx, requester)

	if _, err := UpdateSession(u).Execute(ctx, json.RawMessage(`{"title":"new"}`)); err == nil {
		t.Fatal("expected permission denied error")
	}
	if u.called {
		t.Fatal("updater should not be called on denial")
	}
	if requester.got.ToolName != UpdateSessionToolName || requester.got.Action != "write" {
		t.Fatalf("permission request = %+v", requester.got)
	}
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return data
}
