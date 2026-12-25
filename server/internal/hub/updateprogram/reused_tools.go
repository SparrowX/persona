package updateprogram

import (
	"context"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/update"
)

// RuntimeHome resolves the Hub runtime directory from cfgDir, falling back to the parent of
// updateDir (<home>/update) when boot-time rollback runs before hub.json is loaded.
func RuntimeHome(cfgDir, updateDir string) string {
	if cfgDir != "" {
		return cfgDir
	}
	if updateDir != "" {
		clean := filepath.Clean(updateDir)
		if filepath.Base(clean) == "update" {
			return filepath.Dir(clean)
		}
	}
	return ""
}

// PrepareRuntimeReusedToolsForBackup migrates any deferred legacy tools/<slot>/machine-<name>[-<hash>]
// links in Hub-owned extension roots into machine-tools/ once built-in writers are stopped, before
// webdev.py archives tools/. Independent managers under managers/<other>/ are untouched so managers
// pinned to an older build via keep_own_build keep their readable layout.
func PrepareRuntimeReusedToolsForBackup(cfgDir string, builtin bool) {
	if builtin && cfgDir != "" {
		extension.MigrateHubReusedTools(cfgDir)
	}
}

// BackupContext attaches an external-quiesce hook for non-builtin backups so deferred legacy
// reused-tool links in Hub-owned roots migrate right after the operator's quiesce command stops
// writers and before webdev.py archives extensions/tools/.
func BackupContext(ctx context.Context, cfgDir string, builtin bool) context.Context {
	if builtin || cfgDir == "" {
		return ctx
	}
	return update.WithDevelopmentQuiescedHook(ctx, func() {
		extension.MigrateHubReusedTools(cfgDir)
	})
}

// RevertRuntimeReusedToolsForRollback restores machine-tools/ links in Hub-owned extension roots back
// to the N-1-readable tools/<slot>/machine-<name>-<hash> layout before rolling back to the previous binary.
func RevertRuntimeReusedToolsForRollback(cfgDir, updateDir string) error {
	if home := RuntimeHome(cfgDir, updateDir); home != "" {
		return extension.RevertHubReusedToolsToLegacy(home)
	}
	return nil
}

// NeedsLegacyReusedTools reports whether r applies a development backup captured by a pre-v11
// binary that does not mount or exclude extensions/machine-tools/.
func NeedsLegacyReusedTools(r *update.Published) bool {
	return r != nil && r.Development != nil && r.Development.BackupID != "" &&
		r.Development.BackupPolicyVersion < update.MachineToolsBackupPolicyVersion
}

// PrepareRuntimeReusedToolsForCandidateSwitch reverts Hub-owned machine-tools/ to the legacy layout
// right before switching into a pre-v11 backup candidate, returning an error if compatibility cannot
// be established so the switch aborts cleanly before publishing the target binary.
func PrepareRuntimeReusedToolsForCandidateSwitch(r *update.Published, cfgDir, updateDir string) (bool, error) {
	if !NeedsLegacyReusedTools(r) {
		return false, nil
	}
	home := RuntimeHome(cfgDir, updateDir)
	if home == "" {
		return false, nil
	}
	return true, extension.RevertHubReusedToolsToLegacy(home)
}

// RestoreRuntimeReusedToolsAfterFailedSwitch re-migrates Hub-owned reused tools back to machine-tools/
// when switching into a pre-v11 backup candidate fails and the current binary keeps serving.
func RestoreRuntimeReusedToolsAfterFailedSwitch(reverted bool, cfgDir, updateDir string) {
	if !reverted {
		return
	}
	if home := RuntimeHome(cfgDir, updateDir); home != "" {
		extension.MigrateHubReusedTools(home)
	}
}
