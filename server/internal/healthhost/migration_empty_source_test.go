package healthhost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestHealthSourceManifestEmptyIgnoresAssistantWorkoutPointers(t *testing.T) {
	empty := db.HealthMigrationSourceManifest{}
	if !healthSourceManifestEmpty(empty) {
		t.Fatal("zero manifest should be empty")
	}

	for _, pointer := range []string{"assistant.tasks", "assistant.runs"} {
		manifest := db.HealthMigrationSourceManifest{
			HostPointers: map[string]string{pointer: "nonempty-evidence"},
		}
		if healthSourceManifestEmpty(manifest) {
			t.Fatalf("manifest with %s evidence was considered empty", pointer)
		}
	}

	manifest := db.HealthMigrationSourceManifest{
		Settings: db.HealthMigrationSettingsFact{Rows: 1},
	}
	if healthSourceManifestEmpty(manifest) {
		t.Fatal("settings rows make source non-empty")
	}

	manifest = db.HealthMigrationSourceManifest{
		Settings: db.HealthMigrationSettingsFact{WaterPending: true},
	}
	if healthSourceManifestEmpty(manifest) {
		t.Fatal("pending Water state makes source non-empty")
	}
}
