package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// These tests run the assistant on a real database, with the messages that wait seeded there as a manager saves them.

func TestMain(m *testing.M) { os.Exit(dbtest.Main(m)) }

const refusedTurn = "The model's safeguards flagged this request."

var emptyDatabase = sync.OnceValues(func() (string, error) {
	u, err := dbtest.Template(context.Background(), os.Getenv(dbtest.Env))
	if err != nil {
		return "", err
	}
	d, err := db.Open(context.Background(), u, db.AllSets)
	if err != nil {
		return "", err
	}
	d.Close()
	parsed, err := url.Parse(u)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(parsed.Path, "/"), nil
})

// refusalHub is a node that can lose the answer to a message, or queue it and drop it, and keeps the last snapshot.
type refusalHub struct {
	*setupTestHub
	mu     sync.Mutex
	next   []string // what happens to the next messages: "lost", "dropped" or "busy"
	paused map[string]int
	away   bool // the computer is not connected
}

func (h *refusalHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method != assistantwire.DeviceAssistantSend {
		return h.setupTestHub.DeviceCall(ctx, call)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.away {
		return nil, rpc.NotSent(&rpc.Error{Code: assistant.CodeMachineOffline, Message: "offline"})
	}
	how := ""
	if len(h.next) > 0 {
		how, h.next = h.next[0], h.next[1:]
	}
	switch how {
	case "dropped":
		return json.RawMessage(`{"queued":true}`), nil
	case "busy":
		return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: "busy", Data: json.RawMessage(`{"delivered":"none"}`)}
	}
	var in struct {
		Session string `json:"session_id"`
		Once    string `json:"once_id"`
	}
	if err := json.Unmarshal(call.Params, &in); err != nil {
		return nil, err
	}
	out, err := h.setupTestHub.DeviceCall(ctx, call)
	h.setupTestHub.mu.Lock()
	if items := h.transcript[in.Session]; err == nil && len(items) > 0 {
		last := &items[len(items)-1]
		last.Seq, last.ClientMsgID, last.TS = len(items), proto.SegmentOnceIDPrefix+in.Once, h.clock.Now()
	}
	h.setupTestHub.mu.Unlock()
	if how == "lost" {
		return nil, context.DeadlineExceeded
	}
	return out, err
}

func (h *refusalHub) Snapshot(_ context.Context, snap assistant.Snapshot) (assistant.SnapshotResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.paused = map[string]int{}
	for _, v := range snap.Sessions {
		h.paused[v.SessionID] = v.UpdatesPausedCount
	}
	return assistant.SnapshotResult{}, nil
}

// refusalEnv is an assistant whose node lists the main conversation conv_main and the conversation side.
type refusalEnv struct {
	t     *testing.T
	pg    *db.DB
	hub   *refusalHub
	svc   *assistant.Service
	clock *fakeClock
}

// newRefusalEnv starts it with side's latest turn ended in turnError, and queued waiting for side.
func newRefusalEnv(t *testing.T, turnError string, queued ...map[string]any) *refusalEnv {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	template, err := emptyDatabase()
	if err != nil {
		t.Fatal(err)
	}
	u, err := dbtest.Copy(t.Context(), base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = dbtest.Return(context.Background(), base, u) })
	pg, err := db.Open(t.Context(), u, db.AllSets)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	e := &refusalEnv{t: t, pg: pg, clock: newFakeClock(time.Now().Truncate(time.Second))}
	e.hub = &refusalHub{setupTestHub: newSetupTestHub(e.clock)}
	e.hub.sessions = []proto.Session{{SessionID: "conv_main", MachineID: "server", Assistant: true, Status: proto.StatusIdle}, {}}
	e.row(proto.StatusDone, turnError)
	e.seed("assistant", map[string]any{"machine_id": "server", "main": "conv_main"})
	for i, m := range queued {
		at := e.clock.Now().Add(time.Duration(i-len(queued)) * time.Second)
		m["at"], m["queued_at"] = at, at
	}
	e.seed(relaySettingKey, map[string]any{"queue": map[string]any{"side": queued}})
	e.start()
	return e
}

func (e *refusalEnv) seed(key string, value any) {
	e.t.Helper()
	if err := e.pg.PutSetting(e.t.Context(), key, value); err != nil {
		e.t.Fatal(err)
	}
}

func (e *refusalEnv) start() { e.startWith(e.hub, e.pg) }

