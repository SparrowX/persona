package panebind

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgyHerdrTitleTrackerDedupsCoalescesAndPrunes(t *testing.T) {
	var tr AgyHerdrTitleTracker

	// Whitespace collapses and long titles clip cleanly.
	if got := normalizeAgyHerdrTitle("  Fix\n\tbuild  "); got != "Fix build" {
		t.Fatalf("normalizeAgyHerdrTitle = %q, want %q", got, "Fix build")
	}
	if got := normalizeAgyHerdrTitle(strings.Repeat("a", 150)); len([]rune(got)) != maxAgyHerdrTitleRunes {
		t.Fatalf("clipped rune len = %d, want %d", len([]rune(got)), maxAgyHerdrTitleRunes)
	}

	// First claim succeeds; duplicate while in flight is suppressed.
	title1, seq1, ok := tr.claim("herdr:w1:p1", "s1", "c1", "First Title")
	if !ok || title1 != "First Title" || seq1 != 1 {
		t.Fatalf("claim 1 = (%q, %d, %v)", title1, seq1, ok)
	}
	if _, _, ok := tr.claim("herdr:w1:p1", "s1", "c1", "  First   Title "); ok {
		t.Fatal("duplicate in-flight claim should return false")
	}

	// Newer titles arriving while in flight coalesce to the latest one.
	if _, _, ok := tr.claim("herdr:w1:p1", "s1", "c1", "Intermediate Title"); ok {
		t.Fatal("overlapping claim should queue instead of starting concurrent sync")
	}
	if _, _, ok := tr.claim("herdr:w1:p1", "s2", "c2", "Final Title"); ok {
		t.Fatal("second overlapping claim should coalesce")
	}

	// Completing the first returns the coalesced final target.
	ns, nc, nt, seq2, more := tr.finish("herdr:w1:p1", seq1, true)
	if !more || ns != "s2" || nc != "c2" || nt != "Final Title" || seq2 != 2 {
		t.Fatalf("finish 1 = (%q, %q, %q, %d, %v)", ns, nc, nt, seq2, more)
	}

	// Failing the second leaves synced at "First Title" so a later pass can retry "Final Title".
	if _, _, _, _, more := tr.finish("herdr:w1:p1", seq2, false); more {
		t.Fatal("finish 2 should not have more work")
	}
	retryTitle, seq3, ok := tr.claim("herdr:w1:p1", "s2", "c2", "Final Title")
	if !ok || retryTitle != "Final Title" || seq3 != 3 {
		t.Fatalf("retry claim after failure = (%q, %d, %v)", retryTitle, seq3, ok)
	}
	if _, _, _, _, more := tr.finish("herdr:w1:p1", seq3, true); more {
		t.Fatal("finish 3 should complete cleanly")
	}

	// Already synced title is deduplicated.
	if _, _, ok := tr.claim("herdr:w1:p1", "s2", "c2", "Final Title"); ok {
		t.Fatal("already-synced title should be deduplicated")
	}

	// Prune retains in-flight panes until finish so reused pane IDs serialize instead of racing concurrently,
	// and drops pruned in-flight entries on finish when no replacement arrived.
	_, oldSeq, ok := tr.claim("herdr:w1:p2", "old-s", "old-c", "Old Pane Title")
	if !ok {
		t.Fatal("claim on p2 should succeed")
	}
	tr.Prune(map[string]bool{})
	if _, _, ok := tr.claim("herdr:w1:p2", "new-s", "new-c", "New Pane Title"); ok {
		t.Fatal("reused pane while old rename is in flight must queue instead of starting concurrent rename")
	}
	ns, nc, nt, newSeq, more := tr.finish("herdr:w1:p2", oldSeq, true)
	if !more || ns != "new-s" || nc != "new-c" || nt != "New Pane Title" || newSeq <= oldSeq {
		t.Fatalf("finish after Prune+reuse = (%q, %q, %q, %d, %v), want queued replacement with seq > %d", ns, nc, nt, newSeq, more, oldSeq)
	}
	if _, _, _, _, more := tr.finish("herdr:w1:p2", oldSeq, true); more {
		t.Fatal("stale finish must be ignored")
	}
	// Pruned in-flight pane with no replacement is dropped on finish so a later reuse claims cleanly.
	tr.Prune(map[string]bool{})
	if _, _, _, _, more := tr.finish("herdr:w1:p2", newSeq, true); more {
		t.Fatal("pruned pane without replacement should not queue follow-up")
	}
	if _, seqAfter, ok := tr.claim("herdr:w1:p2", "third-s", "third-c", "New Pane Title"); !ok || seqAfter <= newSeq {
		t.Fatalf("claim after pruned finish = (%d, %v), want ok with seq > %d", seqAfter, ok, newSeq)
	}
	// Reused pane with the SAME title as the pruned in-flight rename must still dispatch after old finish succeeds.
	_, sameOldSeq, ok := tr.claim("herdr:w1:p3", "old-s", "old-c", "Shared Title")
	if !ok {
		t.Fatal("claim on p3 should succeed")
	}
	tr.Prune(map[string]bool{})
	if _, _, ok := tr.claim("herdr:w1:p3", "new-s", "new-c", "Shared Title"); ok {
		t.Fatal("reused pane with same title while old rename is in flight must queue")
	}
	if _, _, ok := tr.claim("herdr:w1:p3", "new-s", "new-c", "Shared Title"); ok {
		t.Fatal("repeated same-title claim on reused pane must keep pending queued")
	}
	ns, nc, nt, sameNewSeq, more := tr.finish("herdr:w1:p3", sameOldSeq, true)
	if !more || ns != "new-s" || nc != "new-c" || nt != "Shared Title" || sameNewSeq <= sameOldSeq {
		t.Fatalf("finish after Prune+same-title reuse = (%q, %q, %q, %d, %v), want queued same-title replacement", ns, nc, nt, sameNewSeq, more)
	}
	if _, _, _, _, more := tr.finish("herdr:w1:p3", sameNewSeq, true); more {
		t.Fatal("replacement same-title finish should complete cleanly")
	}

	if _, _, ok := tr.claim("herdr:w1:p1", "s2", "c2", "Final Title"); !ok {
		t.Fatal("reused idle pane after Prune should sync again")
	}
	// Same-title switch to a different (sessionID, conversation) WITHOUT Prune must NOT be suppressed.
	_, sameIdleSeq, ok := tr.claim("herdr:w1:p4", "sess-a", "conv-a", "Shared Name")
	if !ok {
		t.Fatal("initial claim on p4 should succeed")
	}
	if _, _, ok := tr.claim("herdr:w1:p4", "sess-b", "conv-b", "Shared Name"); ok {
		t.Fatal("same-title target switch while in-flight must queue")
	}
	ns, nc, nt, switchSeq, more := tr.finish("herdr:w1:p4", sameIdleSeq, true)
	if !more || ns != "sess-b" || nc != "conv-b" || nt != "Shared Name" || switchSeq <= sameIdleSeq {
		t.Fatalf("finish after in-flight same-title switch without Prune = (%q, %q, %q, %d, %v)", ns, nc, nt, switchSeq, more)
	}
	if _, _, _, _, more := tr.finish("herdr:w1:p4", switchSeq, true); more {
		t.Fatal("follow-up finish on p4 should complete cleanly")
	}
	if _, _, ok := tr.claim("herdr:w1:p4", "sess-b", "conv-b", "Shared Name"); ok {
		t.Fatal("duplicate claim for identical (session, conv, title) must still be deduplicated")
	}
	if _, seqC, ok := tr.claim("herdr:w1:p4", "sess-c", "conv-c", "Shared Name"); !ok || seqC <= switchSeq {
		t.Fatalf("idle same-title target switch without Prune = (%d, %v), want ok", seqC, ok)
	}
}

