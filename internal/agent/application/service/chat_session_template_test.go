package service_test

import (
	"context"
	"errors"
	"testing"

	agentrepository "github.com/biox-dev/gobrave/internal/agent/application/repository"
	agentservice "github.com/biox-dev/gobrave/internal/agent/application/service"
	agenttypes "github.com/biox-dev/gobrave/internal/agent/types"
	"github.com/biox-dev/gobrave/internal/config"
	coretypes "github.com/biox-dev/gobrave/internal/types"
	"gorm.io/gorm"
)

type fakeContainerTemplateLookup struct {
	defs map[int64]*coretypes.ContainerTemplateDefinition
}

func (f *fakeContainerTemplateLookup) GetContainerTemplateDefinitionByID(_ context.Context, id int64) (*coretypes.ContainerTemplateDefinition, error) {
	def, ok := f.defs[id]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	return def, nil
}

func TestGetSessionFillsContainerTemplateName(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: t.TempDir()}}
	sessions := agentservice.NewSessionService(agentrepository.NewGormSessionStore(db, cfg))
	messages := agentservice.NewMessageService(agentrepository.NewGormMessageStore(db))
	lookup := &fakeContainerTemplateLookup{defs: map[int64]*coretypes.ContainerTemplateDefinition{
		2109711590457610240: {ID: 2109711590457610240, Name: "RStudio Server"},
	}}
	chat := agentservice.NewChatService(nil, sessions, messages, nil, lookup)

	sess, err := sessions.Create(ctx, agenttypes.SessionCreateParams{UserID: 1, ProjectID: 1, Title: "t"})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}
	sess.ContainerTemplateID = 2109711590457610240
	if _, err := sessions.Save(ctx, sess); err != nil {
		t.Fatalf("Save session: %v", err)
	}

	detail, err := chat.GetSession(ctx, sess.ID, agentservice.SessionMessageQuery{})
	if err != nil {
		t.Fatalf("GetSession: %v", err)
	}
	if detail.ContainerTemplateName != "RStudio Server" {
		t.Fatalf("ContainerTemplateName = %q, want %q", detail.ContainerTemplateName, "RStudio Server")
	}
}

func TestUpdateSessionContainerTemplate(t *testing.T) {
	ctx := context.Background()
	db := newTestDB(t)
	cfg := &config.Config{Storage: &config.StorageConfig{BaseDir: t.TempDir()}}
	sessions := agentservice.NewSessionService(agentrepository.NewGormSessionStore(db, cfg))
	messages := agentservice.NewMessageService(agentrepository.NewGormMessageStore(db))
	lookup := &fakeContainerTemplateLookup{defs: map[int64]*coretypes.ContainerTemplateDefinition{
		1: {ID: 1, Name: "RStudio Server"},
	}}
	chat := agentservice.NewChatService(nil, sessions, messages, nil, lookup)

	sess, err := sessions.Create(ctx, agenttypes.SessionCreateParams{UserID: 1, ProjectID: 1, Title: "t"})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	updated, err := chat.UpdateSessionContainerTemplate(ctx, sess.ID, 1)
	if err != nil {
		t.Fatalf("UpdateSessionContainerTemplate: %v", err)
	}
	if updated.ContainerTemplateID != 1 || updated.ContainerTemplateName != "RStudio Server" {
		t.Fatalf("updated = %+v, want template 1 / RStudio Server", updated)
	}
	saved, err := sessions.Get(ctx, sess.ID)
	if err != nil {
		t.Fatalf("Get session: %v", err)
	}
	if saved.ContainerTemplateID != 1 {
		t.Fatalf("persisted ContainerTemplateID = %d, want 1", saved.ContainerTemplateID)
	}

	if _, err := chat.UpdateSessionContainerTemplate(ctx, sess.ID, 999); !errors.Is(err, agentservice.ErrContainerTemplateNotFound) {
		t.Fatalf("missing template error = %v, want ErrContainerTemplateNotFound", err)
	}
}