func (e *refusalEnv) startWith(hub assistant.Hub, store assistant.Store) {
	e.svc = assistant.New(assistant.Options{Hub: hub, Store: func() assistant.Store { return store }, RelayNow: e.clock.Now, Logf: func(string, ...any) {}})
	e.t.Cleanup(e.svc.Close)
}

func (e *refusalEnv) restart() {
	e.svc.Close()
	e.start()
}

// row has the node list side with this status and the error its latest turn ended in.
func (e *refusalEnv) row(status, turnError string) {
	e.hub.setupTestHub.mu.Lock()
	defer e.hub.setupTestHub.mu.Unlock()
	e.hub.sessions[1] = proto.Session{SessionID: "side", MachineID: "server", Assistant: true, Agent: "claude", Status: status, State: proto.StateIdle, TurnError: turnError, UpdatedAt: e.clock.Now()}
}

// rests is row, seen by the assistant, with all that follows from it done.
func (e *refusalEnv) rests(status, turnError string) {
	e.t.Helper()
	e.row(status, turnError)
	e.listed()
}

// listed has the assistant see the node's rows, with all that follows from them done.
func (e *refusalEnv) listed() {
	e.t.Helper()
	e.hub.setupTestHub.mu.Lock()
	rows := slices.Clone(e.hub.sessions)
	e.hub.setupTestHub.mu.Unlock()
	e.svc.SessionsChanged(e.t.Context(), assistant.DeviceSessions{MachineID: "server", Sessions: rows})
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for last, same := -1, 0; same < 20; <-tick.C {
		now := len(e.hub.attemptsFor("side")) + len(e.hub.attemptsFor("conv_main")) + len(e.hub.pushSnapshot())
		if same++; now != last {
			last, same = now, 0
		}
	}
}

// turns has side end n turns with turnError, ten minutes each.
func (e *refusalEnv) turns(n int, turnError string) {
	e.t.Helper()
	for range n {
		e.rests(proto.StatusWorking, "")
		e.clock.Advance(10 * time.Minute)
		e.rests(proto.StatusDone, turnError)
	}
}

// says has the main conversation send side a message.
func (e *refusalEnv) says(args string) {
	e.t.Helper()
	if res := e.svc.Tool(e.t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv_main", Name: "conversation_send", Arguments: json.RawMessage(args)}); res.IsError {
		e.t.Fatal(toolResultText(res))
	}
}

func (e *refusalEnv) resume() {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/assistant/conversations/side/relays/deliver", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	out := httptest.NewRecorder()
	if e.svc.ServeHTTP(out, req); out.Code != http.StatusOK {
		e.t.Fatalf("Resume updates: %d %s", out.Code, out.Body)
	}
	e.rests(proto.StatusDone, refusedTurn)
}

// waiting is side's queue as the database has it.
func (e *refusalEnv) waiting() []map[string]any {
	e.t.Helper()
	var doc struct {
		Queue map[string][]map[string]any `json:"queue"`
	}
	if _, err := e.pg.Setting(e.t.Context(), relaySettingKey, &doc); err != nil {
		e.t.Fatal(err)
	}
	return doc.Queue["side"]
}

var marker = regexp.MustCompile(`MSG-[A-Z0-9]+`)

// wentIn is the markers of what went into side, in order.
func (e *refusalEnv) wentIn() string {
	var out []string
	for _, a := range e.hub.attemptsFor("side") {
		out = append(out, marker.FindAllString(a.Text, -1)...)
	}
	return strings.Join(out, " ")
}

func (e *refusalEnv) notices(id string) (n int) {
	for _, p := range e.hub.pushSnapshot() {
		if p.Notification.SessionID == id {
			n++
		}
	}
	return n
}

func notice(i int) map[string]any {
	return map[string]any{"from": fmt.Sprintf("todo_%d", i), "from_title": "Task", "tool": "task_notice", "state": "done", "text": fmt.Sprintf("MSG-%d", i)}
}

func relayed(i int) map[string]any {
	return map[string]any{"from": fmt.Sprintf("conv_%d", i), "from_title": "Other", "tool": "conversation_send", "text": fmt.Sprintf("MSG-%d", i)}
}

func tenAutomatic() (out []map[string]any) {
	for i := range 10 {
		switch i % 3 {
		case 0:
			out = append(out, notice(i))
		case 1:
			out = append(out, relayed(i))
		default:
			out = append(out, map[string]any{"from": "supervise", "from_title": "Supervision", "tool": "supervise", "text": fmt.Sprintf("MSG-%d", i)})
		}
	}
	return out
}

