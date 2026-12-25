package codexdesktop

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These CodexReplyDesktop tests moved verbatim in behavior from
// server/internal/node/codex_desktop_ask_test.go (#41307, W13-5E). They exercise
// (*Driver).CodexReplyDesktop directly through the node-free Host, Remote, and
// QuestionTail ports without *Node.

type desktopAskFakeTail struct {
	mu       sync.Mutex
	open     []CodexAsk
	expected string
	seen     bool
	readable bool
}

func (f *desktopAskFakeTail) Lock()   { f.mu.Lock() }
func (f *desktopAskFakeTail) Unlock() { f.mu.Unlock() }
func (f *desktopAskFakeTail) Read() bool {
	return f.readable
}
func (f *desktopAskFakeTail) OpenQuestions() []CodexAsk {
	return append([]CodexAsk(nil), f.open...)
}
func (f *desktopAskFakeTail) ExpectReply(msg string) { f.expected = msg }
func (f *desktopAskFakeTail) ReplySeen() bool        { return f.seen }

func (f *desktopAskFakeTail) markSeen() {
	f.mu.Lock()
	f.seen = true
	f.open = nil
	f.mu.Unlock()
}

type desktopAskFakeCardStore struct {
	tail QuestionTail
}

func (s *desktopAskFakeCardStore) Tail(string, string) QuestionTail { return s.tail }

type desktopAskFakeHost struct {
	queueFakeHost
	ownerErr    error
	unavailable bool
	blocked     bool
	cards       []QuestionCard
}

func (h *desktopAskFakeHost) Owner(string) (Remote, ThreadInfo, error) {
	return h.remote, h.thread, h.ownerErr
}
func (h *desktopAskFakeHost) CodexBlocked(string) bool               { return h.blocked }
func (h *desktopAskFakeHost) DesktopQuestionUnavailable(string) bool { return h.unavailable }
func (h *desktopAskFakeHost) NativeQuestionVisible(proto.Session, any) bool {
	return true
}
func (h *desktopAskFakeHost) OwnPersonaOf() any { return nil }
func (h *desktopAskFakeHost) CodexCardsNow(context.Context, string) []QuestionCard {
	return h.cards
}
func (h *desktopAskFakeHost) CodexAppHistoryFile(Source) string { return "" }
func (h *desktopAskFakeHost) RefreshCodexAppHistory(string) error {
	return nil
}
func (h *desktopAskFakeHost) WithSendTrace(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, sendTraceFallbackKey{}, id)
}
func (h *desktopAskFakeHost) SendTrace(ctx context.Context) string {
	id, _ := ctx.Value(sendTraceFallbackKey{}).(string)
	return id
}

func checkDesktopAnswerWait(t *testing.T, err error, want string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodexAnswerBusy {
		t.Fatalf("expected a queued desktop answer, got %v", err)
	}
	var data codexask.BusyAnswerData
	if json.Unmarshal(re.Data, &data) != nil || data.Delivered != "none" || data.Reason != want {
		t.Fatalf("wait detail = %s, want delivered=none reason=%s", re.Data, want)
	}
}

func desktopAskFixture(t *testing.T, home, threadID string, remote Remote, thread ThreadInfo, ownerErr error, unavailable bool) (*Driver, *QuestionCard, *desktopAskFakeTail, Source) {
	t.Helper()
	oldWithoutGone := WithoutGoneRollout
	WithoutGoneRollout = func(src Source, _ *CodexListPass) Source { return src }
	t.Cleanup(func() { WithoutGoneRollout = oldWithoutGone })
	src := NewSource(home, threadID, "")
	created := time.Unix(1700000000, 0)
	card := NewQuestionCard(src, "cxq_test", created, false, "call_a1", created, []Question{
		NewQuestion(0, "Which color should the banner be?"),
	})
	tail := &desktopAskFakeTail{
		open:     []CodexAsk{NewCodexAsk("call_a1", created)},
		readable: true,
	}
	h := &desktopAskFakeHost{
		queueFakeHost: queueFakeHost{
			remote: remote,
			thread: thread,
			row: proto.Session{
				SessionID:    threadID,
				Capabilities: &proto.SessionCapabilities{Send: true, AnswerQuestions: true},
			},
			rowOK: true,
		},
		ownerErr:    ownerErr,
		unavailable: unavailable,
		cards:       []QuestionCard{*card},
	}
	d := NewDriver(NewDeps(h, &sync.Mutex{}, home, nil, nil, nil, &desktopAskFakeCardStore{tail: tail}, nil, nil))
	return d, card, tail, src
}

