package agy

// Migrated from server/internal/node/agyinput_test.go (#41307 / #33387, W13-4D).

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/procinfo"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

const (
	inputOrchAgent    = "agy"
	inputOrchTestPane = "w1:p1"
	inputOrchTestRow  = "herdr:" + inputOrchTestPane
	inputOrchTestID   = "11111111-2222-4333-8444-555555555555"
)

var inputOrchUUIDRe = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// The output of a sign-in that waits for the code it asks for, as agy's pseudo-terminal writes it: CRLF line ends,
// the prompt last with no newline after it.
const inputOrchTestSignIn = "\r\nTo sign in, visit this URL in any browser:\r\n\r\n  https://auth.example.com/authorize?client=demo\r\n\r\n" +
	"After approving, the page shows a code.\r\nEnter the authorization code: "

// What npx prints in a terminal when the package it runs is not installed, then waits for a y.
const inputOrchTestNpx = "\r\nNeed to install the following packages:\r\nexample-tool@1.2.3\r\nOk to proceed? (y) "

type inputOrchSyncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *inputOrchSyncBuf) printf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fmt.Fprintf(&b.buf, format+"\n", args...)
}

func (b *inputOrchSyncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type inputOrchFixture struct {
	root             string
	cwd              string
	brain            string // <agy data>/brain/<conversation>/.system_generated
	log              string
	transcript       string
	store            InputStore
	logs             inputOrchSyncBuf
	mu               sync.Mutex
	dismissedMap     map[string]bool
	panePIDs         []int
	children         map[int][]int
	procEnv          func(int) map[string]string
	companionDriving bool
}

func newInputOrchFixture(t *testing.T, out string) *inputOrchFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("agy's environment is not read on Windows")
	}
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	step, _ := json.Marshal(map[string]any{"step_index": 1, "source": "MODEL", "type": "GENERIC", "status": "RUNNING",
		"content": "Tool is running as a background task with task id: " + inputOrchTestID + "/task-7\nTask Description: example-cli login\n" +
			"Task logs are available at: file:///tmp/task-7.log\nLog output:\n"})
	transcript := filepath.Join(root, "brain", inputOrchTestID, agytranscript.TranscriptPath)
	inputOrchWrite(t, transcript, `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"sign in"}`+"\n"+string(step)+"\n")
	brain := filepath.Join(root, "brain", inputOrchTestID, ".system_generated")
	for _, d := range []string{"tasks", "messages"} {
		if err := os.MkdirAll(filepath.Join(brain, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	logPath := filepath.Join(brain, "tasks", "task-7.log")
	inputOrchWrite(t, logPath, out)
	fx := &inputOrchFixture{
		root:         root,
		cwd:          cwd,
		brain:        brain,
		log:          logPath,
		transcript:   transcript,
		dismissedMap: map[string]bool{},
		// The pane's agy is this test's own process: started before any of its task logs.
		panePIDs: []int{os.Getpid()},
		children: map[int][]int{},
	}
	fx.setEnv("127.0.0.1:9", "csrf-fixture-token")
	return fx
}

func inputOrchWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func inputOrchAppend(t *testing.T, path, more string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(more); err != nil {
		t.Fatal(err)
	}
}

func (fx *inputOrchFixture) setEnv(addr, token string) {
	fx.setProcEnv(func(int) map[string]string {
		return map[string]string{agyinput.LSAddressEnv: addr, agyinput.LSTokenEnv: token}
	})
}

func (fx *inputOrchFixture) setProcEnv(fn func(int) map[string]string) {
	fx.mu.Lock()
	fx.procEnv = fn
	fx.mu.Unlock()
}

func (fx *inputOrchFixture) setUnreadableCommand() {
	self := os.Getpid()
	child := self + 100000
	fx.mu.Lock()
	fx.children = map[int][]int{self: {child}}
	fx.procEnv = func(p int) map[string]string {
		if p == child {
			return nil
		}
		return map[string]string{}
	}
	fx.mu.Unlock()
}

func (fx *inputOrchFixture) deps() InputOrchDeps {
	row := InputOrchAgent{ID: inputOrchTestRow, Agent: inputOrchAgent, Pane: inputOrchTestPane, Cwd: fx.cwd, Status: proto.StatusWorking}
	return InputOrchDeps{
		AgentName:        inputOrchAgent,
		NotDeliveredCode: "not_delivered",
		AgentRows:        func() []InputOrchAgent { return []InputOrchAgent{row} },
		Agent: func(id string) (InputOrchAgent, bool) {
			if id == inputOrchTestRow {
				return row, true
			}
			return InputOrchAgent{}, false
		},
		Conversation: func(id, pane string) string {
			if id == inputOrchTestRow && pane == inputOrchTestPane {
				return inputOrchTestID
			}
			return ""
		},
		ValidConversation: inputOrchUUIDRe.MatchString,
		RootFor:           func(string) string { return fx.root },
		Store:             &fx.store,
		PaneProcesses: func(context.Context, string) ([]int, error) {
			fx.mu.Lock()
			defer fx.mu.Unlock()
			return append([]int(nil), fx.panePIDs...), nil
		},
		ProcessChildren: func(context.Context) (map[int][]int, error) {
			fx.mu.Lock()
			defer fx.mu.Unlock()
			out := make(map[int][]int, len(fx.children))
			for k, v := range fx.children {
				out[k] = append([]int(nil), v...)
			}
			return out, nil
		},
		ProcEnv: func(pid int) map[string]string {
			fx.mu.Lock()
			fn := fx.procEnv
			fx.mu.Unlock()
			return fn(pid)
		},
		ProcessStartTime: procinfo.StartTime,
		Tasks: func(root, conversation string, now time.Time) BackgroundTasks {
			raw, err := os.ReadFile(filepath.Join(root, "brain", conversation, agytranscript.TranscriptPath))
			if err != nil {
				return BackgroundTasks{}
			}
			steps, _ := agytranscript.ParseSteps(raw, conversation)
			return BackgroundAt(steps, conversation, root, nil, now)
		},
		PaneTitle: func(*proto.Session, string) {},
		CompanionDriving: func(string) bool {
			fx.mu.Lock()
			defer fx.mu.Unlock()
			return fx.companionDriving
		},
		Dismiss: func(_, id string) {
			fx.mu.Lock()
			fx.dismissedMap[id] = true
			fx.mu.Unlock()
		},
		Logf: fx.logs.printf,
		Refusal: func(code, message string, data json.RawMessage) error {
			return &rpc.Error{Code: code, Message: message, Data: data}
		},
		Unconfirmed: func(message string) error {
			data, _ := json.Marshal(map[string]any{"delivered": "unknown"})
			return &rpc.Error{Code: agyinput.CodeUnconfirmed, Message: message, Data: data}
		},
	}
}

// waiting is what the pane's conversation has stopped at, read at now (quiet: as the card list reads it).
func (fx *inputOrchFixture) waiting(t *testing.T, now time.Time, quiet bool) []inputorchWaitingTask {
	t.Helper()
	d := fx.deps()
	panes := inputorchPanes(d)
	if len(panes) != 1 || panes[0].ID != inputOrchTestRow || panes[0].Conversation != inputOrchTestID {
		t.Fatalf("agy panes: %+v", panes)
	}
	return inputorchWaiting(d, context.Background(), panes[0], now, quiet)
}

// card is the one card the pane lists once its prompt has been quiet (and not before).
func (fx *inputOrchFixture) card(t *testing.T) proto.Interaction {
	t.Helper()
	fx.waiting(t, time.Now(), true) // first sight: not quiet yet
	if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 0 {
		t.Fatalf("a prompt not yet quiet was asked: %+v", cards)
	}
	cards := fx.cards(t)
	if len(cards) != 1 {
		t.Fatalf("cards: %+v", cards)
	}
	return cards[0]
}

// cards are the cards the pane lists once every log has been quiet as it looks now, its processes read afresh.
func (fx *inputOrchFixture) cards(t *testing.T) []proto.Interaction {
	t.Helper()
	fx.store.mu.Lock()
	clear(fx.store.scans)
	fx.store.mu.Unlock()
	fx.waiting(t, time.Now(), true) // a log that changed is seen as it looks now
	fx.store.mu.Lock()
	for k, l := range fx.store.logs {
		l.since = l.since.Add(-agyinput.Quiet)
		fx.store.logs[k] = l
	}
	fx.store.mu.Unlock()
	return InputOrchCards(fx.deps(), context.Background())
}

// step appends one step to the conversation's transcript.
func (fx *inputOrchFixture) step(t *testing.T, step map[string]any) {
	t.Helper()
	b, _ := json.Marshal(step)
	inputOrchAppend(t, fx.transcript, string(b)+"\n")
}

// logTime is when the task's log was last written.
func (fx *inputOrchFixture) logTime(t *testing.T) time.Time {
	t.Helper()
	info, err := os.Stat(fx.log)
	if err != nil {
		t.Fatal(err)
	}
	return info.ModTime()
}

func (fx *inputOrchFixture) message(t *testing.T, name string, m map[string]any) {
	t.Helper()
	b, _ := json.Marshal(m)
	inputOrchWrite(t, filepath.Join(fx.brain, "messages", name), string(b))
}

// expireScans makes the card list read the pane's processes again.
func (fx *inputOrchFixture) expireScans() {
	fx.store.mu.Lock()
	defer fx.store.mu.Unlock()
	for k, sc := range fx.store.scans {
		sc.SetAt(sc.At().Add(-agyinput.ScanKeep))
		fx.store.scans[k] = sc
	}
}

func (fx *inputOrchFixture) answer(ix proto.Interaction, r proto.Resolution) error {
	return InputOrchAnswer(fx.deps(), context.Background(), ix.SessionID, ix.ID, r)
}

func (fx *inputOrchFixture) dismissed(id string) bool {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	return fx.dismissedMap[id]
}

// logsKeep fails when the node's log holds any of secrets.
func (fx *inputOrchFixture) logsKeep(t *testing.T, secrets ...string) {
	t.Helper()
	logs := fx.logs.String()
	for _, s := range secrets {
		if strings.Contains(logs, s) {
			t.Fatalf("the node's log holds %q: %s", s, logs)
		}
	}
}

// inputOrchLSRecorder is an agy language server: it records each SendAgentMessage and answers status.
type inputOrchLSRecorder struct {
	mu       sync.Mutex
	requests []inputOrchLSRequest
	status   int
}

type inputOrchLSRequest struct {
	path, token, legacyToken, protocol string
	body                               map[string]string
}

func (r *inputOrchLSRecorder) serve(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]string
		_ = json.NewDecoder(req.Body).Decode(&body)
		r.mu.Lock()
		r.requests = append(r.requests, inputOrchLSRequest{path: req.URL.Path, token: req.Header.Get("X-Codeium-Csrf-Token"),
			legacyToken: req.Header.Get("X-Antigravity-Csrf-Token"), protocol: req.Header.Get("Connect-Protocol-Version"), body: body})
		status := r.status
		r.mu.Unlock()
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = io.WriteString(w, "{}")
		} else { // an error that repeats what it was sent: the node must not pass that on
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "not_found", "message": "no such recipient " + body["content"]})
		}
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func (r *inputOrchLSRecorder) sent() []inputOrchLSRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]inputOrchLSRequest(nil), r.requests...)
}

