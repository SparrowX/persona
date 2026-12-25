package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/update"
)

func seedRuntimeReusedTool(t *testing.T, home string, migrated bool) (hostBin, legacyBin, machineBin string) {
	t.Helper()
	hostBin = filepath.Join(t.TempDir(), "fakenode")
	if err := os.WriteFile(hostBin, []byte("#!/bin/sh\necho v1.0.0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	hostBin, _ = filepath.EvalSymlinks(hostBin)

	extDir := filepath.Join(home, "extensions")
	const slot, ver = "demo-ext", "1.0.0"
	legacyBin = filepath.Join(extDir, "tools", slot, "machine-fakenode", "bin")
	if err := os.MkdirAll(filepath.Join(extDir, "tools", slot, "versions"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(hostBin, filepath.Join(legacyBin, "fakenode")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]extension.ResolvedTool{{Name: "fakenode", Version: "1.0.0", Reused: true, Bin: legacyBin, Path: hostBin}})
	if err := os.WriteFile(filepath.Join(extDir, "tools", slot, "versions", ver+".json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if migrated {
		extension.MigrateRuntimeReusedTools(home)
		r := extension.NewRegistry(extDir, nil, nil, 0)
		tools := r.Tools(slot, ver)
		if len(tools) != 1 || tools[0].Bin == legacyBin {
			t.Fatalf("seed migration failed: %+v", tools)
		}
		machineBin = tools[0].Bin
	}
	return hostBin, legacyBin, machineBin
}

func TestRuntimeHome(t *testing.T) {
	home := filepath.Join(string(filepath.Separator), "tmp", "persona-home")
	if got := RuntimeHome(home, filepath.Join(home, "other")); got != home {
		t.Fatalf("cfgDir precedence = %q, want %q", got, home)
	}
	if got := RuntimeHome("", filepath.Join(home, "update")); got != home {
		t.Fatalf("updateDir fallback = %q, want %q", got, home)
	}
	if got := RuntimeHome("", filepath.Join(home, "scratch")); got != "" {
		t.Fatalf("non-update dir fallback = %q, want empty", got)
	}
	if got := RuntimeHome("", ""); got != "" {
		t.Fatalf("empty inputs = %q, want empty", got)
	}
}

func TestPrepareRuntimeReusedToolsForBackup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	home := t.TempDir()
	_, legacyBin, _ := seedRuntimeReusedTool(t, home, false)
	r := extension.NewRegistry(filepath.Join(home, "extensions"), nil, nil, 0)

	// External quiesce does not mutate before its quiesce hook runs.
	PrepareRuntimeReusedToolsForBackup(home, false)
	if got := r.Tools("demo-ext", "1.0.0"); len(got) != 1 || got[0].Bin != legacyBin {
		t.Fatalf("builtin=false should leave legacy bin untouched, got %+v", got)
	}
	if BackupContext(context.Background(), home, true) != context.Background() {
		t.Fatal("builtin=true should not wrap context with external quiesce hook")
	}
	if BackupContext(context.Background(), home, false) == context.Background() {
		t.Fatal("builtin=false should attach external quiesce hook to context")
	}

	// Built-in pause migrates deferred legacy links into machine-tools/ before archiving.
	PrepareRuntimeReusedToolsForBackup(home, true)
	if got := r.Tools("demo-ext", "1.0.0"); len(got) != 1 || got[0].Bin == legacyBin {
		t.Fatalf("builtin=true should migrate legacy bin, got %+v", got)
	}
	if _, err := os.Stat(filepath.Dir(legacyBin)); !os.IsNotExist(err) {
		t.Fatalf("legacy dir still exists after backup prep: %v", err)
	}
}

func TestRevertRuntimeReusedToolsForRollback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	for _, tc := range []struct {
		name      string
		passCfg   bool
		updateSub string
	}{
		{"with config dir", true, "update"},
		{"boot-time nil config via update dir", false, "update"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			_, _, machineBin := seedRuntimeReusedTool(t, home, true)
			cfgDir := ""
			if tc.passCfg {
				cfgDir = home
			}
			if err := RevertRuntimeReusedToolsForRollback(cfgDir, filepath.Join(home, tc.updateSub)); err != nil {
				t.Fatalf("RevertRuntimeReusedToolsForRollback: %v", err)
			}
			r := extension.NewRegistry(filepath.Join(home, "extensions"), nil, nil, 0)
			toolsDir := r.ToolsDir("demo-ext")
			got := r.Tools("demo-ext", "1.0.0")
			if len(got) != 1 || got[0].Bin == machineBin || !strings.HasPrefix(got[0].Bin, toolsDir+string(filepath.Separator)) {
				t.Fatalf("rollback did not revert bin under %s: %+v", toolsDir, got)
			}
			if err := r.CheckReusedTools("demo-ext", "1.0.0", nil); err != nil {
				t.Fatalf("CheckReusedTools failed after rollback revert: %v", err)
			}
			if _, err := os.Stat(filepath.Join(home, "extensions", "machine-tools")); !os.IsNotExist(err) {
				t.Fatalf("machine-tools dir remained after rollback: %v", err)
			}
		})
	}
}

func TestCandidateSwitchLegacyReusedToolsAndRestore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("tools are links")
	}
	for _, tc := range []struct {
		name       string
		candidate  *update.Published
		wantRevert bool
	}{
		{"release update", &update.Published{Manifest: &update.Manifest{Build: 2}}, false},
		{"web-dev build", &update.Published{Development: &update.DevelopmentCandidate{Branch: "main", Commit: strings.Repeat("a", 40)}}, false},
		{"v11 backup", &update.Published{Development: &update.DevelopmentCandidate{BackupID: "snapshot-1", BackupPolicyVersion: update.MachineToolsBackupPolicyVersion}}, false},
		{"v10 backup", &update.Published{Development: &update.DevelopmentCandidate{BackupID: "snapshot-1", BackupPolicyVersion: 10}}, true},
		{"legacy backup without policy version", &update.Published{Development: &update.DevelopmentCandidate{BackupID: "snapshot-1", BackupPolicyVersion: 0}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			_, _, machineBin := seedRuntimeReusedTool(t, home, true)
			r := extension.NewRegistry(filepath.Join(home, "extensions"), nil, nil, 0)

			reverted, err := PrepareRuntimeReusedToolsForCandidateSwitch(tc.candidate, home, filepath.Join(home, "update"))
			if err != nil {
				t.Fatalf("PrepareRuntimeReusedToolsForCandidateSwitch: %v", err)
			}
			if reverted != tc.wantRevert {
				t.Fatalf("reverted = %t, want %t", reverted, tc.wantRevert)
			}
			if tc.wantRevert {
				toolsDir := r.ToolsDir("demo-ext")
				if got := r.Tools("demo-ext", "1.0.0"); len(got) != 1 || !strings.HasPrefix(got[0].Bin, toolsDir+string(filepath.Separator)) {
					t.Fatalf("expected legacy bin under %s before switch, got %+v", toolsDir, got)
				}
				if _, err := os.Stat(filepath.Join(home, "extensions", "machine-tools")); !os.IsNotExist(err) {
					t.Fatalf("machine-tools remained before pre-v11 switch: %v", err)
				}
				// Failed switch restores machine-tools/ cleanly.
				RestoreRuntimeReusedToolsAfterFailedSwitch(reverted, home, filepath.Join(home, "update"))
				if got := r.Tools("demo-ext", "1.0.0"); len(got) != 1 || got[0].Bin != machineBin {
					t.Fatalf("expected machine bin %s after failed switch restore, got %+v", machineBin, got)
				}
				if err := r.CheckReusedTools("demo-ext", "1.0.0", nil); err != nil {
					t.Fatalf("CheckReusedTools failed after restore: %v", err)
				}
			} else {
				if got := r.Tools("demo-ext", "1.0.0"); len(got) != 1 || got[0].Bin != machineBin {
					t.Fatalf("expected machine bin %s untouched, got %+v", machineBin, got)
				}
			}
		})
	}

	t.Run("tampered machine-tools link fails closed before switch", func(t *testing.T) {
		home := t.TempDir()
		_, _, machineBin := seedRuntimeReusedTool(t, home, true)
		other := filepath.Join(t.TempDir(), "other")
		if err := os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(filepath.Join(machineBin, "fakenode"))
		if err := os.Symlink(other, filepath.Join(machineBin, "fakenode")); err != nil {
			t.Fatal(err)
		}
		cand := &update.Published{Development: &update.DevelopmentCandidate{BackupID: "snapshot-1", BackupPolicyVersion: 10}}
		if _, err := PrepareRuntimeReusedToolsForCandidateSwitch(cand, home, filepath.Join(home, "update")); err == nil {
			t.Fatal("expected tampered machine-tools link to block pre-v11 downgrade switch")
		}
	})
}

func TestDevelopmentRunErrorAndRetainAttempt(t *testing.T) {
	if err := DevelopmentRunError("backup", "quiesce", errors.New("boom")); err == nil {
		t.Fatal("expected phase error")
	}
	commit := strings.Repeat("c", 40)
	prev := &update.Published{
		Manifest:    &update.Manifest{Version: "web-dev-prev", Build: 100, Edition: "core", Protocol: 2},
		Development: &update.DevelopmentCandidate{Branch: "main", Commit: commit},
	}
	fresh := &update.Published{
		Manifest:    &update.Manifest{Version: "web-dev-new", Build: 200, Edition: "full", Protocol: 3},
		Development: &update.DevelopmentCandidate{Branch: "main", Commit: commit},
	}
	got := RetainDevelopmentAttempt(fresh, prev, []HistoryRecord{{Source: "web-dev", Commit: commit, Result: "rolled_back", ToBuild: 150, ToVersion: "web-dev-rolled"}})
	if got.Manifest.Edition != "full" || got.Manifest.Protocol != 3 || got.Manifest.Build != 150 || got.Manifest.Version != "web-dev-rolled" {
		t.Fatalf("unexpected retained manifest: %+v", got.Manifest)
	}
}
