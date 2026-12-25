package permconfirm_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// permTraceEnv is the opt-in output location for the permconfirm U1 JSONL
// trace. Empty disables recording entirely; the scenarios still run and assert
// the real permconfirm behavior.
const permTraceEnv = "PERSONA_PERMCONFIRM_TRACE_OUT"

// Action names kept byte-for-byte aligned with spec/formal/permconfirm/PermConfirmU1.tla.
const (
	permTracePreview           = "Preview"
	permTraceDrift             = "Drift"
	permTraceSubmitAccepted    = "SubmitAccepted"
	permTraceSubmitRefused     = "SubmitRefused"
	permTraceApply             = "Apply"
	permTraceStartPass         = "StartPass"
	permTraceStartRefused      = "StartRefused"
	permTraceOffer             = "Offer"
	permTraceAnswerStale       = "AnswerStale"
	permTraceAnswerDefault     = "AnswerDefault"
	permTraceAnswerInvalid     = "AnswerInvalid"
	permTraceRecordGrant       = "RecordGrant"
	permTraceReplaySame        = "ReplaySame"
	permTraceReplayMismatch    = "ReplayMismatch"
	permTraceGrantStartPass    = "GrantStartPass"
	permTraceGrantStartRefused = "GrantStartRefused"
)

// permTraceState is the normalized, closed-vocabulary projection of one
// checkpoint. Field names and value domains match the TLA variables in
// PermConfirmU1.tla; revisions are abstracted to 1 (first fresh preview) and 2
// (after drift), with 0 for none/missing and 3 for unknown/mismatched.
type permTraceState struct {
	Rev              int    `json:"rev"`
	Reason           string `json:"reason"`
	ViewedRev        int    `json:"viewedRev"`
	SubmittedRev     int    `json:"submittedRev"`
	SubmittedConfirm bool   `json:"submittedConfirm"`
	ApplyRev         int    `json:"applyRev"`
	KeptRev          int    `json:"keptRev"`
	KeptConfirm      bool   `json:"keptConfirm"`
	Started          bool   `json:"started"`
	OfferRev         int    `json:"offerRev"`
	Records          int    `json:"records"`
	GrantRev         int    `json:"grantRev"`
	RecordedAtRev    int    `json:"recordedAtRev"`
	GrantMode        string `json:"grantMode"`
	GrantByDefault   bool   `json:"grantByDefault"`
	GrantStarted     bool   `json:"grantStarted"`
}

type permTraceCheckpoint struct {
	Scenario string         `json:"scenario"`
	Seq      int            `json:"seq"`
	Actions  []string       `json:"actions"`
	State    permTraceState `json:"state"`
}

type permTraceRecorder struct {
	scenario string
	seq      int
	f        *os.File
}

func newPermTraceRecorder(t *testing.T, scenario string) *permTraceRecorder {
	t.Helper()
	rec := &permTraceRecorder{scenario: scenario}
	out := strings.TrimSpace(os.Getenv(permTraceEnv))
	if out == "" {
		return rec
	}
	t.Cleanup(func() {
		if rec.f != nil {
			_ = rec.f.Close()
		}
	})
	if strings.HasSuffix(out, ".jsonl") {
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			t.Fatalf("trace dir: %v", err)
		}
		f, err := os.OpenFile(out, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			t.Fatalf("trace open: %v", err)
		}
		rec.f = f
		return rec
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatalf("trace dir: %v", err)
	}
	f, err := os.OpenFile(filepath.Join(out, scenario+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatalf("trace open: %v", err)
	}
	rec.f = f
	return rec
}

func (r *permTraceRecorder) step(t *testing.T, action string, state permTraceState) {
	t.Helper()
	if r.f == nil {
		return
	}
	cp := permTraceCheckpoint{Scenario: r.scenario, Seq: r.seq, Actions: []string{action}, State: state}
	r.seq++
	b, err := json.Marshal(cp)
	if err != nil {
		t.Fatalf("trace marshal: %v", err)
	}
	if _, err := r.f.Write(append(b, '\n')); err != nil {
		t.Fatalf("trace write: %v", err)
	}
}