func TestRefusedConversationTakesNoAutomaticMessage(t *testing.T) {
	e := newRefusalEnv(t, refusedTurn, tenAutomatic()...)
	for range 3 {
		e.rests(proto.StatusDone, refusedTurn)
		e.clock.Advance(time.Hour)
	}
	if got := e.wentIn(); got != "" || len(e.waiting()) != 10 {
		t.Fatalf("ten automatic messages after one refusal: %q started turns, %d wait", got, len(e.waiting()))
	}
}

// What waits stays as it is, over a restart too, with one notice to the owner. When a turn ends normally it goes in
// exactly as it does in a conversation that had no refusal.
func TestRefusalLeavesTheQueueAsItIs(t *testing.T) {
	queued := func() []map[string]any {
		urgent := relayed(3)
		urgent["priority"] = "p0"
		needs := notice(5)
		needs["state"], needs["urgent"] = "needs", true
		return []map[string]any{relayed(1), notice(2), urgent, notice(4), needs}
	}
	open := newRefusalEnv(t, "", queued()...)
	open.rests(proto.StatusDone, "")
	open.turns(8, "")

	e := newRefusalEnv(t, refusedTurn, queued()...)
	e.rests(proto.StatusDone, refusedTurn)
	before := e.waiting()
	e.restart()
	for range 3 {
		e.rests(proto.StatusDone, refusedTurn)
	}
	if after := e.waiting(); len(after) != 5 || fmt.Sprint(before) != fmt.Sprint(after) {
		t.Fatalf("what waits changed:\n%v\n%v", before, after)
	}
	if n := e.notices("side"); n != 1 || e.wentIn() != "" {
		t.Fatalf("%d notices; %q went in", n, e.wentIn())
	}
	waitUntil(t, "the apps to know how many wait", func() bool { e.hub.mu.Lock(); defer e.hub.mu.Unlock(); return e.hub.paused["side"] == 5 })
	e.turns(8, "")
	if got, want := e.wentIn(), open.wentIn(); got != want || want != "MSG-5 MSG-1 MSG-2 MSG-3 MSG-4" {
		t.Fatalf("released: %q, without a refusal %q", got, want)
	}
}

// In a conversation without a refusal, what a person said has no other place than it always had: neither before what
// waits nor before the message the owner just typed.
func TestOpenConversationKeepsItsOrder(t *testing.T) {
	quoted := relayed(9)
	quoted["quote"] = map[string]any{"conversation": "conv_main", "message_id": "m1", "text": "the owner's words"}
	approval := map[string]any{"from": "approval:ix_1", "from_title": "Approval result", "tool": "ask_answer", "text": "MSG-8",
		"approval_result_marker": prompts.ApprovalResultMarker("ix_1", "approved", "approval", "Command")}
	answer := map[string]any{"from": "todo_q", "from_title": "Question", "tool": "ask_answer", "text": "MSG-7", "owner": true}
	for want, queued := range map[string][]map[string]any{
		"MSG-1 MSG-9": {relayed(1), quoted},
		"MSG-9 MSG-1": {quoted, relayed(1)},
		"MSG-8 MSG-9": {quoted, approval},
		"MSG-7 MSG-9": {quoted, answer},
	} {
		t.Run(want, func(t *testing.T) {
			e := newRefusalEnv(t, "", queued...)
			e.svc.UserSpoke(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "side"})
			first := map[bool]string{true: "MSG-7"}[strings.HasPrefix(want, "MSG-7")] // the owner's own answer waits for no turn of theirs
			if e.rests(proto.StatusDone, ""); e.wentIn() != first {
				t.Fatalf("%q went in before the turn of the owner's message", e.wentIn())
			}
			if e.turns(4, ""); e.wentIn() != want {
				t.Fatalf("went in as %q", e.wentIn())
			}
		})
	}
}