// A task stopped at a prompt for agyinput.Quiet is one card: the reserved tool, the prompt as the one secret, required
// field's label, the command and the lines before the prompt (blank ones left out), the agy pane's row as its session.
func TestAgyTaskAtAPromptIsACard(t *testing.T) {
	fx := newInputOrchFixture(t, inputOrchTestSignIn)
	now := time.Now()
	if got := fx.waiting(t, now, true); len(got) != 0 {
		t.Fatalf("asked at first sight: %+v", got)
	}
	if got := fx.waiting(t, now.Add(agyinput.Quiet/2), true); len(got) != 0 {
		t.Fatalf("asked before the prompt was quiet: %+v", got)
	}
	got := fx.waiting(t, now.Add(agyinput.Quiet), true)
	if len(got) != 1 || got[0].Task != "task-7" || got[0].Prompt != "Enter the authorization code:" || !got[0].Secret ||
		!strings.Contains(got[0].Output, "https://auth.example.com/authorize?client=demo") || strings.Contains(got[0].Output, "\r") {
		t.Fatalf("waiting: %+v", got)
	}
	// the command's blank lines are left out: the card has little room
	if want := "To sign in, visit this URL in any browser:\n  https://auth.example.com/authorize?client=demo\n" +
		"After approving, the page shows a code."; got[0].Output != want {
		t.Fatalf("output %q, want %q", got[0].Output, want)
	}
	ix := fx.card(t)
	if !proto.IsCommandInputCard(ix) || ix.SessionID != inputOrchTestRow || ix.Agent != inputOrchAgent || ix.ID != agyinput.CommandID(got[0].Conversation, got[0].Task, got[0].Size) {
		t.Fatalf("card: %+v", ix)
	}
	if f := ix.Fields[0]; f.Label != "Enter the authorization code:" || !f.Secret || f.Optional {
		t.Fatalf("field: %+v", f)
	}
	var in proto.CommandInput
	if err := json.Unmarshal(ix.ToolInput, &in); err != nil || in.Command != "example-cli login" || in.Task != "task-7" ||
		in.Prompt != "Enter the authorization code:" || !in.Masked || !strings.HasPrefix(in.Output, "To sign in") {
		t.Fatalf("tool_input %s: %+v (%v)", ix.ToolInput, in, err)
	}
	if again := InputOrchCards(fx.deps(), context.Background()); len(again) != 1 || !again[0].CreatedAt.Equal(ix.CreatedAt) {
		t.Fatalf("listed again as another card: %+v", again)
	}
}

