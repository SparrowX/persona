package availability

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

type supervisorRunsHost struct {
	Host
	models *models.Component
}

func (h supervisorRunsHost) ConversationMachine(context.Context, string) string {
	return "server"
}

func (h supervisorRunsHost) NodeSession(string, string) (proto.Session, bool) {
	return proto.Session{}, false
}

func (h supervisorRunsHost) Models() *models.Component { return h.models }

type supervisorRunsModelsHost struct {
	models.Host
	base *platformtest.FakeBase
}

func (h supervisorRunsModelsHost) Store() platform.Store { return h.base.Store() }
func (h supervisorRunsModelsHost) Lang(context.Context) i18n.Lang {
	return i18n.En
}
func (h supervisorRunsModelsHost) Settings(context.Context) models.SettingsView {
	return models.NewSettingsView("server", "main", "server", "claude", "", nil, false)
}

func TestSupervisorRunsMainPurpose(t *testing.T) {
	base := platformtest.NewBase(t)
	modelsHost := supervisorRunsModelsHost{base: base}
	component := models.New(modelsHost)
	ctx := context.Background()
	for id, binding := range map[string]assistantwire.ModelBinding{
		models.PurposeMain: {
			Provider: "launcher.claude", Model: "main-model", Effort: "medium",
		},
		models.PurposeSupervise: {
			Provider: "launcher.claude", Model: "supervisor-model", Effort: "high",
		},
	} {
		if err := base.MemStore().PutSetting(ctx, models.ModelRecordKey(id), models.ModelRecord{Binding: binding}); err != nil {
			t.Fatal(err)
		}
	}

	runs := New(supervisorRunsHost{models: component})
	model, effort := runs.SupervisorRuns(ctx, "main-unlisted", SupervisorMain)
	if model != "main-model" || effort != "medium" {
		t.Fatalf("main fallback ran on %q/%q, want main-model/medium", model, effort)
	}
}