// permFixture is a resolved target: the launch, the agent fit, and the task's
// requested permission/capability the real EvaluateResolvedPermission sees.
type permFixture struct {
	launch    assistantwire.ResolvedLaunchWire
	fit       models.StartAgent
	taskPerm  string
	taskCap   string
	requested string
}

func permReadyFixture() permFixture {
	return permFixture{
		launch:    assistantwire.ResolvedLaunchWire{Preset: "dev", LegacyLauncher: "claude", Host: proto.EngineHerdr, LegacyMode: proto.ModeBypass},
		fit:       models.StartAgent{Agent: "claude", Snapshot: "claude", Source: "zshrc"},
		taskPerm:  proto.ModeBypass,
		requested: proto.ModeBypass,
	}
}

func permDriftedReadyFixture() permFixture {
	fx := permReadyFixture()
	fx.launch.Host = proto.EngineOrca
	return fx
}

func permUnverifiedFixture() permFixture {
	return permFixture{
		launch:    assistantwire.ResolvedLaunchWire{Preset: "dev", LegacyLauncher: "cc-wrap", Host: proto.EngineHerdr, LegacyMode: proto.ModeBypass},
		fit:       models.StartAgent{Agent: "claude", Source: "zshrc"}, // no Snapshot: unproven wrapper
		taskPerm:  proto.ModeBypass,
		requested: proto.ModeBypass,
	}
}

func permUnsupportedFixture() permFixture {
	fx := permReadyFixture()
	fx.taskCap = "workspace"
	return fx
}

// permPreview resolves one task through the real permconfirm preview policy
// and computes its revision the way previewTaskPermission does.
func permPreview(fx permFixture, salt string) assistantwire.TaskPermissionPreview {
	p := assistantwire.TaskPermissionPreview{
		Requested: fx.requested, Source: "device", Reason: "unverified", AllowedModes: []string{},
		Machine: "box", Workspace: "/code/app",
	}
	permconfirm.FillTarget(&p, "box", "", fx.launch, fx.fit)
	permconfirm.EvaluateResolvedPermission(&p, "box", "", fx.launch, fx.fit, false, false, false, fx.taskPerm, fx.taskCap,
		"", "", fx.requested, "", nil, func() string { return proto.ModeDefault }, func() bool { return false })
	p.Revision = permconfirm.Revision([]any{p, "title", "prompt", "/code/app", salt})
	return p
}

func permReview(t *testing.T, row assistantwire.TaskPermissionPreview) (permconfirm.PlanReview, []assistantwire.TaskPermissionPreview) {
	t.Helper()
	rev, err := permconfirm.BuildPlanReview([]assistantwire.TaskPermissionPreview{row}, nil, nil, false,
		func(assistantwire.TaskPermissionPreview) bool { return false },
		func(assistantwire.TaskPermissionPreview) bool { return false },
		func(_ int, p assistantwire.TaskPermissionPreview) (assistantwire.TaskPermissionPreview, *assistantwire.RolePipelineStage, error) {
			return p, nil, nil
		},
		func(assistantwire.TaskPermissionPreview) []string { return nil },
		func(assistantwire.TaskPermissionPreview) string { return "" },
		func(assistantwire.TaskPermissionPreview) string { return "" },
		func(assistantwire.TaskPermissionPreview) string { return "" },
		func(int, []int, []int) (map[int]bool, map[int]bool, error) {
			return map[int]bool{}, map[int]bool{}, nil
		},
		func(err error) error { return err })
	if err != nil {
		t.Fatalf("BuildPlanReview: %v", err)
	}
	rows := rev.Review().Permissions
	if len(rows) != 1 {
		t.Fatalf("review rows = %d, want 1", len(rows))
	}
	return rev, rows
}

func permTraceReason(reason string) string {
	switch reason {
	case "", "unverified", "unsupported":
		return reason
	default:
		return reason
	}
}

func permTraceMode(mode string) string {
	switch mode {
	case proto.ModeDefault:
		return "default"
	case proto.ModeBypass:
		return "bypass"
	default:
		return mode
	}
}

