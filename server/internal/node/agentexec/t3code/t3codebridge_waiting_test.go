package t3code

import (
	"os"
	"path/filepath"
	"testing"
)

// What the file holds is taken only as a started waiting session of this bridge: a waiting session's id, a thread, and
// one session per thread. A file that cannot be read is left as it is, and nothing is written over it; one that does not
// parse keeps nothing. Neither is fatal, and no file is made while there is nothing to keep.
func TestT3CodeLoadWaitingTakesOnlyStartedWaitingSessions(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, WaitingFile)
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() string {
		t.Helper()
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	load := func() *t3codeBridge {
		b := newT3CodeBridge(nil, nil, t.Logf)
		b.waitFile = file
		b.loadWaiting()
		return b
	}

	write(`{"sessions":[
		{"session_id":"t3code-new-11111111-1111-4111-8111-111111111111","thread_id":"thr-a","project_id":"proj-1","since":"2026-12-01T08:00:00Z"},
		{"session_id":"t3code-new-22222222-2222-4222-8222-222222222222","thread_id":"thr-a"},
		{"session_id":"t3code-thr-b","thread_id":"thr-b"},
		{"session_id":"t3code-new-33333333-3333-4333-8333-333333333333","thread_id":"  "},
		{"session_id":"t3code-new-bad id","thread_id":"thr-c"}
	]}`)
	b := load()
	const sid = "t3code-new-11111111-1111-4111-8111-111111111111"
	if len(b.waiting) != 1 {
		t.Fatalf("waiting = %v, want only the first entry", b.waiting)
	}
	if w := b.waiting[sid]; w == nil || w.thread.ThreadID != "thr-a" || w.thread.ProjectID != "proj-1" || !w.listed {
		t.Fatalf("restored = %+v", w)
	}
	if opened := b.openedLocked(); opened["thr-a"] != sid {
		t.Fatalf("opened = %v", opened)
	}
	if b.threadOf[sid] != "thr-a" { // before the first refresh, a message to it goes to its thread
		t.Fatalf("threadOf = %v", b.threadOf)
	}
	// Nothing changed since the read: nothing is written back.
	before := read()
	b.keepWaiting()
	if after := read(); after != before {
		t.Fatalf("an unchanged set was rewritten: %s", after)
	}

	// A file that does not parse keeps nothing, and is replaced only at a change.
	for _, bad := range []string{`not json`, `{"sessions":"x"}`} {
		write(bad)
		b := load()
		if len(b.waiting) != 0 {
			t.Fatalf("%q restored %v", bad, b.waiting)
		}
		if b.keepWaiting(); read() != bad {
			t.Fatalf("%q was rewritten with no change: %s", bad, read())
		}
	}

	// No file: none is made while there is nothing to keep.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if b := load(); len(b.waiting) != 0 {
		t.Fatalf("no file restored %v", b.waiting)
	} else if b.keepWaiting(); fileExists(file) {
		t.Fatal("a file was made with nothing to keep")
	}

	// A file that cannot be read (here a folder in its place) is left as it is: the bridge keeps nothing over it.
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	unread := load()
	unread.waiting["t3code-new-44444444-4444-4444-8444-444444444444"] = &t3codeWaiting{thread: t3codeThreadListed{ThreadID: "thr-d"}}
	if unread.keepWaiting(); unread.waitFile != "" || unread.kept != "" {
		t.Fatalf("an unreadable file was written over: waitFile %q, kept %q", unread.waitFile, unread.kept)
	}
	if st, err := os.Stat(file); err != nil || !st.IsDir() {
		t.Fatalf("the unreadable file was replaced: %v %v", st, err)
	}

	none := newT3CodeBridge(nil, nil, t.Logf) // no runtime socket, so no file at all
	none.loadWaiting()
	none.keepWaiting()
	if len(none.waiting) != 0 {
		t.Fatal("a bridge with no file restored sessions")
	}
}
