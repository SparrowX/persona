package db

import (
	"encoding/json"
	"errors"
	"testing"
)

func claimedTestAuthority(t *testing.T, d *DB) (HealthAuthority, HealthAuthorityTarget) {
	t.Helper()
	ctx := t.Context()
	target := HealthAuthorityTarget{
		Extension:              "health",
		StorageKey:             "storage-key",
		SpaceID:                "space-1",
		InstallationGeneration: 42,
	}
	if _, err := d.FreezeHealthAuthority(ctx, 1); err != nil {
		t.Fatal(err)
	}
	claimed, err := d.ClaimHealthAuthority(ctx, HealthAuthorityClaim{
		ExpectedEpoch: 2,
		Target:        target,
		Evidence: HealthAuthorityEvidence{
			Source:              "owner-confirmed-migration",
			PackageVersion:      "0.1.0",
			PackageDigest:       "sha256:old",
			AuthorizationDigest: "sha256:owner-auth",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return claimed, target
}

func TestRefreshHealthAuthorityPackageEvidenceRotatesPinsAndAudits(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	claimed, target := claimedTestAuthority(t, d)

	if err := d.RefreshHealthAuthorityPackageEvidence(ctx, claimed.Epoch, target,
		"0.1.1", "sha256:new", "admin UI"); err != nil {
		t.Fatalf("refresh after verified upgrade: %v", err)
	}
	got, err := d.HealthAuthoritySnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != HealthAuthorityClaimed || got.Epoch != claimed.Epoch {
		t.Fatalf("authority state/epoch changed: %+v", got)
	}
	if got.Target != target {
		t.Fatalf("target changed: %+v want %+v", got.Target, target)
	}
	if got.Evidence.PackageVersion != "0.1.1" || got.Evidence.PackageDigest != "sha256:new" {
		t.Fatalf("evidence pins not rotated: %+v", got.Evidence)
	}
	if got.Evidence.Source != "owner-confirmed-migration" ||
		got.Evidence.AuthorizationDigest != "sha256:owner-auth" {
		t.Fatalf("claim subject fields were not preserved: %+v", got.Evidence)
	}

	var actor string
	var detail []byte
	if err := d.pool.QueryRow(ctx, `SELECT actor, detail FROM plugin_audit
		WHERE plugin = $1 AND action = 'claim_evidence_refreshed'`, target.Extension).
		Scan(&actor, &detail); err != nil {
		t.Fatalf("audit row missing: %v", err)
	}
	if actor != "admin UI" {
		t.Fatalf("audit actor = %q, want admin UI", actor)
	}
	var gotDetail map[string]string
	if err := json.Unmarshal(detail, &gotDetail); err != nil {
		t.Fatalf("audit detail: %v", err)
	}
	wantDetail := map[string]string{
		"from_version": "0.1.0", "to_version": "0.1.1",
		"from_digest": "sha256:old", "to_digest": "sha256:new",
	}
	for k, v := range wantDetail {
		if gotDetail[k] != v {
			t.Fatalf("audit detail[%s] = %q, want %q (full %s)", k, gotDetail[k], v, detail)
		}
	}
}

func TestRefreshHealthAuthorityPackageEvidenceFailsClosed(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, d *DB) (int64, HealthAuthorityTarget)
		bad     func(epoch int64, target *HealthAuthorityTarget) (int64, HealthAuthorityTarget)
	}{
		{
			name: "wrong epoch",
			prepare: func(t *testing.T, d *DB) (int64, HealthAuthorityTarget) {
				claimed, target := claimedTestAuthority(t, d)
				return claimed.Epoch, target
			},
			bad: func(epoch int64, target *HealthAuthorityTarget) (int64, HealthAuthorityTarget) {
				return epoch + 1, *target
			},
		},
		{
			name: "wrong storage key",
			prepare: func(t *testing.T, d *DB) (int64, HealthAuthorityTarget) {
				claimed, target := claimedTestAuthority(t, d)
				return claimed.Epoch, target
			},
			bad: func(epoch int64, target *HealthAuthorityTarget) (int64, HealthAuthorityTarget) {
				target.StorageKey = "other-storage"
				return epoch, *target
			},
		},
		{
			name: "wrong space",
			prepare: func(t *testing.T, d *DB) (int64, HealthAuthorityTarget) {
				claimed, target := claimedTestAuthority(t, d)
				return claimed.Epoch, target
			},
			bad: func(epoch int64, target *HealthAuthorityTarget) (int64, HealthAuthorityTarget) {
				target.SpaceID = "other-space"
				return epoch, *target
			},
		},
		{
			name: "wrong generation",
			prepare: func(t *testing.T, d *DB) (int64, HealthAuthorityTarget) {
				claimed, target := claimedTestAuthority(t, d)
				return claimed.Epoch, target
			},
			bad: func(epoch int64, target *HealthAuthorityTarget) (int64, HealthAuthorityTarget) {
				target.InstallationGeneration++
				return epoch, *target
			},
		},
		{
			name: "not claimed",
			prepare: func(t *testing.T, d *DB) (int64, HealthAuthorityTarget) {
				if _, err := d.FreezeHealthAuthority(t.Context(), 1); err != nil {
					t.Fatal(err)
				}
				return 2, HealthAuthorityTarget{
					Extension: "health", StorageKey: "storage-key", SpaceID: "space-1",
					InstallationGeneration: 42,
				}
			},
			bad: func(epoch int64, target *HealthAuthorityTarget) (int64, HealthAuthorityTarget) {
				return epoch, *target
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, ctx := open(t), t.Context()
			enableHealthAuthorityForTest(t, d)
			epoch, target := tc.prepare(t, d)
			epoch, target = tc.bad(epoch, &target)
			before, err := d.HealthAuthoritySnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			err = d.RefreshHealthAuthorityPackageEvidence(ctx, epoch, target,
				"0.1.1", "sha256:new", "admin UI")
			if !errors.Is(err, ErrHealthAuthorityConflict) {
				t.Fatalf("refresh error = %v, want ErrHealthAuthorityConflict", err)
			}
			after, err := d.HealthAuthoritySnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if after.Evidence != before.Evidence || after.Epoch != before.Epoch || after.State != before.State {
				t.Fatalf("authority changed after refused refresh: before=%+v after=%+v", before, after)
			}
			var audits int
			if err := d.pool.QueryRow(ctx,
				`SELECT count(*) FROM plugin_audit WHERE action = 'claim_evidence_refreshed'`).Scan(&audits); err != nil {
				t.Fatal(err)
			}
			if audits != 0 {
				t.Fatalf("refused refresh wrote %d audit rows", audits)
			}
		})
	}
}

func TestRefreshHealthAuthorityPackageEvidenceRejectsIncompleteInput(t *testing.T) {
	d, ctx := open(t), t.Context()
	enableHealthAuthorityForTest(t, d)
	claimed, target := claimedTestAuthority(t, d)
	for _, tc := range []struct {
		name    string
		version string
		digest  string
	}{
		{name: "empty version", version: "", digest: "sha256:new"},
		{name: "empty digest", version: "0.1.1", digest: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := d.RefreshHealthAuthorityPackageEvidence(ctx, claimed.Epoch, target,
				tc.version, tc.digest, "admin UI")
			if !errors.Is(err, ErrHealthAuthorityConflict) {
				t.Fatalf("error = %v, want conflict", err)
			}
		})
	}
}