// permTraceDriver drives real permconfirm functions and records the normalized
// state after each real step.
type permTraceDriver struct {
	t           *testing.T
	rec         *permTraceRecorder
	state       permTraceState
	revTokens   map[string]int
	nextRev     int
	offerTokens map[string]int
}

func newPermTraceDriver(t *testing.T, scenario string) *permTraceDriver {
	return &permTraceDriver{
		t:           t,
		rec:         newPermTraceRecorder(t, scenario),
		state:       permTraceState{Rev: 1},
		revTokens:   map[string]int{},
		nextRev:     1,
		offerTokens: map[string]int{},
	}
}

func (d *permTraceDriver) registerPreviewRevision(rev string) int {
	if rev == "" {
		return 0
	}
	if tok, ok := d.revTokens[rev]; ok {
		return tok
	}
	tok := d.nextRev
	if tok > 2 {
		tok = 3
	}
	d.nextRev++
	d.revTokens[rev] = tok
	return tok
}

func (d *permTraceDriver) tokenOfRevision(rev string) int {
	if rev == "" {
		return 0
	}
	if tok, ok := d.revTokens[rev]; ok {
		return tok
	}
	return 3
}

func (d *permTraceDriver) freshPreview(t *testing.T, row assistantwire.TaskPermissionPreview) int {
	t.Helper()
	tok := d.registerPreviewRevision(row.Revision)
	if tok == 0 {
		t.Fatal("fresh preview has an empty revision")
	}
	if tok != d.state.Rev {
		if d.state.Rev != 1 || tok != 2 {
			t.Fatalf("fresh preview revision token %d does not advance rev %d", tok, d.state.Rev)
		}
		d.state.Rev = 2
		if d.state.OfferRev != 0 {
			d.state.OfferRev = 2
		}
		d.rec.step(t, permTraceDrift, d.state)
	}
	return tok
}

func (d *permTraceDriver) observePreview(t *testing.T, row assistantwire.TaskPermissionPreview) {
	t.Helper()
	reason := permTraceReason(row.Reason)
	if d.state.ViewedRev == 0 {
		d.state.Reason = reason
	} else if reason != d.state.Reason {
		t.Fatalf("preview reason changed from %q to %q", d.state.Reason, reason)
	}
	if _, ok := d.revTokens[row.Revision]; !ok {
		t.Fatalf("preview revision %q was not registered", row.Revision)
	}
	d.state.ViewedRev = d.state.Rev
	d.rec.step(t, permTracePreview, d.state)
}

func permRunConfirmPlanTasks(t *testing.T, submitted []assistantwire.TaskPermissionPreview, review permconfirm.PlanReview, startReadyOnly bool) (*assistantwire.TaskPermissionPreview, bool, error) {
	t.Helper()
	type task struct {
		deferred bool
		kept     *assistantwire.TaskPermissionPreview
	}
	tasks := []task{{}}
	excluded := map[int]bool{}
	err := permconfirm.ConfirmPlanTasks(t.Context(), submitted, review, startReadyOnly, false, tasks,
		func(tk *task) bool { return tk.deferred },
		func(*task) bool { return false },
		nil,
		func(i int) { excluded[i] = true },
		func(tk *task, deferred bool) { tk.deferred = deferred },
		func(int, *task, assistantwire.RolePipelineStage) {},
		func(tk *task, kept assistantwire.TaskPermissionPreview) {
			cp := kept
			tk.kept = &cp
		})
	return tasks[0].kept, tasks[0].deferred, err
}

