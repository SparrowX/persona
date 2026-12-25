package local

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

func initDeleteTestRepo(t *testing.T) (repo, linked string) {
	t.Helper()
	repo = portRepo(t)
	linked = filepath.Join(filepath.Dir(repo), "disposable")
	runPullGit(t, repo, "worktree", "add", "-b", "disposable", "--", linked)
	return repo, linked
}

func TestInspectWorktreeDeletionGuardsAndDigestSensitivity(t *testing.T) {
	ctx := i18n.With(t.Context(), i18n.Resolve("en"))
	repo, linked := initDeleteTestRepo(t)

	// Main checkout must always be refused even when caller metadata is wrong.
	if _, err := InspectWorktreeDeletion(ctx, repo, false); err == nil {
		t.Fatal("expected main checkout refusal")
	}

	// Missing path, regular file, and symlink directory must be refused.
	if _, err := InspectWorktreeDeletion(ctx, filepath.Join(repo, "missing"), false); err == nil {
		t.Fatal("expected missing path refusal")
	}
	filePath := filepath.Join(filepath.Dir(repo), "plain.txt")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectWorktreeDeletion(ctx, filePath, true); err == nil {
		t.Fatal("expected file path refusal")
	}
	if runtime.GOOS != "windows" {
		sym := filepath.Join(filepath.Dir(repo), "linked-sym")
		if err := os.Symlink(linked, sym); err != nil {
			t.Fatal(err)
		}
		if _, err := InspectWorktreeDeletion(ctx, sym, false); err == nil {
			t.Fatal("expected symlink root refusal")
		}
	}

	// Folder mode skips Git checks and reports 0 dirty files.
	folderDir := mkdir(t, filepath.Join(t.TempDir(), "folder"))
	folderSnap, err := InspectWorktreeDeletion(ctx, folderDir, true)
	if err != nil || folderSnap.Dirty() != 0 {
		t.Fatalf("folder inspect = %+v, %v", folderSnap, err)
	}
	folderAgain, err := InspectWorktreeDeletion(ctx, folderDir, true)
	if err != nil || !folderSnap.SameCheckout(folderAgain) {
		t.Fatalf("folder SameCheckout failed: %v", err)
	}

	// Clean linked worktree snapshot matches itself.
	clean1, err := InspectWorktreeDeletion(ctx, linked, false)
	if err != nil || clean1.Dirty() != 0 {
		t.Fatalf("clean inspect = %+v, %v", clean1, err)
	}
	clean2, err := InspectWorktreeDeletion(ctx, linked, false)
	if err != nil || !clean1.SameCheckout(clean2) {
		t.Fatalf("identical clean checkout did not match: %v", err)
	}

	// Untracked file addition changes dirty count and digest.
	untracked := filepath.Join(linked, "note.txt")
	if err := os.WriteFile(untracked, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirtyOld, err := InspectWorktreeDeletion(ctx, linked, false)
	if err != nil || dirtyOld.Dirty() != 1 || clean1.SameCheckout(dirtyOld) {
		t.Fatalf("untracked add: dirty=%d same=%v err=%v", dirtyOld.Dirty(), clean1.SameCheckout(dirtyOld), err)
	}

	// Modifying untracked file content keeps dirty count 1 but changes digest.
	if err := os.WriteFile(untracked, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	dirtyNew, err := InspectWorktreeDeletion(ctx, linked, false)
	if err != nil || dirtyNew.Dirty() != 1 || dirtyOld.SameCheckout(dirtyNew) {
		t.Fatalf("untracked edit: dirty=%d same=%v err=%v", dirtyNew.Dirty(), dirtyOld.SameCheckout(dirtyNew), err)
	}

	// Untracked symlink target change changes digest.
	if runtime.GOOS != "windows" {
		symFile := filepath.Join(linked, "link-note")
		if err := os.Symlink("target-a", symFile); err != nil {
			t.Fatal(err)
		}
		symSnapA, err := InspectWorktreeDeletion(ctx, linked, false)
		if err != nil {
			t.Fatal(err)
		}
		_ = os.Remove(symFile)
		if err := os.Symlink("target-b", symFile); err != nil {
			t.Fatal(err)
		}
		symSnapB, err := InspectWorktreeDeletion(ctx, linked, false)
		if err != nil || symSnapA.SameCheckout(symSnapB) {
			t.Fatalf("symlink target change not detected: err=%v", err)
		}
		_ = os.Remove(symFile)
	}
	_ = os.Remove(untracked)

	// New HEAD commit changes digest even when working tree stays clean.
	runPullGit(t, linked, "commit", "--allow-empty", "-m", "after preview")
	afterCommit, err := InspectWorktreeDeletion(ctx, linked, false)
	if err != nil || afterCommit.Dirty() != 0 || clean1.SameCheckout(afterCommit) {
		t.Fatalf("HEAD change not detected: dirty=%d err=%v", afterCommit.Dirty(), err)
	}

	// Directory replacement at same path is rejected by os.SameFile.
	if err := os.Rename(linked, linked+"-moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(linked, 0o700); err != nil {
		t.Fatal(err)
	}
	replaced, err := InspectWorktreeDeletion(ctx, linked, true)
	if err != nil || afterCommit.SameCheckout(replaced) {
		t.Fatalf("replaced directory was accepted: err=%v", err)
	}
}

func TestValidateDeleteInputRejectsInvalidCombinations(t *testing.T) {
	ctx := i18n.With(t.Context(), i18n.Resolve("en"))
	cases := []struct {
		name                                        string
		kind                                        string
		preview, reconcile, revoke                  bool
		token                                       string
		force, deleteBranch, closeOnly, wantInvalid bool
	}{
		{name: "valid orca preview", kind: "orca", preview: true},
		{name: "valid herdr revoke", kind: "herdr", reconcile: true, revoke: true, token: "tok"},
		{name: "revoke non-herdr", kind: "orca", reconcile: true, revoke: true, token: "tok", wantInvalid: true},
		{name: "revoke without reconcile", kind: "herdr", revoke: true, token: "tok", wantInvalid: true},
		{name: "revoke with preview", kind: "herdr", preview: true, reconcile: true, revoke: true, token: "tok", wantInvalid: true},
		{name: "revoke empty token", kind: "herdr", reconcile: true, revoke: true, wantInvalid: true},
		{name: "revoke with force", kind: "herdr", reconcile: true, revoke: true, token: "tok", force: true, wantInvalid: true},
		{name: "revoke with delete_branch", kind: "herdr", reconcile: true, revoke: true, token: "tok", deleteBranch: true, wantInvalid: true},
		{name: "revoke with close_only", kind: "herdr", reconcile: true, revoke: true, token: "tok", closeOnly: true, wantInvalid: true},
		{name: "preview with reconcile", kind: "orca", preview: true, reconcile: true, wantInvalid: true},
		{name: "preview with token", kind: "orca", preview: true, token: "tok", wantInvalid: true},
		{name: "preview with force", kind: "orca", preview: true, force: true, wantInvalid: true},
		{name: "preview with delete_branch", kind: "orca", preview: true, deleteBranch: true, wantInvalid: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateDeleteInput(ctx, tc.kind, tc.preview, tc.reconcile, tc.revoke, tc.token, tc.force, tc.deleteBranch, tc.closeOnly)
			if (err != nil) != tc.wantInvalid {
				t.Fatalf("ValidateDeleteInput() err = %v, wantInvalid=%v", err, tc.wantInvalid)
			}
		})
	}
}

func TestDeletePreviewStoreStateMachineAndIsolation(t *testing.T) {
	ctx := i18n.With(t.Context(), i18n.Resolve("en"))
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

	stateA := new(State)
	stateA.SetDeletePreviewClock(func() time.Time { return now })
	svcA := New(stateA, t.TempDir(), t.TempDir(), nil, false, testHost{})

	stateB := new(State)
	stateB.SetDeletePreviewClock(func() time.Time { return now })
	svcB := New(stateB, t.TempDir(), t.TempDir(), nil, false, testHost{})

	snap, err := InspectWorktreeDeletion(ctx, t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}

	tok1, err := svcA.RememberDeletePreview(snap, "phone", "ws-1")
	if err != nil || len(tok1) != 64 {
		t.Fatalf("RememberDeletePreview = %q, %v", tok1, err)
	}
	tok2, err := svcA.RememberDeletePreview(snap, "phone", "ws-1")
	if err != nil || tok2 == tok1 {
		t.Fatalf("tokens collided: %q %q %v", tok1, tok2, err)
	}

	// State isolation: another node's State must never see tok1.
	if entry, _ := svcB.LookupDeletePreview(tok1); entry != nil {
		t.Fatal("preview token crossed node State boundary")
	}

	entry1, dispatched := svcA.LookupDeletePreview(tok1)
	if entry1 == nil || dispatched || entry1.Payload() != "ws-1" || !svcA.PreviewFresh(entry1) {
		t.Fatalf("lookup tok1 = %+v, dispatched=%v", entry1, dispatched)
	}

	// Confirmation window expires after 10 minutes while 24h retention stays available for reconcile.
	now = now.Add(11 * time.Minute)
	if svcA.PreviewFresh(entry1) {
		t.Fatal("preview stayed fresh past 10 minutes")
	}
	if retained, _ := svcA.LookupDeletePreview(tok1); retained == nil {
		t.Fatal("preview vanished before 24h retention")
	}

	// Single-dispatch fence: first ClaimDeleteDispatch succeeds, second fails with delete_dispatched.
	if err := svcA.ClaimDeleteDispatch(ctx, entry1); err != nil {
		t.Fatalf("first dispatch failed: %v", err)
	}
	if err := svcA.ClaimDeleteDispatch(ctx, entry1); err == nil {
		t.Fatal("second dispatch was allowed")
	}
	if _, dispatched := svcA.LookupDeletePreview(tok1); !dispatched {
		t.Fatal("dispatched flag not observable on lookup")
	}

	// Herdr owner-bound revocation fence on tok2: non-owner rejected, owner revokes, dispatched blocks revoke.
	matchWS1 := func(p any) bool { return p == "ws-1" }
	if _, _, _, _, err := svcA.CheckHerdrDeletePreview(ctx, tok2, "other-device", true, matchWS1); err == nil {
		t.Fatal("non-owner revoked preview")
	}
	_, owned, revoked, disp, err := svcA.CheckHerdrDeletePreview(ctx, tok2, "phone", true, matchWS1)
	if err != nil || !owned || !revoked || disp {
		t.Fatalf("owner revoke = owned:%v revoked:%v disp:%v err:%v", owned, revoked, disp, err)
	}
	entry2, _ := svcA.LookupDeletePreview(tok2)
	if err := svcA.ClaimDeleteDispatch(ctx, entry2); err == nil || !strings.Contains(strings.ToLower(err.Error()), "changed") && !strings.Contains(strings.ToLower(err.Error()), "preview") {
		t.Fatalf("revoked preview dispatched or wrong error: %v", err)
	}

	// Already-dispatched tok1 cannot be revoked even by its owner.
	_, owned, revoked, disp, err = svcA.CheckHerdrDeletePreview(ctx, tok1, "phone", true, matchWS1)
	if err != nil || !owned || revoked || !disp {
		t.Fatalf("revoke after dispatch = owned:%v revoked:%v disp:%v err:%v", owned, revoked, disp, err)
	}

	// Past 24 hours: lookup rejects and subsequent RememberDeletePreview evicts stale records.
	now = now.Add(25 * time.Hour)
	if expired, _ := svcA.LookupDeletePreview(tok1); expired != nil {
		t.Fatal("preview survived past 24h retention")
	}
	if _, _, _, _, err := svcA.CheckHerdrDeletePreview(ctx, tok2, "phone", true, matchWS1); err == nil {
		t.Fatal("expired preview accepted by Herdr check")
	}
	if _, err := svcA.RememberDeletePreview(snap, "", "ws-fresh"); err != nil {
		t.Fatal(err)
	}
	stateA.deletePreviews.mu.Lock()
	remaining := len(stateA.deletePreviews.previews)
	stateA.deletePreviews.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("stale previews not evicted: %d remaining", remaining)
	}
}