// What a person said goes in past what waits; what nobody said waits with it.
func TestRefusalLetsPeopleThrough(t *testing.T) {
	answer := func(text, approval string) map[string]any {
		return map[string]any{"from": "todo_q", "from_title": "Question", "tool": "ask_answer", "text": text, "approval_result_marker": approval}
	}
	approval := func(status string) map[string]any {
		return answer("Command.", prompts.ApprovalResultMarker("ix_1", status, "approval", "Command"))
	}
	quoted := relayed(9)
	quoted["quote"] = map[string]any{"conversation": "conv_main", "message_id": "m1", "text": "the owner's words"}
	chosen := []prompts.AskTodoChoice{{Question: "Which one?", Choice: "The first"}}
	todo := func(a prompts.AskTodoAnswer) map[string]any {
		a.TodoID, a.When, a.Questions = "todo_q", "12-01 10:00", []string{"Which one?"}
		return answer(prompts.RenderAskTodoAnswer(a), "")
	}
	card := func(a prompts.AskLater) map[string]any {
		a.When, a.Questions = "12-01 10:00", []string{"Which one?"}
		return answer(prompts.RenderAskLater(a), "")
	}
	for name, c := range map[string]struct {
		msg    map[string]any
		passes int
	}{
		"the owner's verified quote": {quoted, 1},
		"to-do answer":               {todo(prompts.AskTodoAnswer{Choices: chosen}), 1},
		"to-do dropped by hand":      {todo(prompts.AskTodoAnswer{Dropped: true}), 1},
		"to-do taken by default":     {todo(prompts.AskTodoAnswer{Choices: chosen, Defaulted: true, Deadline: "12-02 10:00"}), 0},
		"card answer":                {card(prompts.AskLater{Answers: chosen}), 1},
		"card nobody answered":       {card(prompts.AskLater{Expired: "12-01 11:00"}), 0},
		"card a supervisor chose":    {card(prompts.AskLater{Internal: true, Answers: chosen}), 0},
		"approved":                   {approval("approved"), 1},
		"denied":                     {approval("denied"), 1},
		"expired approval":           {approval("expired"), 0},
		"cancelled approval":         {approval("cancelled"), 0},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRefusalEnv(t, refusedTurn, notice(1), relayed(2), c.msg)
			for range 2 {
				e.rests(proto.StatusDone, refusedTurn)
			}
			if n := len(e.hub.attemptsFor("side")); n != c.passes || len(e.waiting()) != 3-c.passes || e.waiting()[0]["text"] != "MSG-1" || e.waiting()[1]["text"] != "MSG-2" {
				t.Fatalf("%d went in; waiting: %v", n, e.waiting())
			}
		})
	}
	t.Run("typed", func(t *testing.T) {
		e := newRefusalEnv(t, refusedTurn, notice(1))
		if _, err := e.svc.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "side", Human: true, Params: map[string]any{"text": "Let's talk about something else."}}); err != nil {
			t.Fatal(err)
		}
	})
}

// "Resume updates" lets one turn in, however often it is clicked and although the node is busy at first. Refused again,
// the rest waits as before.
func TestResumeUpdatesLetsOneTurnIn(t *testing.T) {
	e := newRefusalEnv(t, refusedTurn, relayed(1), relayed(2), relayed(3))
	e.rests(proto.StatusDone, refusedTurn)
	e.hub.next = []string{"busy"}
	e.resume()
	e.resume()
	e.clock.Advance(10 * time.Minute)
	e.rests(proto.StatusDone, refusedTurn)
	e.turns(3, refusedTurn)
	if got := e.wentIn(); got != "MSG-1" || len(e.waiting()) != 2 || e.notices("side") != 1 {
		t.Fatalf("refused again: %q went in, %d wait, %d notices", got, len(e.waiting()), e.notices("side"))
	}
	e.resume()
	e.turns(3, "")
	if got := e.wentIn(); got != "MSG-1 MSG-2 MSG-3" || len(e.waiting()) != 0 {
		t.Fatalf("resumed and answered: %q went in, %d wait", got, len(e.waiting()))
	}
}

// The first message after the refusal is over meets a node that takes it and loses the answer, or that queues it and
// drops it. Nothing is lost or goes in twice.
func TestReleasedMessageInDoubt(t *testing.T) {
	for _, how := range []string{"lost", "dropped"} {
		t.Run(how, func(t *testing.T) {
			e := newRefusalEnv(t, refusedTurn, relayed(1), relayed(2), relayed(3))
			e.rests(proto.StatusDone, refusedTurn)
			e.hub.next = []string{how}
			e.turns(8, "")
			if got := strings.Fields(e.wentIn()); len(got) != 3 || len(slices.Compact(slices.Sorted(slices.Values(got)))) != 3 || len(e.waiting()) != 0 {
				t.Fatalf("%q are in the conversation, %d wait", got, len(e.waiting()))
			}
		})
	}
}

