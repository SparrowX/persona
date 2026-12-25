package tuisubmittest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
)

// Session is a conversation's transcript and journal, driven the way Claude Code and successive bridges leave them.
type Session struct {
	t               *testing.T
	config, id      string
	script, journal string
}

// NewSession makes conversation id's transcript in a profile of its own; journal is where the node keeps its messages.
func NewSession(t *testing.T, id, journal string) *Session {
	t.Helper()
	config := t.TempDir()
	s := &Session{t: t, config: config, id: id, script: filepath.Join(config, "projects", "p", id+".jsonl"), journal: journal}
	if err := os.MkdirAll(filepath.Dir(s.script), 0o700); err != nil {
		t.Fatal(err)
	}
	s.row(map[string]any{"type": "user", "uuid": "running", "message": map[string]any{"content": "the turn under way"}})
	return s
}

// Config is the profile directory the transcript is found in.
func (s *Session) Config() string { return s.config }

func (s *Session) row(v map[string]any) {
	s.t.Helper()
	raw, _ := json.Marshal(v)
	f, err := os.OpenFile(s.script, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		s.t.Fatal(err)
	}
	_, err = f.Write(append(raw, '\n'))
	if closeErr := f.Close(); err != nil || closeErr != nil {
		s.t.Fatal(err, closeErr)
	}
}

func (s *Session) queue(text string) {
	s.row(map[string]any{"type": "queue-operation", "operation": "enqueue", "content": text})
}

// Line is owner message words as the node writes it, sent now.
func Line(words string) []byte {
	raw, _ := json.Marshal(map[string]any{"type": "user", "uuid": "token " + words, "client_msg_id": words, "sent_at": time.Now(),
		"message": map[string]any{"content": words}})
	return append(raw, '\n')
}

// Bridge is what the node's bridge gets to run its submit loop.
type Bridge struct {
	Config   string
	Journal  *tuisubmit.InputJournal
	Pane     tuisubmit.InputPane
	Replay   [][]byte
	Lines    chan []byte
	TypeText func(context.Context, string) error
	Notice   func(string)
}

func (s *Session) open(typeText func(context.Context, string) error, lines ...[]byte) *Bridge {
	s.t.Helper()
	j, replay, _, err := tuisubmit.PrepareInputJournal(s.t.Context(), s.journal)
	if err != nil {
		s.t.Fatal(err)
	}
	b := &Bridge{Config: s.config, Journal: j, Pane: tuisubmit.CaptureInputPane(2_147_483_646), Replay: replay, Lines: make(chan []byte, 8), TypeText: typeText}
	for _, l := range lines {
		b.Lines <- l
	}
	return b
}

// recovered is what the next process would type, and what became of the rest.
func (s *Session) recovered() string {
	s.t.Helper()
	j, replay, outcomes, err := tuisubmit.PrepareInputJournal(s.t.Context(), s.journal)
	if err != nil {
		s.t.Fatal(err)
	}
	defer j.Close()
	var out []string
	for _, l := range replay {
		var m struct {
			ID string `json:"client_msg_id"`
		}
		_ = json.Unmarshal(l, &m)
		out = append(out, "replay "+m.ID)
	}
	for _, o := range outcomes {
		out = append(out, string(o.State)+" "+string(o.ClientMsgID))
	}
	return strings.Join(out, ", ")
}

// left queues words in a process that ends before it reads them.
func (s *Session) left(words ...string) {
	s.t.Helper()
	j, _, _, err := tuisubmit.PrepareInputJournal(s.t.Context(), s.journal)
	if err != nil {
		s.t.Fatal(err)
	}
	defer j.Close()
	for _, w := range words {
		marker, send, err := j.StageLine(Line(w), s.script, tuisubmit.CaptureInputPane(2_147_483_646), false)
		if err != nil || !send {
			s.t.Fatalf("stage %s: %v, %v", w, send, err)
		}
		s.queue(w + "\n\n" + marker)
	}
}

func (s *Session) want(got, want string) {
	s.t.Helper()
	if got != want {
		s.t.Fatalf("got %q, want %q", got, want)
	}
}

