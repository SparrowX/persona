package orca

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
)

func TestBookNoteClosedAndPersonaID(t *testing.T) {
	b := OpenBook("")
	now := time.Unix(1_700_000_000, 0)
	provider := "3029711c-1234-5678-90ab-cdef12345678"
	e := b.Note(Entry{Orca: "oc1", Agent: "claude", Provider: provider, Cwd: "/p"}, now)
	if e.Persona != provider {
		t.Fatalf("claude provider id = %q", e.Persona)
	}
	// A second note keeps the assigned persona id.
	e2 := b.Note(Entry{Orca: "oc1", Agent: "codex", Provider: "cx", Title: "T"}, now.Add(time.Minute))
	if e2.Persona != provider || e2.Title != "T" {
		t.Fatalf("second note = %+v", e2)
	}
	open := map[string]bool{}
	taken := map[string]string{}
	closed := b.Closed(open, taken, now.Add(2*time.Hour))
	if len(closed) != 1 || closed[0].Orca != "oc1" {
		t.Fatalf("closed = %+v", closed)
	}
}

// What a chat is listed as while Orca does not list it: a bot's Home Chat by the bot's name until somebody names it, the
// one before a reset by its own title again, a chat of the bot's with no title of its own by its agent.
func TestClosedChatNames(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	const space, folder = "folder:h", "/home/example/.orca/bots/bot"
	home := Entry{Orca: "home-1", Agent: "claude", Cwd: folder, Space: space, SpaceName: "Помощник", Title: "Home", Bot: "Помощник", Home: true}
	with := func(e Entry, change func(*Entry)) Entry { change(&e); return e }
	for name, c := range map[string]struct {
		steps func(b *Book)
		want  map[string]string
	}{
		"the open Home Chat": {func(*Book) {}, map[string]string{"home-1": "Помощник"}},
		"after a reset": {func(b *Book) {
			b.Note(with(home, func(e *Entry) { e.Orca = "home-2" }), now)
		}, map[string]string{"home-1": "Home", "home-2": "Помощник"}},
		"another bot's Home Chat": {func(b *Book) {
			b.Note(with(home, func(e *Entry) { e.Orca, e.Space, e.Bot = "home-3", "folder:c", "Ελεγκτής" }), now)
		}, map[string]string{"home-1": "Помощник", "home-3": "Ελεγκτής"}},
		"named in Orca": {func(b *Book) {
			b.Note(with(home, func(e *Entry) { e.Title = "Operations" }), now)
		}, map[string]string{"home-1": "Operations"}},
		"named Home in Persona": {func(b *Book) {
			b.Name("home-1", "Home")
			b.Note(home, now) // Orca lists it again under the name it was given
		}, map[string]string{"home-1": "Home"}},
		"the bots not read yet": {func(b *Book) {
			b.Note(with(home, func(e *Entry) { e.Bot, e.Home = "", false }), now)
		}, map[string]string{"home-1": "Помощник"}},
		"chats with no title": {func(b *Book) {
			b.Note(with(home, func(e *Entry) { e.Orca, e.Title, e.Home = "run-1", "", false }), now)
			b.Note(with(home, func(e *Entry) { e.Orca, e.Title, e.Home, e.Agent = "run-2", "помощник", false, "antigravity" }), now)
			b.Note(Entry{Orca: "chat-1", Agent: "claude", Cwd: "/w/app", Space: "repo::/w/app"}, now)
		}, map[string]string{"home-1": "Помощник", "run-1": "Claude Code", "run-2": "Antigravity", "chat-1": "app"}},
	} {
		b := OpenBook("")
		b.Note(home, now)
		c.steps(b)
		got := map[string]string{}
		for _, e := range b.Closed(nil, nil, now) {
			got[e.Orca] = ClosedRow(e).Title
		}
		if !maps.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A closed chat's workspace has the name the book kept; an entry an earlier node wrote has its branch's or folder's.
func TestClosedChatWorkspaceName(t *testing.T) {
	for _, c := range []struct {
		e    Entry
		want string
	}{
		{Entry{Cwd: "/home/example/.orca/bots/bot-2", SpaceName: "Ελεγκτής"}, "Ελεγκτής"},
		{Entry{Cwd: "/home/example/.orca/bots/bot-2"}, "bot-2"},
		{Entry{Cwd: "/w/app", Branch: "refs/heads/feat"}, "feat"},
	} {
		if got := ClosedRow(c.e).SpaceName; got != c.want {
			t.Errorf("%+v: %q, want %q", c.e, got, c.want)
		}
	}
}

func TestPersonaIDPrefersStartedPrefix(t *testing.T) {
	if got := PersonaID("persona-abc123", "codex", ""); got != "abc123" {
		t.Fatalf("started prefix id = %q", got)
	}
	// An Orca id that is not a runtime id and has no usable provider gets the orca- fallback.
	if got := PersonaID("oc/x", "codex", ""); got != "orca-oc/x" {
		t.Fatalf("fallback id = %q", got)
	}
	// A plain runtime-shaped Orca id is used as-is.
	if got := PersonaID("oc-x", "codex", ""); got != "oc-x" {
		t.Fatalf("runtime id = %q", got)
	}
}

func TestEntryChangedIgnoresSeen(t *testing.T) {
	a := Entry{Orca: "o", Seen: 1}
	b := Entry{Orca: "o", Seen: 2}
	if EntryChanged(a, b) {
		t.Fatal("Seen alone is not a change")
	}
	b.Title = "x"
	if !EntryChanged(a, b) {
		t.Fatal("title change must be detected")
	}
}

// What the bridge knows of the bots' questions is there for the next node, in a private file of its own.
func TestBookKeepsBotQuestions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	file := filepath.Join(filepath.Dir(path), questionsFile)
	OpenBook(path).KeepBotQuestions(nil)
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("a file for no questions: %v", err)
	}
	want := []orcawire.BotQuestion{
		{Key: "item-1/e4", Bot: "bot-1", Attempt: 2, Failed: "why",
			Answer: &orcawire.BotAnswer{Card: "orcaitem_1", Lang: "en", Chat: "chat-1", Words: "Yes", Tries: 1}},
		{Key: "item-2/e1", Bot: "bot-1", Done: true},
		{Key: "item-3/e1", Bot: "bot-1", Done: true, Reached: true},
	}
	OpenBook(path).KeepBotQuestions(want)
	next := OpenBook(path)
	if got := next.BotQuestions(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the next node has %+v, want %+v", got, want)
	}
	if got := KeptBotQuestions(path); !reflect.DeepEqual(got, want) || KeptBotQuestions("") != nil {
		t.Fatalf("a reader without the book has %+v, want %+v", got, want)
	}
	if st, err := os.Stat(file); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("the file: %v, %v", st, err)
	}
	next.KeepBotQuestions([]orcawire.BotQuestion{})
	if got := OpenBook(path).BotQuestions(); len(got) != 0 {
		t.Fatalf("settled questions are still kept: %+v", got)
	}
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := OpenBook(path).BotQuestions(); got != nil {
		t.Fatalf("a damaged file gives %+v", got)
	}
}