// With the main conversation refused, what reports to it waits there and the owner is told once.
func TestRefusedMainTellsTheOwnerOnce(t *testing.T) {
	e := newRefusalEnv(t, "")
	e.seed(relaySettingKey, map[string]any{"queue": map[string]any{"conv_main": tenAutomatic()}})
	e.restart()
	e.hub.sessions[0].Status, e.hub.sessions[0].TurnError = proto.StatusDone, refusedTurn
	for range 4 {
		e.rests(proto.StatusDone, "")
		e.clock.Advance(20 * time.Minute)
	}
	if sent, told := len(e.hub.attemptsFor("conv_main"))+len(e.hub.attemptsFor("side")), e.notices("conv_main"); sent != 0 || told != 1 {
		t.Fatalf("%d messages started turns, the owner was told %d times", sent, told)
	}
}

// The first message that arrives in a refused conversation waits like any other: it goes in before the later ones, and at
// once when the conversation is open.
func TestWaitingIsNoFailedSend(t *testing.T) {
	e := newRefusalEnv(t, refusedTurn)
	e.rests(proto.StatusDone, refusedTurn)
	for i := range 3 {
		args := json.RawMessage(fmt.Sprintf(`{"id":"side","text":"MSG-%d"}`, i))
		if res := e.svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv_main", Name: "conversation_send", Arguments: args}); res.IsError {
			t.Fatal(toolResultText(res))
		}
		e.clock.Advance(time.Second)
	}
	e.rests(proto.StatusDone, "")
	if got := e.wentIn(); !strings.HasPrefix(got, "MSG-0") {
		t.Fatalf("open again after seconds: %q went in, %d wait", got, len(e.waiting()))
	}
	e.turns(4, "")
	if got := e.wentIn(); got != "MSG-0 MSG-1 MSG-2" {
		t.Fatalf("went in as %q", got)
	}
}

// While the computer is away the manager lists a row in the conversation's place. Its turn has not ended: nothing goes
// in, the owner is not told again, and Resume updates still stands.
func TestRefusalOutlastsAComputerThatIsAway(t *testing.T) {
	e := newRefusalEnv(t, refusedTurn, relayed(1), relayed(2))
	e.rests(proto.StatusDone, refusedTurn)
	before := e.waiting()
	away := func() {
		e.hub.mu.Lock()
		e.hub.away = true
		e.hub.mu.Unlock()
		defer func() { e.hub.mu.Lock(); e.hub.away = false; e.hub.mu.Unlock() }()
		e.hub.setupTestHub.mu.Lock()
		e.hub.sessions[1] = proto.Session{SessionID: "side", MachineID: "server", Assistant: true, Status: proto.StatusOffline, LogicalPlaceholder: true}
		e.hub.setupTestHub.mu.Unlock()
		e.listed()
	}
	away()
	e.rests(proto.StatusDone, refusedTurn)
	if e.wentIn() != "" || e.notices("side") != 1 || fmt.Sprint(before) != fmt.Sprint(e.waiting()) {
		t.Fatalf("%q went in, %d notices, waiting %v", e.wentIn(), e.notices("side"), e.waiting())
	}
	e.hub.next = []string{"busy"}
	e.resume()
	away()
	e.clock.Advance(10 * time.Minute)
	e.rests(proto.StatusDone, refusedTurn)
	if got := e.wentIn(); got != "MSG-1" {
		t.Fatalf("Resume updates, then away: %q went in", got)
	}
}

// However many messages want in at the moment of "Resume updates", one goes in; the others wait.
func TestResumeUpdatesLetsOneOfManyIn(t *testing.T) {
	e := newRefusalEnv(t, refusedTurn)
	e.rests(proto.StatusDone, refusedTurn)
	for round := range 5 {
		e.resume()
		var wg sync.WaitGroup
		for i := range 4 {
			args := json.RawMessage(fmt.Sprintf(`{"id":"side","text":"MSG-%d%d"}`, round, i))
			wg.Go(func() {
				if res := e.svc.Tool(t.Context(), assistant.ToolCall{MachineID: "server", SessionID: "conv_main", Name: "conversation_send", Arguments: args}); res.IsError {
					t.Error(toolResultText(res))
				}
			})
		}
		wg.Wait()
		if n := len(e.hub.attemptsFor("side")); n != 4*round+1 {
			t.Fatalf("round %d: %d messages went in, want one more than %d", round, n, 4*round)
		}
		if e.turns(4, ""); len(e.waiting()) != 0 {
			t.Fatalf("round %d: %d wait in the open conversation", round, len(e.waiting()))
		}
		e.turns(1, refusedTurn)
	}
}