// CheckSendAfterStop: the ending process's recovery runs after the owner stopped and wrote again. submit types what the
// bridge gets until ctx ends.
func (s *Session) CheckSendAfterStop(stop, recover func(), submit func(context.Context, *Bridge)) {
	s.t.Helper()
	s.left("before the stop")
	waiting := Line("waiting at the stop")
	stop()
	time.Sleep(2 * time.Millisecond)
	fresh := Line("after the stop")
	time.Sleep(2 * time.Millisecond)
	recover()
	ctx, cancel := context.WithTimeout(s.t.Context(), 20*time.Second)
	defer cancel()
	var typed []string
	var notice string
	b := s.open(func(_ context.Context, text string) error {
		typed = append(typed, strings.SplitN(text, "\n", 2)[0])
		cancel()
		return nil
	}, waiting, fresh)
	defer b.Journal.Close()
	b.Notice = func(text string) { notice += text }
	submit(ctx, b)
	s.want(strings.Join(typed, ", "), "after the stop")
	if !strings.Contains(notice, `"state":"cancelled"`) {
		s.t.Fatalf("the message the stop held back was dropped without a word: %q", notice)
	}
	if strings.Contains(notice, `"is_error":true`) {
		s.t.Fatalf("the message the stop held back was reported as a failed turn: %q", notice)
	}
}

// CheckWaitingSurvives: the process ends while it submits one message and holds the next in memory.
func (s *Session) CheckWaitingSurvives(submit func(context.Context, *Bridge)) {
	s.t.Helper()
	for range 20 { // which of the two the loop sees first is up to select
		s := NewSession(s.t, s.id, filepath.Join(s.t.TempDir(), "inputs.json"))
		ctx, cancel := context.WithTimeout(s.t.Context(), 20*time.Second)
		var once sync.Once
		b := s.open(func(ctx context.Context, text string) error {
			s.queue(text)
			once.Do(cancel)
			<-ctx.Done()
			return ctx.Err()
		}, Line("submitting"), Line("waiting"))
		submit(ctx, b)
		_ = b.Journal.Close()
		s.want(s.recovered(), "replay submitting, replay waiting")
	}
}

// CheckFailedReplay: the first replay does not go in. Nothing older follows the message read after it.
func (s *Session) CheckFailedReplay(submit func(context.Context, *Bridge)) {
	s.t.Helper()
	s.left("first", "second")
	ctx, cancel := context.WithTimeout(s.t.Context(), 20*time.Second)
	defer cancel()
	b := s.open(nil)
	b.Notice = func(text string) {
		if strings.Contains(text, "did not get") {
			b.Lines <- Line("third")
		}
	}
	b.TypeText = func(_ context.Context, text string) error {
		if strings.HasPrefix(text, "third") {
			s.row(map[string]any{"type": "user", "uuid": "read", "message": map[string]any{"content": text}})
			cancel()
			return nil
		}
		return context.DeadlineExceeded
	}
	submit(ctx, b)
	_ = b.Journal.Close()
	got := strings.Split(s.recovered(), ", ")
	slices.Sort(got)
	s.want(strings.Join(got, ", "), "read third, unconfirmed first, unconfirmed second")
}

// CheckNodeWrites: a message the node writes is on disk first, and goes in once although a second send was given up on.
func (s *Session) CheckNodeWrites(stdin *io.WriteCloser, write func(id string, content ...map[string]any) error, stop func(), submit func(context.Context, *Bridge)) {
	s.t.Helper()
	checkAccepted(s.t, s.journal, stdin, write)
	s.checkAbandonedResend(stdin, write, stop, submit)
}

