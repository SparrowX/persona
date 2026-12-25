package healthhost

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

func TestMigrationReportDigestIgnoresLiveAvailableBytes(t *testing.T) {
	base := MigrationPreflightReport{
		OK:                true,
		FormatVersion:     MigrationFormatVersion,
		ManagerID:         "manager-test",
		Epoch:             1,
		RequiredFreeBytes: 4096,
		AvailableBytes:    1 << 40,
		Checks: []MigrationCheck{
			{ID: "capacity", Passed: true},
			{ID: "authority_legacy", Passed: true},
		},
	}

	first := migrationReportDigest(base)
	changed := base
	changed.AvailableBytes = (1 << 40) - 4096
	if second := migrationReportDigest(changed); first != second {
		t.Fatalf("available-byte change changed confirmation digest: %x vs %x", first, second)
	}

	canonical := migrationReportCanonical(base)
	var fields map[string]any
	if err := json.Unmarshal(canonical, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["available_bytes"] != float64(0) {
		t.Fatalf("canonical available_bytes = %v, want zero", fields["available_bytes"])
	}
	if fields["required_free_bytes"] != float64(4096) {
		t.Fatalf("required bytes were not bound into digest: %v", fields["required_free_bytes"])
	}

	checks, ok := fields["checks"].([]any)
	if !ok || len(checks) != 2 {
		t.Fatalf("capacity checks = %#v", fields["checks"])
	}
	capacity, ok := checks[0].(map[string]any)
	if !ok || capacity["id"] != "capacity" || capacity["passed"] != true {
		t.Fatalf("capacity check was not bound into digest: %#v", checks[0])
	}

	requiredChanged := base
	requiredChanged.RequiredFreeBytes = 8192
	if migrationReportDigest(requiredChanged) == first {
		t.Fatal("required free bytes change did not change confirmation digest")
	}

	capacityFailed := base
	capacityFailed.OK = false
	capacityFailed.Checks = []MigrationCheck{{ID: "capacity", Passed: false}}
	capacityFailed.FailedChecks = []string{"capacity"}
	if migrationReportDigest(capacityFailed) == first {
		t.Fatal("capacity failure change did not change confirmation digest")
	}
}

func TestMigrationReportCanonicalPreservesSourceIdentity(t *testing.T) {
	report := MigrationPreflightReport{
		OK:             true,
		FormatVersion:  MigrationFormatVersion,
		Epoch:          1,
		SourceDigest:   "sha256:source",
		SourceRows:     7,
		DatabaseBytes:  1234,
		AvailableBytes: 1 << 40,
		Backup: db.HealthMigrationBackupEvidence{
			ID: "backup", Digest: "sha256:backup", Verified: true, Protected: true,
		},
	}

	if migrationReportDigest(report) == migrationReportDigest(MigrationPreflightReport{}) {
		t.Fatal("nonempty source identity did not affect the report digest")
	}

	withOtherAvailable := report
	withOtherAvailable.AvailableBytes = 42
	if migrationReportDigest(report) != migrationReportDigest(withOtherAvailable) {
		t.Fatal("available bytes unexpectedly affected source identity digest")
	}
}