// lateRefusal is a node whose conversation side turns out refused at the n-th look at it.
type lateRefusal struct {
	*refusalHub
	e    *refusalEnv
	left atomic.Int32
}

func (h *lateRefusal) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionGet && strings.Contains(string(call.Params), "side") && h.left.Add(-1) == 0 {
		h.e.row(proto.StatusDone, refusedTurn)
	}
	return h.refusalHub.DeviceCall(ctx, call)
}

// The refusal becomes known at any moment of a send. The message that has to wait then has reserved nothing: also after
// a restart, "Resume updates" goes through, and what was kept for the conversation goes in once.
func TestWaitingMessageReservesNothing(t *testing.T) {
	stopped := 0
	for look := range 12 {
		t.Run(fmt.Sprint("look ", look+1), func(t *testing.T) {
			e := newRefusalEnv(t, "")
			e.says(`{"id":"side","text":"MSG-0","wake":false}`)
			hub := &lateRefusal{refusalHub: e.hub, e: e}
			e.svc.Close()
			e.startWith(hub, e.pg)
			hub.left.Store(int32(look + 1))
			e.says(`{"id":"side","text":"MSG-1"}`)
			if e.wentIn() != "" {
				return // the refusal was not looked at before the message went in
			}
			stopped++
			if _, sends, err := e.pg.LoadRelayLater(t.Context()); err != nil || len(sends) != 0 {
				t.Errorf("%d messages reserve what is kept, %v", len(sends), err)
			}
			e.row(proto.StatusDone, refusedTurn)
			e.restart()
			e.rests(proto.StatusDone, refusedTurn)
			e.resume()
			e.turns(4, "")
			if got := strings.Fields(e.wentIn()); len(got) != 2 || !slices.Contains(got, "MSG-0") || !slices.Contains(got, "MSG-1") {
				t.Fatalf("%q went in, %d wait", got, len(e.waiting()))
			}
		})
	}
	if stopped < 2 { // before the send, and as it is sent
		t.Fatalf("the refusal stopped the message at %d looks", stopped)
	}
}

// A message whose answer was lost keeps what it carried reserved while it waits. That does not stand in the way of
// "Resume updates".
func TestResumeUpdatesPastAReservation(t *testing.T) {
	e := newRefusalEnv(t, "")
	e.says(`{"id":"side","text":"MSG-0","wake":false}`)
	e.hub.next = []string{"lost"}
	e.says(`{"id":"side","text":"MSG-1"}`)
	e.rests(proto.StatusDone, refusedTurn)
	e.clock.Advance(10 * time.Minute)
	e.resume()
	e.turns(4, "")
	if got := strings.Fields(e.wentIn()); len(got) != 2 || len(e.waiting()) != 0 {
		t.Fatalf("%q went in, %d wait", got, len(e.waiting()))
	}
}

// slowStore times out on the next reservations.
type slowStore struct {
	*db.DB
	left atomic.Int32
}

func (s *slowStore) PutRelayLaterSend(ctx context.Context, row db.RelayLaterSendRow) error {
	if s.left.Add(-1) >= 0 {
		return context.DeadlineExceeded
	}
	return s.DB.PutRelayLaterSend(ctx, row)
}

// A send that stops before it reaches the node gives the go-ahead back, although its error alone could mean a lost
// answer. A lost answer keeps it.
func TestStoppedSendGivesResumeUpdatesBack(t *testing.T) {
	for name, c := range map[string]struct {
		slow int32
		next []string
		want int // turns started on one Resume updates
	}{
		"the store times out":          {1, nil, 1},
		"the node's answer is lost":    {0, []string{"lost"}, 1},
		"the node is busy, then takes": {0, []string{"busy"}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newRefusalEnv(t, refusedTurn, relayed(1), relayed(2))
			store := &slowStore{DB: e.pg}
			e.svc.Close()
			e.startWith(e.hub, store)
			e.rests(proto.StatusDone, refusedTurn)
			store.left.Store(c.slow)
			e.hub.next = c.next
			e.resume()
			for range 8 {
				e.clock.Advance(10 * time.Minute)
				e.rests(proto.StatusDone, refusedTurn)
			}
			if n := len(e.hub.attemptsFor("side")); n != c.want {
				t.Fatalf("%d turns started, %d wait", n, len(e.waiting()))
			}
		})
	}
}