// Output that is not at a prompt asks nothing: a last line with a newline after it, progress, an empty log.
func TestAgyTaskNotAtAPromptIsNoCard(t *testing.T) {
	for name, out := range map[string]string{
		"newline after the prompt": inputOrchTestSignIn + "test-code\r\n",
		"pytest teardown":          "tests/test_a.py::test_one PASSED [ 12%]\r\ntests/test_a.py::test_two PASSED \x1b[32m [ 25%]\x1b[0m", // #39026
		"pytest finished":          "collected 8 items\r\n\r\ntests/test_a.py ........               [100%]",
	} {
		t.Run(name, func(t *testing.T) {
			fx := newInputOrchFixture(t, out)
			now := time.Now()
			fx.waiting(t, now, true)
			if got := fx.waiting(t, now.Add(agyinput.Quiet), true); len(got) != 0 {
				t.Fatalf("asked: %+v", got)
			}
		})
	}
}

// A task that ended (its end message), one an agy restart stopped (a notice after its last output) and one an earlier
// agy left behind (its log older than the pane's agy) wait for nothing.
func TestAgyTaskThatIsNotRunningIsNoCard(t *testing.T) {
	t.Run("ended", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		fx.message(t, "a1.json", map[string]any{"id": "a1", "recipient": inputOrchTestID, "sender": inputOrchTestID + "/task-7",
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano), "content": "Task id \"" + inputOrchTestID + "/task-7\" finished with result:\nCommand exited with code 1."})
		if got := fx.waiting(t, time.Now(), false); len(got) != 0 {
			t.Fatalf("an ended task asked: %+v", got)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		fx.message(t, "c1.json", map[string]any{"id": "c1", "recipient": inputOrchTestID, "sender": inputOrchTestID + "/task-7",
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"content":   "Task id \"" + inputOrchTestID + "/task-7\" was canceled with result:\nTool execution was canceled\n"})
		if got := fx.waiting(t, time.Now(), false); len(got) != 0 {
			t.Fatalf("a canceled task asked: %+v", got)
		}
		if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 0 {
			t.Fatalf("a canceled task produced cards: %+v", cards)
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		fx.message(t, "c2.json", map[string]any{"id": "c2", "recipient": inputOrchTestID, "sender": inputOrchTestID + "/task-7",
			"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
			"content":   "Task id \"" + inputOrchTestID + "/task-7\" was cancelled with result:\nTool execution was cancelled\n"})
		if got := fx.waiting(t, time.Now(), false); len(got) != 0 {
			t.Fatalf("a cancelled task asked: %+v", got)
		}
	})
	t.Run("restarted", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		fx.message(t, "r1.json", map[string]any{"id": "r1", "recipient": inputOrchTestID, "sender": "system",
			"timestamp": time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano),
			"content":   "[Notice] All your subagents and background tasks have been stopped due to server restart."})
		if got := fx.waiting(t, time.Now(), false); len(got) != 0 {
			t.Fatalf("a task a restart stopped asked: %+v", got)
		}
	})
	t.Run("left by an earlier agy", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		started, ok := procinfo.StartTime(os.Getpid())
		if !ok {
			t.Skip("this system does not tell when a process started")
		}
		old := started.Add(-time.Minute)
		if err := os.Chtimes(fx.log, old, old); err != nil {
			t.Fatal(err)
		}
		if got := fx.waiting(t, time.Now(), false); len(got) != 0 {
			t.Fatalf("a task from before the pane's agy asked: %+v", got)
		}
	})
}