func TestBookFlushPreservesDirtyAndCleansTempOnWriteFailure(t *testing.T) {
	t.Run("missing parent directory retries on next non-forced flush", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "nested")
		path := filepath.Join(dir, "chats.json")
		b := OpenBook(path)
		now := time.Unix(1_700_000_000, 0)
		b.Note(Entry{Orca: "oc-retry", Agent: "codex", Title: "Retry"}, now)

		// First flush fails because parent directory does not exist yet.
		b.Flush(now, false)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("expected no file after failed flush, stat err=%v", err)
		}

		// Once the parent directory exists, the very next non-forced flush (even within 5s)
		// must retry and persist the un-flushed state.
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		b.Flush(now.Add(time.Second), false)

		reloaded := OpenBook(path)
		got, ok := reloaded.Entry("oc-retry")
		if !ok || got.Title != "Retry" {
			t.Fatalf("entry lost after transient flush failure: got (%+v, %v)", got, ok)
		}
	})

	t.Run("failed rename removes temp file and preserves dirty state", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "chats.json")
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Fatal(err)
		}
		b := OpenBook(path)
		now := time.Unix(1_700_000_000, 0)
		b.Note(Entry{Orca: "oc-rename", Agent: "codex", Title: "Blocked"}, now)

		// Rename over a directory fails.
		b.Flush(now, true)

		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				t.Fatalf("failed rename left orphan temp file %q", e.Name())
			}
		}

		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		b.Flush(now.Add(time.Second), false)

		reloaded := OpenBook(path)
		got, ok := reloaded.Entry("oc-rename")
		if !ok || got.Title != "Blocked" {
			t.Fatalf("entry lost after rename failure: got (%+v, %v)", got, ok)
		}
	})
}

