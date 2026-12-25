package hub

import (
	"context"
	"os"

	"github.com/nwverse/persona/server/internal/hub/updateprogram"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The service step (docs/assistant/onboarding.md 4.1 step 3) lives in hub/updateprogram/setup_service.go: the
// systemd user units and launchd agent, their rendering and compatibility rewrites, binary stamps and lifecycle
// orchestration. This file keeps the setupEnv port and the thin lowercase seams the rest of the root package and
// its tests call.

// setupServiceEnv binds setupEnv to updateprogram's narrow service-install port. cfg is the hub.json config the
// hub-answers check reads; entry points that never call it pass nil.
func (e *setupEnv) setupServiceEnv(cfg *Config) updateprogram.SetupServiceEnv {
	env := updateprogram.SetupServiceEnv{
		Home: e.home, Root: e.root, GOOS: e.goos, UID: e.uid, User: e.user, Lang: e.l,
		NoService: e.o.noService, Yes: e.o.yes,

		Run: e.run, RunTTY: e.runTTY, LookPath: e.lookPath, Ask: e.ask,
		PortFree: e.portFree, Exe: e.exe, Getenv: e.getenv, InspectPID: e.inspectPID,

		RestartHub: e.restartHub, RestartWhy: e.restartWhy,
		SetHubRestart: func(fn func(context.Context) error) { e.hubRestart = fn },

		UserSystemd: e.userSystemd, HubJSON: e.hubJSON,
		Report: e.report, ErrText: e.errText, Fail: e.fail,
		WriteFailed: e.writeFailed, Sep: e.sep,
	}
	if cfg != nil {
		env.HubAnswers = func(ctx context.Context) bool { return e.hubAnswers(ctx, cfg) }
	}
	return env
}

// setupServiceConfig carries the hub.json fields the service step reads.
func setupServiceConfig(cfg *Config) updateprogram.SetupServiceConfig {
	return updateprogram.SetupServiceConfig{
		Listen:           cfg.Listen,
		TLSListen:        cfg.Public.TLSListen,
		AssistantBuiltin: cfg.Assistant.StartsBuiltin(),
	}
}

func (e *setupEnv) service(ctx context.Context, cfg *setupConfig) error {
	return updateprogram.RunSetupService(ctx, e.setupServiceEnv(cfg.Config), setupServiceConfig(cfg.Config))
}

func (e *setupEnv) splitHub(ctx context.Context) (prog, note string) {
	return updateprogram.SplitHub(e.setupServiceEnv(nil), ctx)
}

func (e *setupEnv) programVersion(ctx context.Context, path string) (string, error) {
	return updateprogram.ProgramVersion(e.setupServiceEnv(nil), ctx, path)
}

func (e *setupEnv) unitProgram(name string) string {
	return updateprogram.UnitProgram(e.setupServiceEnv(nil), name)
}

func (e *setupEnv) runningProgram(ctx context.Context) string {
	return updateprogram.RunningProgram(e.setupServiceEnv(nil), ctx)
}

func (e *setupEnv) systemctl(ctx context.Context, args ...string) error {
	return updateprogram.Systemctl(e.setupServiceEnv(nil), ctx, args...)
}

func (e *setupEnv) systemdService(ctx context.Context, cfg *Config, bin string) error {
	return updateprogram.SystemdService(ctx, e.setupServiceEnv(cfg), setupServiceConfig(cfg), bin)
}

func (e *setupEnv) launchdService(ctx context.Context, cfg *Config, bin string) error {
	return updateprogram.LaunchdService(ctx, e.setupServiceEnv(cfg), setupServiceConfig(cfg), bin)
}

func (e *setupEnv) hubBinary() (string, error) {
	return updateprogram.HubBinary(e.setupServiceEnv(nil))
}

func (e *setupEnv) unitDir() string {
	return updateprogram.UnitDir(e.setupServiceEnv(nil))
}

func (e *setupEnv) plistPath() string {
	return updateprogram.PlistPath(e.setupServiceEnv(nil))
}

func (e *setupEnv) otherHubAgent(bin string) string {
	return updateprogram.OtherHubAgent(e.setupServiceEnv(nil), bin)
}

func (e *setupEnv) kickstart(ctx context.Context, target string) error {
	return updateprogram.Kickstart(e.setupServiceEnv(nil), ctx, target)
}

type compatibleHubUnits = updateprogram.CompatibleHubUnits

func (e *setupEnv) compatibleHubUnits() (compatibleHubUnits, error) {
	return updateprogram.DetectCompatibleHubUnits(e.setupServiceEnv(nil))
}

func copyFile(from, to string, mode os.FileMode) error {
	return updateprogram.CopyFile(from, to, mode)
}

func binaryChanged(bin string) (sum string, changed bool) {
	return updateprogram.BinaryChanged(bin)
}

func noteBinary(bin, sum string) {
	updateprogram.NoteBinary(bin, sum)
}

func macStaysNote(l i18n.Lang) string { return updateprogram.MacStaysNote(l) }

func macSwitchNote(l i18n.Lang, to string) string {
	return updateprogram.MacSwitchNote(l, to)
}

func hubServiceUnit(root string, split, socket, splitOff bool) string {
	return updateprogram.HubServiceUnit(root, split, socket, splitOff)
}

func hubSocketUnit(listens []string) string {
	return updateprogram.HubSocketUnit(listens)
}

func hubPlist(home, root, bin, split string, splitOff bool) string {
	return updateprogram.HubPlist(home, root, bin, split, splitOff)
}

// compatDropin is the drop-in name hub-systemd.sh writes; setup_split_test.go names it.
const compatDropin = updateprogram.CompatDropin

// resolvedPath is the shared symlink-resolving path rule (hub/updateprogram).
func resolvedPath(p string) string { return updateprogram.ResolvePath(p) }

// plistJob/launchdJob are the shared launchd property-list shape and parser (hub/updateprogram); the root setup
// and local-node adapters read its fields through the accessors.
type plistJob = updateprogram.PlistJob

func launchdJob(b []byte) (plistJob, bool) { return updateprogram.ParseLaunchdJob(b) }