// A task asking npx's question is a card until it waits for nothing any more, whatever says so: an end message of any
// kind, its end or kill in the transcript, agy typing into it itself after its prompt.
func TestAgyTaskThatEndedIsNoCard(t *testing.T) {
	end := func(how string) func(*testing.T, *inputOrchFixture) {
		return func(t *testing.T, fx *inputOrchFixture) {
			fx.message(t, how+".json", map[string]any{"id": how, "recipient": inputOrchTestID, "sender": inputOrchTestID + "/task-7",
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"content":   "Task id \"" + inputOrchTestID + "/task-7\" " + how + " with result:\nCommand exited with code 1."})
		}
	}
	for name, over := range map[string]func(*testing.T, *inputOrchFixture){
		"failed message":  end("failed"),
		"killed message":  end("was killed"),
		"stopped message": end("was stopped"),
		"ended in the transcript": func(t *testing.T, fx *inputOrchFixture) {
			fx.step(t, map[string]any{"step_index": 2, "type": "SYSTEM_MESSAGE", "created_at": time.Now().UTC().Format(time.RFC3339Nano),
				"content": "<SYSTEM_MESSAGE>\n[Message] timestamp=" + time.Now().UTC().Format(time.RFC3339Nano) + " sender=" + inputOrchTestID +
					"/task-7 priority=MESSAGE_PRIORITY_HIGH content=Task id \"" + inputOrchTestID + "/task-7\" was canceled with result:\nTool execution was canceled\n</SYSTEM_MESSAGE>"})
		},
		"killed in the transcript": func(t *testing.T, fx *inputOrchFixture) {
			fx.step(t, map[string]any{"step_index": 2, "type": "PLANNER_RESPONSE", "created_at": time.Now().UTC().Format(time.RFC3339Nano),
				"tool_calls": []any{map[string]any{"name": "manage_task", "args": map[string]any{"Action": "kill", "TaskId": "task-7"}}}})
		},
		"answered by agy": func(t *testing.T, fx *inputOrchFixture) {
			fx.step(t, map[string]any{"step_index": 2, "type": "PLANNER_RESPONSE", "created_at": fx.logTime(t).UTC().Format(time.RFC3339Nano),
				"tool_calls": []any{map[string]any{"name": "manage_task", "args": map[string]any{"Action": `"send_input"`, "TaskId": `"` + inputOrchTestID + `/task-7"`}}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newInputOrchFixture(t, inputOrchTestNpx)
			ix := fx.card(t)
			var in proto.CommandInput
			if err := json.Unmarshal(ix.ToolInput, &in); err != nil || in.Prompt != "Ok to proceed? (y)" || in.Output != "Need to install the following packages:\nexample-tool@1.2.3" {
				t.Fatalf("card %s (%v)", ix.ToolInput, err)
			}
			over(t, fx)
			if cards := fx.cards(t); len(cards) != 0 {
				t.Fatalf("a task that waits for nothing is still a card: %+v", cards)
			}
		})
	}
}

// agy typed into the task, and the command asked again: the new prompt is a card.
func TestAgyTaskAsksAgainAfterAgyAnswered(t *testing.T) {
	fx := newInputOrchFixture(t, inputOrchTestNpx)
	first := fx.card(t)
	answered := fx.logTime(t)
	fx.step(t, map[string]any{"step_index": 2, "type": "PLANNER_RESPONSE", "created_at": answered.UTC().Format(time.RFC3339Nano),
		"tool_calls": []any{map[string]any{"name": "manage_task", "args": map[string]any{"Action": "send_input", "TaskId": "task-7"}}}})
	if cards := fx.cards(t); len(cards) != 0 {
		t.Fatalf("a prompt agy answered is still a card: %+v", cards)
	}
	inputOrchAppend(t, fx.log, "y\r\nOverwrite the existing config? (y/N) ")
	later := answered.Add(2 * time.Second)
	if err := os.Chtimes(fx.log, later, later); err != nil {
		t.Fatal(err)
	}
	cards := fx.cards(t)
	if len(cards) != 1 || cards[0].ID == first.ID || !strings.Contains(string(cards[0].ToolInput), "Overwrite the existing config? (y/N)") {
		t.Fatalf("the next prompt: %+v", cards)
	}
}

// A task whose command no longer runs (no process under the pane's agy names its language server, and every process
// there could be read) is no card, with no word from agy; it stays none when another command starts. A process that
// cannot be read keeps the card: the command may be that one.
func TestAgyTaskWhoseCommandIsGoneIsNoCard(t *testing.T) {
	t.Run("gone", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestNpx)
		fx.card(t)
		fx.setProcEnv(func(int) map[string]string { return map[string]string{} })
		fx.expireScans()
		if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 0 {
			t.Fatalf("a command that no longer runs is still a card: %+v", cards)
		}
		fx.setEnv("127.0.0.1:9", "csrf-fixture-token") // another command of agy's
		fx.expireScans()
		if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 0 {
			t.Fatalf("the card came back: %+v", cards)
		}
	})
	t.Run("unreadable", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestNpx)
		ix := fx.card(t)
		fx.setUnreadableCommand()
		fx.expireScans()
		if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 1 || cards[0].ID != ix.ID {
			t.Fatalf("a command that may run lost its card: %+v", cards)
		}
	})
	t.Run("the pane's own process unreadable", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestNpx)
		fx.card(t)
		self := os.Getpid()
		fx.setProcEnv(func(p int) map[string]string {
			if p == self { // agy itself, or the shell it was started from: never one of its commands
				return nil
			}
			return map[string]string{}
		})
		fx.expireScans()
		if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 0 {
			t.Fatalf("a command that no longer runs is still a card: %+v", cards)
		}
	})
	t.Run("kept reading", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestNpx)
		ix := fx.card(t)
		fx.setProcEnv(func(int) map[string]string { return map[string]string{} })
		// within agyinput.ScanKeep the last reading stands: the card goes at the next one
		if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 1 || cards[0].ID != ix.ID {
			t.Fatalf("cards: %+v", cards)
		}
	})
}