func TestIsNativeExecutablePath(t *testing.T) {
	dir := t.TempDir()
	validPE := make([]byte, 68)
	validPE[0], validPE[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(validPE[60:64], 64)
	copy(validPE[64:68], []byte{'P', 'E', 0, 0})
	cases := []struct {
		name string
		body []byte
		want bool
	}{
		{"elf", []byte("\x7fELF\x02\x01"), true},
		{"macho64", []byte{0xcf, 0xfa, 0xed, 0xfe, 0x00}, true},
		{"fat", []byte{0xca, 0xfe, 0xba, 0xbe, 0x00}, true},
		{"pe_valid", validPE, true},
		{"mz_short_text", []byte("MZ=1\n"), false},
		{"mz_long_shell_text", []byte("MZ=1\n" + strings.Repeat("# comment padding\n", 8) + "exec agy --dangerously-skip-permissions\n"), false},
		{"shebang_script", []byte("#!/bin/sh\nexec agy \"$@\"\n"), false},
		{"shebang_free_shell_text", []byte("exec /usr/local/bin/agy --dangerously-skip-permissions \"$@\"\n"), false},
		{"empty", []byte{}, false},
	}
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name)
		if err := os.WriteFile(p, tc.body, 0o700); err != nil {
			t.Fatal(err)
		}
		if got := IsNativeExecutablePath(p); got != tc.want {
			t.Errorf("IsNativeExecutablePath(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAgyPlanArgvConflict(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"agy"}, false},
		{[]string{"agy", "--mode", "plan"}, false},
		{[]string{"agy", "--mode=plan"}, false},
		{[]string{"agy", "-mode", "plan", "--sandbox"}, false},
		{[]string{"agy", "-mode=plan", "--model", "auto"}, false},
		{[]string{"agy", "-mode"}, true},
		{[]string{"agy", "-mode=auto"}, true},
		{[]string{"agy", "-mode", "accept-edits"}, true},
		{[]string{"agy", "--mode=plan", "-dangerously-skip-permissions=true"}, true},
		{[]string{"agy", "-dangerously-skip-permissions"}, true},
		{[]string{"agy", "--dangerously-skip-permissions=false"}, true},
		{[]string{"agy", "--"}, true},
		{[]string{"agy", "--dangerously-skip-permissions"}, true},
		{[]string{"agy", "--mode", "auto"}, true},
		{[]string{"agy", "--mode=accept-edits"}, true},
		{[]string{"agy", "--mode=bypass"}, true},
	} {
		if got := AgyPlanArgvConflict(tc.args); got != tc.want {
			t.Fatalf("AgyPlanArgvConflict(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}