// checkAbandonedResend: a message was typed and stopped, and the owner's second send of it waits behind one that does not
// go in. The owner is told and writes the words again, so they go in once. write makes the node write a message.
func (s *Session) checkAbandonedResend(stdin *io.WriteCloser, write func(id string, content ...map[string]any) error, stop func(), submit func(context.Context, *Bridge)) {
	s.t.Helper()
	send := func(id, words string) []byte {
		out := &written{}
		*stdin = out
		if err := write(id, text(words)); err != nil || !bytes.Contains(out.line, []byte(words)) {
			s.t.Fatalf("the process got %q: %v", out.line, err)
		}
		return out.line
	}
	run := func(typeText func(context.Context, string) error, told func(), messages ...[2]string) {
		ctx, cancel := context.WithTimeout(s.t.Context(), 20*time.Second)
		defer cancel()
		started := time.Now()
		var lines [][]byte
		for _, m := range messages {
			lines = append(lines, send(m[0], m[1]))
		}
		b := s.open(nil, lines...)
		defer b.Journal.Close()
		b.Replay = tuisubmit.SentBefore(b.Replay, started) // the rest comes on stdin
		b.TypeText = func(ctx context.Context, text string) error {
			if len(b.Lines) == 0 {
				defer cancel()
			}
			return typeText(ctx, text)
		}
		b.Notice = func(text string) {
			if strings.Contains(text, "did not get") {
				told()
				cancel()
			}
		}
		submit(ctx, b)
	}
	report := func() {
		if _, err := tuisubmit.FlushInputReports(s.t.Context(), s.journal, func(context.Context, devicewire.ModelInputReport) error { return nil }); err != nil {
			s.t.Fatal(err)
		}
	}
	run(func(_ context.Context, text string) error { s.queue(text); return nil }, func() {}, [2]string{"one", "do once"})
	stop()
	s.want(s.recovered(), "cancelled one")
	report()
	s.want(s.recovered(), "")
	told := 0
	run(func(context.Context, string) error { return errors.New("the paste failed") }, func() { told++ }, [2]string{"ahead", "ahead"}, [2]string{"one", "do once"})
	if told != 1 {
		s.t.Fatalf("the owner was told %d times", told)
	}
	report()
	var typed []string
	run(func(_ context.Context, text string) error {
		typed = append(typed, strings.SplitN(text, "\n", 2)[0])
		return nil
	}, func() {}, [2]string{"manual", "do once"})
	s.want(strings.Join(typed, ", "), "do once")
}

func text(words string) map[string]any { return map[string]any{"type": "text", "text": words} }

type written struct{ line []byte }

func (w *written) Write(line []byte) (int, error) {
	w.line = append(w.line, line...)
	return len(line), nil
}

func (w *written) Close() error { return nil }

// CheckFallback: Claude Code's interactive screen does not start, so claude -p takes the new message. run runs the
// bridge, started now, with it on stdin.
func (s *Session) CheckFallback(run func(started time.Time, line []byte)) {
	s.t.Helper()
	s.left("older")
	started := time.Now()
	line := Line("newer")
	if err := tuisubmit.AcceptInput(s.journal, line); err != nil {
		s.t.Fatal(err)
	}
	run(started, line)
	s.want(s.recovered(), "unconfirmed older")
}

// CheckPassed: an owner's newer message goes into a process that tracks none.
func (s *Session) CheckPassed(pass func()) {
	s.t.Helper()
	s.left("older")
	pass()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) { // reported at once, not at the next process
		if raw, _ := os.ReadFile(s.journal); strings.Contains(string(raw), `"status":"unconfirmed"`) {
			s.want(s.recovered(), "unconfirmed older")
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	s.t.Fatal("nothing settled the older message")
}

type notices struct{ b *Bridge }

func (n notices) Write(line []byte) (int, error) {
	if n.b.Notice != nil {
		n.b.Notice(string(line))
	}
	return len(line), nil
}

// Notices hands what a bridge prints to b.Notice.
func Notices(b *Bridge) io.Writer { return notices{b} }

type nodeStdin struct {
	journal  string
	fail     error
	accepted bool
}

func (w *nodeStdin) Write(line []byte) (int, error) {
	w.accepted = tuisubmit.HasInputs(w.journal)
	return len(line), w.fail
}

func (w *nodeStdin) Close() error { return nil }

// checkAccepted: the message is on disk before the process gets it, and only while it can still go in.
func checkAccepted(t *testing.T, journal string, stdin *io.WriteCloser, write func(id string, content ...map[string]any) error) {
	t.Helper()
	for _, fail := range []error{errors.New("the process is gone"), nil} {
		got := &nodeStdin{journal: journal, fail: fail}
		*stdin = got
		if err := write("owner", text("words")); (err != nil) != (fail != nil) {
			t.Fatalf("write: %v, want %v", err, fail)
		}
		if !got.accepted {
			t.Fatal("the process got the message before it was on disk")
		}
		if kept := tuisubmit.HasInputs(journal); kept != (fail == nil) {
			t.Fatalf("accepted after a write that returned %v: %v", fail, kept)
		}
	}
	tuisubmit.ReleaseOwner(journal, "owner")
}

// Open is a stdin the node has not closed.
func Open(t *testing.T) io.Reader {
	r, w := io.Pipe()
	t.Cleanup(func() { _ = w.Close() })
	return r
}