// An answer to a command that waits for nothing any more types nothing and ends its card (command_input_gone): the
// command's process is gone, or agy says the task ended. One whose processes cannot be read is unreachable as before,
// and its card stays.
func TestAgyInputAnswerToACommandThatIsGone(t *testing.T) {
	yes := true
	line := proto.Resolution{Allow: &yes, Values: map[string]string{proto.CommandInputField: "y"}}
	for name, gone := range map[string]func(*testing.T, *inputOrchFixture){
		"no command runs": func(t *testing.T, fx *inputOrchFixture) {
			fx.setProcEnv(func(int) map[string]string { return map[string]string{} })
		},
		"ended in the transcript": func(t *testing.T, fx *inputOrchFixture) {
			fx.step(t, map[string]any{"step_index": 2, "type": "SYSTEM_MESSAGE", "created_at": time.Now().UTC().Format(time.RFC3339Nano),
				"content": "Task id \"" + inputOrchTestID + "/task-7\" finished with result: Command exited with code 1."})
		},
		"canceled message": func(t *testing.T, fx *inputOrchFixture) {
			fx.message(t, "c1.json", map[string]any{"id": "c1", "recipient": inputOrchTestID, "sender": inputOrchTestID + "/task-7",
				"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
				"content":   "Task id \"" + inputOrchTestID + "/task-7\" was canceled with result:\nTool execution was canceled\n"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newInputOrchFixture(t, inputOrchTestNpx)
			var ls inputOrchLSRecorder
			fx.setEnv(ls.serve(t), "csrf-test-token")
			ix := fx.card(t)
			gone(t, fx)
			var re *rpc.Error
			if err := fx.answer(ix, line); !errors.As(err, &re) || re.Code != agyinput.CodeGone {
				t.Fatalf("err %v", err)
			}
			if len(ls.sent()) != 0 || !fx.dismissed(ix.ID) {
				t.Fatalf("sent %+v, dismissed %v", ls.sent(), fx.dismissed(ix.ID))
			}
			if cards := InputOrchCards(fx.deps(), context.Background()); len(cards) != 0 {
				t.Fatalf("listed again: %+v", cards)
			}
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestNpx)
		ix := fx.card(t)
		fx.setUnreadableCommand()
		var re *rpc.Error
		if err := fx.answer(ix, line); !errors.As(err, &re) || re.Code != agyinput.CodeUnreachable {
			t.Fatalf("err %v", err)
		}
		if fx.dismissed(ix.ID) {
			t.Fatal("the card of a command that may run went")
		}
	})
}

// A line goes into the task the way agy's own send_input sends it: one message to the task from the conversation,
// the line and a newline, with the CSRF token agy gave its commands; then the same prompt is not asked again.
func TestAgyInputAnswerTypesTheLineIntoTheTask(t *testing.T) {
	fx := newInputOrchFixture(t, inputOrchTestSignIn)
	var ls inputOrchLSRecorder
	fx.setEnv(ls.serve(t), "csrf-test-token")
	ix := fx.card(t)
	yes := true
	if err := fx.answer(ix, proto.Resolution{Allow: &yes, Values: map[string]string{proto.CommandInputField: "test-code-123"}}); err != nil {
		t.Fatal(err)
	}
	sent := ls.sent()
	if len(sent) != 1 {
		t.Fatalf("requests: %+v", sent)
	}
	r := sent[0]
	if r.path != agyinput.LSMethod || r.token != "csrf-test-token" || r.legacyToken != "csrf-test-token" || r.protocol != "1" ||
		r.body["recipient"] != inputOrchTestID+"/task-7" || r.body["senderId"] != inputOrchTestID || r.body["content"] != "test-code-123\n" {
		t.Fatalf("request: %+v", r)
	}
	if !fx.dismissed(ix.ID) {
		t.Fatal("the prompt just answered would be asked again")
	}
	fx.logsKeep(t, "test-code-123", "csrf-test-token")
}

// Not now and a hand-back type nothing, and the same prompt is not asked again.
func TestAgyInputNotNowTypesNothing(t *testing.T) {
	fx := newInputOrchFixture(t, inputOrchTestSignIn)
	var ls inputOrchLSRecorder
	fx.setEnv(ls.serve(t), "csrf-test-token")
	ix := fx.card(t)
	no := false
	if err := fx.answer(ix, proto.Resolution{Allow: &no}); err != nil {
		t.Fatal(err)
	}
	if len(ls.sent()) != 0 || !fx.dismissed(ix.ID) {
		t.Fatalf("Not now: sent %+v, dismissed %v", ls.sent(), fx.dismissed(ix.ID))
	}
}

// A line goes only into the prompt the card was made from: output after it (the task moved on) types nothing; nor does
// a line with a line break, or a language server that is not on this computer.
func TestAgyInputAnswerRefusals(t *testing.T) {
	yes := true
	line := func(s string) proto.Resolution {
		return proto.Resolution{Allow: &yes, Values: map[string]string{proto.CommandInputField: s}}
	}
	t.Run("the prompt moved on", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		var ls inputOrchLSRecorder
		fx.setEnv(ls.serve(t), "csrf-test-token")
		ix := fx.card(t)
		inputOrchAppend(t, fx.log, "test-code\r\nSigned in.\r\n")
		var re *rpc.Error
		if err := fx.answer(ix, line("test-code-123")); !errors.As(err, &re) || re.Code != screen.PromptChanged {
			t.Fatalf("err %v", err)
		}
		if len(ls.sent()) != 0 {
			t.Fatalf("typed into a prompt that moved on: %+v", ls.sent())
		}
	})
	t.Run("a line break", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		var ls inputOrchLSRecorder
		fx.setEnv(ls.serve(t), "csrf-test-token")
		ix := fx.card(t)
		var re *rpc.Error
		if err := fx.answer(ix, line("test-code\nrm -rf x")); !errors.As(err, &re) || re.Code != agyinput.CodeLine {
			t.Fatalf("err %v", err)
		}
		if len(ls.sent()) != 0 || fx.dismissed(ix.ID) {
			t.Fatalf("sent %+v, dismissed %v", ls.sent(), fx.dismissed(ix.ID))
		}
	})
	t.Run("not on this computer", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		var ls inputOrchLSRecorder
		ls.serve(t)
		fx.setEnv("ls.example.com:80", "csrf-test-token")
		ix := fx.card(t)
		var re *rpc.Error
		if err := fx.answer(ix, line("test-code-123")); !errors.As(err, &re) || re.Code != agyinput.CodeUnreachable {
			t.Fatalf("err %v", err)
		}
		if len(ls.sent()) != 0 {
			t.Fatalf("sent %+v", ls.sent())
		}
	})
	t.Run("agy refuses", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		ls := inputOrchLSRecorder{status: http.StatusNotFound}
		fx.setEnv(ls.serve(t), "csrf-test-token")
		ix := fx.card(t)
		var re *rpc.Error
		err := fx.answer(ix, line("test-code-123"))
		if !errors.As(err, &re) || re.Code != agyinput.CodeRefused || !strings.Contains(re.Message, "not_found") {
			t.Fatalf("err %v", err)
		}
		if strings.Contains(re.Message, "test-code-123") || strings.Contains(re.Message, "csrf-test-token") || fx.dismissed(ix.ID) {
			t.Fatalf("the refusal repeats the line or the token, or the card went: %q", re.Message)
		}
		fx.logsKeep(t, "test-code-123", "csrf-test-token")
	})
	t.Run("no answer", func(t *testing.T) {
		fx := newInputOrchFixture(t, inputOrchTestSignIn)
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() { // takes the request, then hangs up without an answer
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				buf := make([]byte, 4096)
				_, _ = c.Read(buf)
				c.Close()
			}
		}()
		fx.setEnv(ln.Addr().String(), "csrf-test-token")
		ix := fx.card(t)
		var re *rpc.Error
		if err := fx.answer(ix, line("test-code-123")); !errors.As(err, &re) || re.Code != agyinput.CodeUnconfirmed ||
			!strings.Contains(string(re.Data), `"delivered":"unknown"`) {
			t.Fatalf("err %v (%s)", err, re.Data)
		}
		fx.logsKeep(t, "test-code-123", "csrf-test-token")
	})
}