func (d *permTraceDriver) submit(t *testing.T, review permconfirm.PlanReview, submitted []assistantwire.TaskPermissionPreview) (*assistantwire.TaskPermissionPreview, bool) {
	t.Helper()
	fresh := review.Review().Permissions
	checkErr := permconfirm.CheckConfirmedReview(submitted, fresh, review.Review().ReadyCount, review.Review().BlockedCount, false)
	kept, deferred, ctErr := permRunConfirmPlanTasks(t, submitted, review, false)
	if checkErr != nil {
		if _, ok := permconfirm.ConflictReview(checkErr); !ok {
			t.Fatalf("CheckConfirmedReview error is not a conflict: %v", checkErr)
		}
		if ctErr == nil || kept != nil {
			t.Fatalf("ConfirmPlanTasks accepted a refused review: kept=%v err=%v", kept, ctErr)
		}
		d.state.SubmittedRev = d.tokenOfRevision(submitted[0].Revision)
		d.state.SubmittedConfirm = submitted[0].Source == permconfirm.OwnerConfirmedSource
		d.rec.step(t, permTraceSubmitRefused, d.state)
		return nil, false
	}
	if ctErr != nil {
		t.Fatalf("ConfirmPlanTasks refused an accepted review: %v", ctErr)
	}
	if kept == nil {
		t.Fatalf("ConfirmPlanTasks deferred an accepted row (deferred=%v)", deferred)
	}
	d.state.SubmittedRev = d.tokenOfRevision(submitted[0].Revision)
	d.state.SubmittedConfirm = submitted[0].Source == permconfirm.OwnerConfirmedSource
	d.rec.step(t, permTraceSubmitAccepted, d.state)
	d.state.ApplyRev = d.state.Rev
	d.state.KeptRev = d.tokenOfRevision(kept.Revision)
	d.state.KeptConfirm = kept.Source == permconfirm.OwnerConfirmedSource && kept.Reason == "unverified"
	d.rec.step(t, permTraceApply, d.state)
	return kept, deferred
}

func permStartCheck(kept *assistantwire.TaskPermissionPreview, deferred bool, permission string, fx permFixture) error {
	caller := permission
	if err := permconfirm.CheckStartPreconditions(deferred, kept, permission, &caller); err != nil {
		return err
	}
	if err := permconfirm.ValidateTaskPermissionStart(kept, false, permission, fx.taskCap, "box", "", kept.Workspace, "", fx.launch, fx.fit); err != nil {
		return err
	}
	return permconfirm.CheckLaunchParams("", kept, kept.Workspace, permission, map[string]any{
		"cwd": kept.Workspace, "permission_mode": permission,
	})
}

func (d *permTraceDriver) start(t *testing.T, kept *assistantwire.TaskPermissionPreview, deferred bool, fx permFixture) {
	t.Helper()
	if kept == nil {
		t.Fatal("no applied preview to start")
	}
	err := permStartCheck(kept, deferred, kept.Effective, fx)
	if err != nil {
		if !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("start check: %v", err)
		}
		d.rec.step(t, permTraceStartRefused, d.state)
		return
	}
	d.state.Started = true
	d.rec.step(t, permTraceStartPass, d.state)
}

func (d *permTraceDriver) offer(t *testing.T, preview assistantwire.TaskPermissionPreview) *assistantwire.TodoExecutionPermission {
	t.Helper()
	offer := permconfirm.BuildExecutionOffer(preview, "sess-1", time.Unix(1700000000, 0).UTC(), "scope-1")
	if offer == nil || offer.Revision == "" {
		t.Fatal("BuildExecutionOffer returned no revision")
	}
	if d.state.OfferRev != 0 {
		t.Fatalf("offer already present at %d", d.state.OfferRev)
	}
	d.offerTokens[offer.Revision] = d.state.Rev
	d.state.OfferRev = d.state.Rev
	d.rec.step(t, permTraceOffer, d.state)
	return offer
}

func (d *permTraceDriver) registerOffer(t *testing.T, offer *assistantwire.TodoExecutionPermission, tok int) {
	t.Helper()
	if offer == nil || offer.Revision == "" {
		t.Fatal("drifted offer has no revision")
	}
	d.offerTokens[offer.Revision] = tok
}

func permCheckExecution(ctx context.Context, mode, revision string, ownerCard, byDefault bool, grantsExecute bool, offer, current *assistantwire.TodoExecutionPermission) (context.Context, error) {
	ctx = permconfirm.WithExecution(ctx, mode, revision)
	return permconfirm.CheckExecutionMode(ctx, ownerCard, byDefault, "", "", true, grantsExecute, offer,
		func() *assistantwire.TodoExecutionPermission { return current })
}