func TestBookFlushConcurrentWritesStayValidAndKeepAllEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "chats.json")
	b := OpenBook(path)
	base := time.Unix(1_700_000_000, 0)

	const workers = 8
	const perWorker = 12
	var wg sync.WaitGroup
	stopReader := make(chan struct{})
	readErrCh := make(chan error, 1)

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stopReader:
				return
			default:
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				continue
			}
			var decoded []Entry
			if err := json.Unmarshal(raw, &decoded); err != nil {
				select {
				case readErrCh <- fmt.Errorf("observed corrupt chats.json (%q): %w", string(raw), err):
				default:
				}
				return
			}
		}
	}()

	var writers sync.WaitGroup
	for w := range workers {
		writers.Add(1)
		go func(w int) {
			defer writers.Done()
			for i := range perWorker {
				id := fmt.Sprintf("oc-%d-%d", w, i)
				ts := base.Add(time.Duration(w*perWorker+i) * time.Second)
				b.Note(Entry{Orca: id, Agent: "codex", Title: id}, ts)
				b.Flush(ts, true)
			}
		}(w)
	}
	writers.Wait()
	b.Flush(base.Add(time.Hour), true)
	close(stopReader)
	wg.Wait()

	select {
	case err := <-readErrCh:
		t.Fatal(err)
	default:
	}

	reloaded := OpenBook(path)
	for w := range workers {
		for i := range perWorker {
			id := fmt.Sprintf("oc-%d-%d", w, i)
			if got, ok := reloaded.Entry(id); !ok || got.Title != id {
				t.Fatalf("missing entry %q after concurrent flushes: got (%+v, %v)", id, got, ok)
			}
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".tmp") {
			t.Fatalf("leftover temp file %q after concurrent flushes", f.Name())
		}
	}
}

// The chat behind a session: the one listed now, else the book's by the id it has or its agent's own session, the one
// seen last of two.
func TestChatOf(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	now := time.Unix(1_700_000_000, 0)
	b := OpenBook(path)
	b.Note(Entry{Orca: "oc-old", Agent: "claude", Provider: "3029711c-1234-4678-90ab-cdef12345678"}, now)
	b.Note(Entry{Orca: "oc-new", Agent: "claude", Provider: "3029711c-1234-4678-90ab-cdef12345678"}, now.Add(time.Hour))
	b.Note(Entry{Orca: "oc-codex", Agent: "codex", Provider: "thread-1"}, now)
	b.Flush(now, true)
	listed := map[string]string{"oc-open": "persona-1", "oc-unnamed": ""}
	for _, tc := range []struct {
		want string
		ids  []string
	}{
		{"oc-open", []string{"persona-1", ""}},
		{"oc-new", []string{"3029711c-1234-4678-90ab-cdef12345678", ""}},
		{"oc-codex", []string{"oc-codex"}},
		{"oc-codex", []string{"codex-public-id", "thread-1"}},
		{"", []string{"another-session", ""}},
	} {
		if got := ChatOf(listed, path, tc.ids...); got != tc.want {
			t.Errorf("%v: %q, want %q", tc.ids, got, tc.want)
		}
	}
	if got := ChatOf(nil, "", "persona-1"); got != "" {
		t.Errorf("without a bridge or a book: %q", got)
	}
	// Both are listed under the session they share: the later one, whatever order the list is read in.
	both := map[string]string{"oc-old": "shared", "oc-new": "shared"}
	for range 20 {
		if got := ChatOf(both, path, "shared"); got != "oc-new" {
			t.Fatalf("two chats of one session: %q", got)
		}
	}
}