func TestAgyInputMessagesRetriesIncompleteAndUnreadableFiles(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	var inputs InputStore

	// 1. Empty file observed before writer flushes must not be negatively cached.
	emptyPath := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(emptyPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	seen := inputs.messages(inputOrchTestID, dir, now)
	if seen.Ended["task-1"] {
		t.Fatalf("empty file unexpectedly marked task-1 ended")
	}
	endBody := `{"id":"e1","recipient":"` + inputOrchTestID + `","sender":"` + inputOrchTestID + `/task-1","content":"Task id \"` + inputOrchTestID + `/task-1\" finished with result:\nCommand exited with code 0."}`
	if err := os.WriteFile(emptyPath, []byte(endBody), 0o600); err != nil {
		t.Fatal(err)
	}
	seen = inputs.messages(inputOrchTestID, dir, now.Add(time.Second))
	if !seen.Ended["task-1"] {
		t.Fatalf("empty.json was negatively cached and never re-read after content was written")
	}

	// 2. Half-written (truncated) JSON file observed mid-write must be retried once complete.
	partialPath := filepath.Join(dir, "partial.json")
	if err := os.WriteFile(partialPath, []byte(`{"id":"r1","recipient":"`+inputOrchTestID+`","sender":"system"`), 0o600); err != nil {
		t.Fatal(err)
	}
	seen = inputs.messages(inputOrchTestID, dir, now.Add(2*time.Second))
	if !seen.Restart.IsZero() {
		t.Fatalf("partial file unexpectedly set restart = %v", seen.Restart)
	}
	restartTS := time.Date(2026, 12, 10, 11, 59, 0, 0, time.UTC)
	restartBody := `{"id":"r1","recipient":"` + inputOrchTestID + `","sender":"system","timestamp":"2026-12-10T11:59:00Z","content":"[Notice] All tasks stopped due to server restart."}`
	if err := os.WriteFile(partialPath, []byte(restartBody), 0o600); err != nil {
		t.Fatal(err)
	}
	seen = inputs.messages(inputOrchTestID, dir, now.Add(3*time.Second))
	if !seen.Restart.Equal(restartTS) {
		t.Fatalf("partial.json restart = %v, want %v (file was negatively cached)", seen.Restart, restartTS)
	}

	// 3. Temporarily unreadable file must be retried once readable again.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		unreadablePath := filepath.Join(dir, "unreadable.json")
		body := `{"id":"e2","recipient":"` + inputOrchTestID + `","sender":"` + inputOrchTestID + `/task-2","content":"Task id \"` + inputOrchTestID + `/task-2\" finished with result:\nCommand exited with code 0."}`
		if err := os.WriteFile(unreadablePath, []byte(body), 0o000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(unreadablePath, 0o600) })
		seen = inputs.messages(inputOrchTestID, dir, now.Add(4*time.Second))
		if seen.Ended["task-2"] {
			t.Fatalf("unreadable file unexpectedly read task-2")
		}
		if err := os.Chmod(unreadablePath, 0o600); err != nil {
			t.Fatal(err)
		}
		seen = inputs.messages(inputOrchTestID, dir, now.Add(5*time.Second))
		if !seen.Ended["task-2"] {
			t.Fatalf("unreadable.json was negatively cached and never re-read after becoming readable")
		}
	}

	// 4. Complete unrelated JSON file IS cached so subsequent polls do not re-read it.
	settledPath := filepath.Join(dir, "settled.json")
	if err := os.WriteFile(settledPath, []byte(`{"id":"u1","sender":"user","content":"hello"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = inputs.messages(inputOrchTestID, dir, now.Add(6*time.Second))
	inputs.mu.Lock()
	cached := inputs.convs[inputOrchTestID].read["settled.json"]
	inputs.mu.Unlock()
	if !cached {
		t.Fatalf("settled.json should be cached in read map after complete read")
	}
}