func (d *permTraceDriver) answerStale(t *testing.T, mode, revision string, offer, current *assistantwire.TodoExecutionPermission) {
	t.Helper()
	if _, err := permCheckExecution(t.Context(), mode, revision, true, false, true, offer, current); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("stale execution answer was not refused: %v", err)
	}
	d.rec.step(t, permTraceAnswerStale, d.state)
}

func (d *permTraceDriver) answerDefault(t *testing.T, mode string, offer, current *assistantwire.TodoExecutionPermission) {
	t.Helper()
	if _, err := permCheckExecution(t.Context(), mode, offer.Revision, true, true, true, offer, current); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("by-default execution answer was not refused: %v", err)
	}
	d.rec.step(t, permTraceAnswerDefault, d.state)
}

func (d *permTraceDriver) answerInvalid(t *testing.T, mode string, offer, current *assistantwire.TodoExecutionPermission) {
	t.Helper()
	if _, err := permCheckExecution(t.Context(), mode, offer.Revision, true, false, false, offer, current); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
		t.Fatalf("non-granting execution answer was not refused: %v", err)
	}
	d.rec.step(t, permTraceAnswerInvalid, d.state)
}

func (d *permTraceDriver) recordGrant(t *testing.T, mode, revision string, offer, current *assistantwire.TodoExecutionPermission) (db.TodoDecisionRow, context.Context) {
	t.Helper()
	verified, err := permCheckExecution(t.Context(), mode, revision, true, false, true, offer, current)
	if err != nil {
		t.Fatalf("CheckExecutionMode refused a matching owner press: %v", err)
	}
	if permconfirm.VerifiedOffer(verified) == nil {
		t.Fatal("CheckExecutionMode attached no verified offer")
	}
	row := db.TodoDecisionRow{ID: "dec_1", GrantsExecute: true}
	permconfirm.ApplyDecisionProvenance(verified, &row)
	tok := d.offerTokens[revision]
	if tok == 0 {
		t.Fatalf("offer revision %q was not registered", revision)
	}
	d.state.Records++
	d.state.GrantRev = tok
	d.state.RecordedAtRev = d.state.Rev
	d.state.GrantMode = permTraceMode(row.ExecutionMode)
	d.state.GrantByDefault = false
	d.rec.step(t, permTraceRecordGrant, d.state)
	return row, verified
}

func (d *permTraceDriver) replay(t *testing.T, mode, recordedMode string) {
	t.Helper()
	err := permconfirm.CheckReplayExecutionMode(permconfirm.WithExecution(t.Context(), mode, ""), recordedMode)
	switch {
	case err == nil:
		d.rec.step(t, permTraceReplaySame, d.state)
	case errors.Is(err, permconfirm.ErrExecutionPermissionChanged):
		d.rec.step(t, permTraceReplayMismatch, d.state)
	default:
		t.Fatalf("CheckReplayExecutionMode: %v", err)
	}
}

func (d *permTraceDriver) grantStart(t *testing.T, row db.TodoDecisionRow, fx permFixture) {
	t.Helper()
	err := permconfirm.ValidateExecutionGrant(row, fx.launch.LegacyLauncher, fx.launch.Host, row.ExecutionRole,
		row.ExecutionWorkspace, row.ExecutionWorkspace, true, true, "", "", false, false, "")
	if err == nil {
		err = permconfirm.ValidateExecutionStart(false, row.ExecutionMode, "box", "", "box", row.ID, fx.launch, fx.fit, row, true)
	}
	if err != nil {
		if !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("execution start check: %v", err)
		}
		d.rec.step(t, permTraceGrantStartRefused, d.state)
		return
	}
	d.state.GrantStarted = true
	d.rec.step(t, permTraceGrantStartPass, d.state)
}

func cloneRows(rows []assistantwire.TaskPermissionPreview) []assistantwire.TaskPermissionPreview {
	out := make([]assistantwire.TaskPermissionPreview, len(rows))
	copy(out, rows)
	return out
}