func TestCodexDesktopUnavailablePreflightRetriesWhenQueued(t *testing.T) {
	home := t.TempDir()
	threadID := newUUID()
	d, card, _, _ := desktopAskFixture(t, home, threadID, nil, ThreadInfo{}, ErrNoOwner, true)
	answer := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}

	err := d.CodexReplyDesktop(context.Background(), threadID, card, answer, true, true)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodexAnswerBusy {
		t.Fatalf("queued preflight unavailability = %v, want CodexAnswerBusy", err)
	}
	errLegacy := d.CodexReplyDesktop(context.Background(), threadID, card, answer, false, false)
	if !errors.As(errLegacy, &re) || re.Code != "codex_read_only" {
		t.Fatalf("legacy preflight unavailability = %v, want codex_read_only", errLegacy)
	}
}

func TestCodexDesktopQuestionWaitsBehindHeldMessage(t *testing.T) {
	isolateCodexBus(t)
	oldEligible, oldAvail, oldHistory := ChatEligible, CodexDesktopQueueCLI, CodexHistoryLastTurn
	ChatEligible = func(Source) bool { return true }
	CodexDesktopQueueCLI = func(string) string { return "/fake/codex" }
	CodexHistoryLastTurn = func(context.Context, Source) (string, string, bool) { return "turn-0", "completed", true }
	t.Cleanup(func() {
		ChatEligible, CodexDesktopQueueCLI, CodexHistoryLastTurn = oldEligible, oldAvail, oldHistory
	})

	home := t.TempDir()
	threadID := newUUID()
	d, card, _, src := desktopAskFixture(t, home, threadID, nil, ThreadInfo{}, ErrNoOwner, false)
	thread := DesktopQueue.ThreadFor(src)
	thread.SeedHeld([]Message{NewMessage("", "held", nil, "", "")}, true)
	defer thread.SeedHeld(nil, false)

	r := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}
	err := d.CodexReplyDesktop(context.Background(), threadID, card, r, true, true)
	checkDesktopAnswerWait(t, err, "delivery_busy")
	if len(thread.Held()) != 1 {
		t.Fatal("answer bypassed or changed the held message")
	}
}

func TestCodexDesktopQuestionWaitsForOwnerWithoutTurnID(t *testing.T) {
	oldHistory := CodexHistoryLastTurn
	CodexHistoryLastTurn = func(context.Context, Source) (string, string, bool) { return "turn-0", "completed", true }
	t.Cleanup(func() { CodexHistoryLastTurn = oldHistory })

	home := t.TempDir()
	threadID := newUUID()
	remote := &queueFakeRemote{
		responses: map[string]func(map[string]any) (any, error){},
	}
	ownerThread := NewThreadInfo(threadID, "", proto.StatusWorking, "", "", false)
	remote.threadView = &ownerThread
	d, card, _, _ := desktopAskFixture(t, home, threadID, remote, ownerThread, nil, false)

	r := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}
	err := d.CodexReplyDesktop(context.Background(), threadID, card, r, true, true)
	checkDesktopAnswerWait(t, err, "working")
	if remote.count("turn/steer") != 0 || remote.count("turn/start") != 0 || remote.count("thread/queue/add") != 0 {
		t.Fatal("submitted an answer without a pinned turn")
	}
}

func TestCodexDesktopWorkingQuestionSteersOnlyOwningTurn(t *testing.T) {
	oldHistory, oldPoll, oldConfirm := CodexHistoryLastTurn, codexPoll, codexConfirm
	CodexHistoryLastTurn = func(context.Context, Source) (string, string, bool) { return "turn-a", "inProgress", true }
	codexPoll, codexConfirm = time.Millisecond, 5*time.Second
	t.Cleanup(func() {
		CodexHistoryLastTurn, codexPoll, codexConfirm = oldHistory, oldPoll, oldConfirm
	})

	home := t.TempDir()
	threadID := newUUID()
	remote := &queueFakeRemote{
		responses: map[string]func(map[string]any) (any, error){},
	}
	ownerThread := NewThreadInfo(threadID, "", proto.StatusWorking, "turn-a", "", false)
	remote.threadView = &ownerThread
	d, card, tail, _ := desktopAskFixture(t, home, threadID, remote, ownerThread, nil, false)
	remote.responses["turn/steer"] = func(params map[string]any) (any, error) {
		tail.markSeen()
		return map[string]any{"turnId": "turn-a"}, nil
	}

	r := proto.Resolution{Answers: map[string]string{"Which color should the banner be?": "Blue"}}
	if err := d.CodexReplyDesktop(context.Background(), threadID, card, r, true, true); err != nil {
		t.Fatal(err)
	}
	remote.mu.Lock()
	var steers []map[string]any
	for _, c := range remote.calls {
		if c.method == "turn/steer" {
			steers = append(steers, c.params)
		}
	}
	remote.mu.Unlock()
	if len(steers) != 1 || steers[0]["expectedTurnId"] != "turn-a" || steers[0]["threadId"] != threadID ||
		remote.count("turn/start") != 0 || remote.count("thread/queue/add") != 0 {
		t.Fatalf("wrong desktop delivery: %v", steers)
	}
}