// TestPermConfirmTraceExport drives deterministic scenarios through the real
// permconfirm functions and records normalized JSONL checkpoints when
// PERSONA_PERMCONFIRM_TRACE_OUT is set. The TLA+ model PermConfirmU1.tla is
// checked against these traces by spec/formal/permconfirm/tools/trace_validate.py.
func TestPermConfirmTraceExport(t *testing.T) {
	t.Run("ready_confirmed_start", func(t *testing.T) {
		fx := permReadyFixture()
		row := permPreview(fx, "task-1")
		rev, fresh := permReview(t, row)
		if fresh[0].Reason != "" || fresh[0].Effective != proto.ModeBypass || fresh[0].OwnerConfirmable {
			t.Fatalf("ready preview = %+v", fresh[0])
		}
		d := newPermTraceDriver(t, "ready_confirmed_start")
		d.freshPreview(t, row)
		d.observePreview(t, row)
		kept, deferred := d.submit(t, rev, cloneRows(fresh))
		if kept == nil || kept.Effective != proto.ModeBypass || deferred {
			t.Fatalf("applied preview = %+v deferred=%v", kept, deferred)
		}
		d.start(t, kept, deferred, fx)
	})

	t.Run("stale_submit_refused_and_recovered", func(t *testing.T) {
		fx := permReadyFixture()
		row1 := permPreview(fx, "task-1")
		_, fresh1 := permReview(t, row1)
		d := newPermTraceDriver(t, "stale_submit_refused_and_recovered")
		d.freshPreview(t, row1)
		d.observePreview(t, row1)

		driftFx := permDriftedReadyFixture()
		row2 := permPreview(driftFx, "task-1")
		if row2.Revision == row1.Revision {
			t.Fatal("drifted preview kept the same revision")
		}
		rev2, fresh2 := permReview(t, row2)
		d.freshPreview(t, row2)
		if _, deferred := d.submit(t, rev2, cloneRows(fresh1)); deferred {
			t.Fatal("stale submission deferred")
		}
		d.observePreview(t, row2)
		kept, deferred := d.submit(t, rev2, cloneRows(fresh2))
		if kept == nil || kept.Effective != proto.ModeBypass || deferred {
			t.Fatalf("recovered preview = %+v deferred=%v", kept, deferred)
		}
		d.start(t, kept, deferred, driftFx)
	})

	t.Run("stale_start_refused_after_apply", func(t *testing.T) {
		fx := permReadyFixture()
		row1 := permPreview(fx, "task-1")
		rev1, fresh1 := permReview(t, row1)
		d := newPermTraceDriver(t, "stale_start_refused_after_apply")
		d.freshPreview(t, row1)
		d.observePreview(t, row1)
		kept1, deferred1 := d.submit(t, rev1, cloneRows(fresh1))
		if kept1 == nil || deferred1 {
			t.Fatalf("first apply = %+v deferred=%v", kept1, deferred1)
		}

		driftFx := permDriftedReadyFixture()
		row2 := permPreview(driftFx, "task-1")
		rev2, fresh2 := permReview(t, row2)
		d.freshPreview(t, row2)
		d.start(t, kept1, deferred1, driftFx)
		if d.state.Started {
			t.Fatal("drifted start succeeded")
		}
		d.observePreview(t, row2)
		kept2, deferred2 := d.submit(t, rev2, cloneRows(fresh2))
		if kept2 == nil || deferred2 {
			t.Fatalf("second apply = %+v deferred=%v", kept2, deferred2)
		}
		d.start(t, kept2, deferred2, driftFx)
		if !d.state.Started {
			t.Fatal("recovered start did not pass")
		}
	})

	t.Run("owner_confirmed_unverified", func(t *testing.T) {
		fx := permUnverifiedFixture()
		row := permPreview(fx, "task-1")
		rev, fresh := permReview(t, row)
		if fresh[0].Reason != "unverified" || !fresh[0].OwnerConfirmable {
			t.Fatalf("unverified preview = %+v", fresh[0])
		}
		d := newPermTraceDriver(t, "owner_confirmed_unverified")
		d.freshPreview(t, row)
		d.observePreview(t, row)

		unverifiedOffer := d.offer(t, fresh[0])
		if len(unverifiedOffer.AllowedModes) != 0 {
			t.Fatalf("unverified offer = %+v", unverifiedOffer)
		}
		d.answerInvalid(t, proto.ModeBypass, unverifiedOffer, unverifiedOffer)

		if _, deferred := d.submit(t, rev, cloneRows(fresh)); deferred {
			t.Fatal("unconfirmed unverified row deferred")
		}
		submitted := permconfirm.MarkOwnerConfirmed(fresh, []int{0})
		kept, deferred := d.submit(t, rev, submitted)
		if kept == nil || kept.Effective != proto.ModeBypass || kept.Source != permconfirm.OwnerConfirmedSource || deferred {
			t.Fatalf("confirmed preview = %+v deferred=%v", kept, deferred)
		}
		d.start(t, kept, deferred, fx)
		if !d.state.Started || !d.state.KeptConfirm {
			t.Fatalf("owner-confirmed start state = %+v", d.state)
		}
	})

	t.Run("unsupported_row_refused", func(t *testing.T) {
		fx := permUnsupportedFixture()
		row := permPreview(fx, "task-1")
		rev, fresh := permReview(t, row)
		if fresh[0].Reason != "unsupported" || fresh[0].OwnerConfirmable {
			t.Fatalf("unsupported preview = %+v", fresh[0])
		}
		d := newPermTraceDriver(t, "unsupported_row_refused")
		d.freshPreview(t, row)
		d.observePreview(t, row)
		submitted := permconfirm.MarkOwnerConfirmed(fresh, []int{0})
		if _, deferred := d.submit(t, rev, submitted); deferred {
			t.Fatal("unsupported submission deferred")
		}
	})

	t.Run("missing_unknown_mismatched_revision_refused", func(t *testing.T) {
		fx := permReadyFixture()
		row := permPreview(fx, "task-1")
		rev, fresh := permReview(t, row)
		d := newPermTraceDriver(t, "missing_unknown_mismatched_revision_refused")
		d.freshPreview(t, row)
		d.observePreview(t, row)

		missingRev := fresh[0]
		missingRev.Revision = ""
		if err := permStartCheck(&missingRev, false, missingRev.Effective, fx); !errors.Is(err, permconfirm.ErrExecutionPermissionChanged) {
			t.Fatalf("missing-revision start check = %v", err)
		}
		d.rec.step(t, permTraceStartRefused, d.state)

		missing := cloneRows(fresh)
		missing[0].Revision = ""
		if _, _ = d.submit(t, rev, permconfirm.MarkOwnerConfirmed(missing, nil)); d.state.SubmittedRev != 0 {
			t.Fatalf("missing revision mapped to %d", d.state.SubmittedRev)
		}

		unknown := cloneRows(fresh)
		unknown[0].Revision = "permconfirm-unknown-revision"
		if _, _ = d.submit(t, rev, permconfirm.MarkOwnerConfirmed(unknown, nil)); d.state.SubmittedRev != 3 {
			t.Fatalf("unknown revision mapped to %d", d.state.SubmittedRev)
		}

		alt := permPreview(permDriftedReadyFixture(), "task-1")
		if tok := d.registerPreviewRevision(alt.Revision); tok != 2 {
			t.Fatalf("alternate revision token = %d, want 2", tok)
		}
		mismatched := cloneRows(fresh)
		mismatched[0].Revision = alt.Revision
		if _, _ = d.submit(t, rev, mismatched); d.state.SubmittedRev != 2 {
			t.Fatalf("mismatched revision mapped to %d", d.state.SubmittedRev)
		}

		kept, deferred := d.submit(t, rev, cloneRows(fresh))
		if kept == nil || deferred {
			t.Fatalf("recovered apply = %+v deferred=%v", kept, deferred)
		}
		d.start(t, kept, deferred, fx)
	})

	t.Run("execution_offer_replay", func(t *testing.T) {
		fx := permReadyFixture()
		row := permPreview(fx, "task-1")
		_, fresh := permReview(t, row)
		d := newPermTraceDriver(t, "execution_offer_replay")
		d.freshPreview(t, row)
		d.observePreview(t, row)
		offer := d.offer(t, fresh[0])

		d.answerDefault(t, proto.ModeBypass, offer, offer)
		d.answerInvalid(t, proto.ModeBypass, offer, offer)
		d.answerStale(t, proto.ModeBypass, "", offer, offer)
		d.answerStale(t, proto.ModeBypass, "permconfirm-unknown-offer", offer, offer)

		decisionRow, _ := d.recordGrant(t, proto.ModeBypass, offer.Revision, offer, offer)
		if decisionRow.ExecutionMode != proto.ModeBypass || decisionRow.ExecutionHost != proto.EngineHerdr {
			t.Fatalf("recorded grant = %+v", decisionRow)
		}
		d.replay(t, proto.ModeBypass, decisionRow.ExecutionMode)
		d.replay(t, proto.ModeDefault, decisionRow.ExecutionMode)
		d.grantStart(t, decisionRow, fx)
		if !d.state.GrantStarted {
			t.Fatalf("grant start state = %+v", d.state)
		}
	})

	t.Run("execution_offer_stale_answer_and_recovery", func(t *testing.T) {
		fx := permReadyFixture()
		row1 := permPreview(fx, "task-1")
		_, fresh1 := permReview(t, row1)
		d := newPermTraceDriver(t, "execution_offer_stale_answer_and_recovery")
		d.freshPreview(t, row1)
		d.observePreview(t, row1)
		offer1 := d.offer(t, fresh1[0])

		driftFx := permDriftedReadyFixture()
		row2 := permPreview(driftFx, "task-1")
		_, fresh2 := permReview(t, row2)
		d.freshPreview(t, row2)
		d.observePreview(t, row2)
		offer2 := permconfirm.BuildExecutionOffer(fresh2[0], "sess-1", time.Unix(1700000000, 0).UTC(), "scope-1")
		if offer2 == nil || offer2.Revision == offer1.Revision {
			t.Fatalf("drifted offer = %+v", offer2)
		}
		d.registerOffer(t, offer2, d.state.OfferRev)
		d.answerStale(t, proto.ModeBypass, offer1.Revision, offer1, offer2)

		decisionRow, _ := d.recordGrant(t, proto.ModeBypass, offer2.Revision, offer2, offer2)
		if decisionRow.ExecutionHost != proto.EngineOrca {
			t.Fatalf("recorded drifted grant = %+v", decisionRow)
		}
		d.grantStart(t, decisionRow, driftFx)
		if !d.state.GrantStarted {
			t.Fatalf("drifted grant start state = %+v", d.state)
		}
	})

	t.Run("execution_grant_stale_refused", func(t *testing.T) {
		fx := permReadyFixture()
		row1 := permPreview(fx, "task-1")
		_, fresh1 := permReview(t, row1)
		d := newPermTraceDriver(t, "execution_grant_stale_refused")
		d.freshPreview(t, row1)
		d.observePreview(t, row1)
		offer1 := d.offer(t, fresh1[0])
		decisionRow, _ := d.recordGrant(t, proto.ModeBypass, offer1.Revision, offer1, offer1)

		driftFx := permDriftedReadyFixture()
		row2 := permPreview(driftFx, "task-1")
		_, fresh2 := permReview(t, row2)
		d.freshPreview(t, row2)
		d.observePreview(t, row2)
		offer2 := permconfirm.BuildExecutionOffer(fresh2[0], "sess-1", time.Unix(1700000000, 0).UTC(), "scope-1")
		d.registerOffer(t, offer2, d.state.OfferRev)
		d.replay(t, proto.ModeBypass, decisionRow.ExecutionMode)
		d.replay(t, proto.ModeDefault, decisionRow.ExecutionMode)
		d.grantStart(t, decisionRow, driftFx)
		if d.state.GrantStarted {
			t.Fatalf("stale grant start state = %+v", d.state)
		}
	})
}
