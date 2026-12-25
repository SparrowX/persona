//go:build windows

package planstarttest_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tailscale/go-winio"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const (
	winProcCtlEnv  = "PERSONA_WIN_TEST_PROC_CTL"
	winProcNameEnv = "PERSONA_WIN_TEST_PROC_NAME"
)

type winProcOrder struct {
	Do     string `json:"do"` // ask, start, dial_unix, dial_pipe
	Name   string `json:"name,omitempty"`
	Target string `json:"target,omitempty"`
	Line   string `json:"line,omitempty"`
}

func TestMain(m *testing.M) {
	if ctl := os.Getenv(winProcCtlEnv); ctl != "" {
		os.Exit(runWinTestProcess(ctl))
	}
	os.Exit(m.Run())
}

func runWinTestProcess(ctl string) int {
	conn, err := net.Dial("unix", ctl)
	if err != nil {
		return 1
	}
	fmt.Fprintf(conn, "%s %d\n", os.Getenv(winProcNameEnv), os.Getpid())
	in := bufio.NewScanner(conn)
	in.Buffer(nil, 1<<20)
	for in.Scan() {
		var o winProcOrder
		if json.Unmarshal(in.Bytes(), &o) != nil {
			return 1
		}
		answer := "ok"
		switch o.Do {
		case "ask":
			answer = winAskNode(o.Target, o.Line)
		case "start":
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(os.Environ(), winProcNameEnv+"="+o.Name)
			if err := cmd.Start(); err != nil {
				answer = err.Error()
			} else {
				go func() { _ = cmd.Wait() }()
			}
		case "dial_unix", "dial_pipe":
			var (
				rt  net.Conn
				err error
			)
			if o.Do == "dial_unix" {
				rt, err = net.DialTimeout("unix", o.Target, 10*time.Second)
			} else {
				timeout := 10 * time.Second
				rt, err = winio.DialPipe(o.Target, &timeout)
			}
			if err != nil {
				answer = err.Error()
				break
			}
			relay, err := net.Dial("unix", ctl)
			if err != nil {
				_ = rt.Close()
				return 1
			}
			fmt.Fprintf(relay, "%s relay\n", os.Getenv(winProcNameEnv))
			go func() { _, _ = io.Copy(rt, relay); _ = rt.Close() }()
			go func() { _, _ = io.Copy(relay, rt); _ = relay.Close() }()
		}
		b, _ := json.Marshal(answer)
		if _, err := conn.Write(append(b, '\n')); err != nil {
			return 1
		}
	}
	return 0
}

func winAskNode(sock, line string) string {
	conn, err := net.DialTimeout("unix", sock, 10*time.Second)
	if err != nil {
		return err.Error()
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, _ = conn.Write([]byte(line + "\n"))
	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return err.Error()
	}
	return reply
}

type winTestProcs struct {
	t    *testing.T
	ctl  string
	come sync.Map // name -> chan net.Conn
}

type winTestProc struct {
	procs *winTestProcs
	name  string
	pid   int
	conn  net.Conn
	in    *bufio.Reader
}

func newWinTestProcs(t *testing.T) *winTestProcs {
	t.Helper()
	ctlDir, err := os.MkdirTemp("", "pc-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(ctlDir) })
	p := &winTestProcs{t: t, ctl: filepath.Join(ctlDir, "ctl.sock")}
	ln, err := net.Listen("unix", p.ctl)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				line, err := winReadLine(conn)
				if err != nil {
					return
				}
				p.arrivals(line) <- conn
			}()
		}
	}()
	return p
}

func winReadLine(conn net.Conn) (string, error) {
	var out []byte
	for b := make([]byte, 1); ; {
		if _, err := conn.Read(b); err != nil {
			return "", err
		} else if b[0] == '\n' {
			return string(out), nil
		}
		out = append(out, b[0])
	}
}

func (p *winTestProcs) arrivals(line string) chan net.Conn {
	name, what, _ := strings.Cut(line, " ")
	if what == "relay" {
		name += " relay"
	}
	c, _ := p.come.LoadOrStore(name, make(chan net.Conn, 4))
	if what != "relay" && what != "" {
		p.come.Store(name+" pid", what)
	}
	return c.(chan net.Conn)
}

func (p *winTestProcs) wait(name string) *winTestProc {
	p.t.Helper()
	select {
	case conn := <-p.arrivals(name):
		p.t.Cleanup(func() { _ = conn.Close() })
		pid, _ := p.come.Load(name + " pid")
		n, err := strconv.Atoi(pid.(string))
		if err != nil {
			p.t.Fatal(err)
		}
		return &winTestProc{procs: p, name: name, pid: n, conn: conn, in: bufio.NewReader(conn)}
	case <-time.After(20 * time.Second):
		p.t.Fatalf("process %s never came", name)
		return nil
	}
}

func (p *winTestProcs) start(name string) *winTestProc {
	p.t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), winProcCtlEnv+"="+p.ctl, winProcNameEnv+"="+name)
	if err := cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	return p.wait(name)
}

func (p *winTestProc) order(o winProcOrder) string {
	p.procs.t.Helper()
	b, _ := json.Marshal(o)
	if _, err := p.conn.Write(append(b, '\n')); err != nil {
		p.procs.t.Fatal(err)
	}
	line, err := p.in.ReadString('\n')
	if err != nil {
		p.procs.t.Fatal(err)
	}
	var answer string
	if err := json.Unmarshal([]byte(line), &answer); err != nil {
		p.procs.t.Fatal(err)
	}
	return answer
}

func (p *winTestProc) child(name string) *winTestProc {
	p.procs.t.Helper()
	if ans := p.order(winProcOrder{Do: "start", Name: name}); ans != "ok" {
		p.procs.t.Fatal(ans)
	}
	return p.procs.wait(name)
}

type winSyncLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *winSyncLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

type winVisitorHarness struct {
	t           *testing.T
	home        string
	cwd         string
	hookSock    string
	runtimeSock string
	pipeFile    string
	peer        *rpc.Peer
	cancel      context.CancelFunc
	serveErr    chan error
	mu          sync.Mutex
	savedStates map[string]json.RawMessage
	toolCalls   []map[string]any
}

func newWinVisitorHarness(t *testing.T, initialStates map[string]json.RawMessage) *winVisitorHarness {
	t.Helper()
	home := t.TempDir()
	cwd := filepath.Join(home, "project")
	dataDir := filepath.Join(home, ".persona")
	sockDir, err := os.MkdirTemp("", "pw-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	for _, d := range []string{cwd, dataDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("PERSONA_HOME", dataDir)
	t.Setenv("ANTIGRAVITY_APP_DATA_DIR", "")

	logBuf := &winSyncLog{}
	n, err := node.New("0.15.0-test", func(_ *node.Methods, _, _ string, l *log.Logger) {
		l.SetOutput(logBuf)
	})
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}

	h := &winVisitorHarness{
		t:           t,
		home:        home,
		cwd:         cwd,
		hookSock:    filepath.Join(sockDir, "n.sock"),
		runtimeSock: filepath.Join(sockDir, "r.sock"),
		pipeFile:    filepath.Join(sockDir, "runtime.pipe"),
		serveErr:    make(chan error, 1),
		savedStates: map[string]json.RawMessage{},
	}
	for k, v := range initialStates {
		h.savedStates[k] = append(json.RawMessage(nil), v...)
	}

	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	cfg := node.LocalConfig{
		DataDir:     dataDir,
		AttachPath:  filepath.Join(sockDir, "a.sock"),
		HookPath:    h.hookSock,
		RuntimePath: h.runtimeSock,
	}
	cNode, cHub := net.Pipe()
	go func() { h.serveErr <- node.ServeStandalone(ctx, n, cfg, cNode, cNode) }()

	peer := rpc.New("hub", cHub)
	peer.OnRequest = func(_ context.Context, method string, data json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			h.mu.Lock()
			out := map[string]json.RawMessage{}
			for k, v := range h.savedStates {
				out[k] = v
			}
			h.mu.Unlock()
			return map[string]any{"sessions": out}, nil
		case "assistant.tools", "mcp.tools":
			return map[string]any{"tools": []map[string]any{
				{"name": "example_tool", "description": "Example tool"},
			}}, nil
		case "mcp.call", "assistant.tool_call":
			var call map[string]any
			_ = json.Unmarshal(data, &call)
			h.mu.Lock()
			h.toolCalls = append(h.toolCalls, call)
			h.mu.Unlock()
			return map[string]any{"content": []map[string]string{{"type": "text", "text": "ok"}}}, nil
		default:
			return map[string]any{}, nil
		}
	}
	peer.OnEvent = func(event string, raw json.RawMessage) {
		if event != "state.put" {
			return
		}
		var put struct {
			SessionID string          `json:"session_id"`
			State     json.RawMessage `json:"state"`
		}
		if json.Unmarshal(raw, &put) == nil && put.SessionID != "" {
			h.mu.Lock()
			h.savedStates[put.SessionID] = append(json.RawMessage(nil), put.State...)
			h.mu.Unlock()
		}
	}
	go func() { _ = peer.Serve(ctx, cHub) }()
	h.peer = peer

	t.Cleanup(func() {
		cancel()
		peer.Close(nil)
		select {
		case <-h.serveErr:
		case <-time.After(10 * time.Second):
		}
	})

	callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer callCancel()
	go func() {
		select {
		case err := <-h.serveErr:
			h.serveErr <- err
			callCancel()
		case <-callCtx.Done():
		}
	}()
	var info proto.NodeInfo
	if err := peer.Call(callCtx, "node.info", map[string]any{}, &info); err != nil {
		var serveErr error
		select {
		case serveErr = <-h.serveErr:
		default:
		}
		logBuf.mu.Lock()
		logs := logBuf.buf.String()
		logBuf.mu.Unlock()
		t.Fatalf("node.info: %v (serveErr=%v)\nlogs:\n%s", err, serveErr, logs)
	}
	var cfgRes map[string]any
	_ = peer.Call(callCtx, "node.configure", map[string]any{"hub_features": []string{"persona_contracts_v1"}}, &cfgRes)

	// Wait until node is serving both hook socket and runtime pipe.
	winWaitUntil(t, "node ready", func() bool {
		select {
		case err := <-h.serveErr:
			logBuf.mu.Lock()
			logs := logBuf.buf.String()
			logBuf.mu.Unlock()
			t.Fatalf("ServeStandalone exited early: %v\nlogs:\n%s", err, logs)
		default:
		}
		_, err1 := os.Stat(h.hookSock)
		b, err2 := os.ReadFile(h.pipeFile)
		return err1 == nil && err2 == nil && strings.TrimSpace(string(b)) != ""
	})
	return h
}

func (h *winVisitorHarness) call(method string, params any) (json.RawMessage, error) {
	var raw json.RawMessage
	err := h.peer.Call(h.t.Context(), method, params, &raw)
	return raw, err
}

func (h *winVisitorHarness) took() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.toolCalls
	h.toolCalls = nil
	return out
}

func (h *winVisitorHarness) runtimePipe() string {
	h.t.Helper()
	b, err := os.ReadFile(h.pipeFile)
	if err != nil {
		h.t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func (h *winVisitorHarness) connectRuntime(p *winTestProc, transport, runtime string) (*rpc.Peer, func()) {
	h.t.Helper()
	order := winProcOrder{Do: "dial_unix", Target: h.runtimeSock}
	if transport == "pipe" {
		order = winProcOrder{Do: "dial_pipe", Target: h.runtimePipe()}
	}
	if ans := p.order(order); ans != "ok" {
		h.t.Fatal(ans)
	}
	var conn net.Conn
	select {
	case conn = <-p.procs.arrivals(p.name + " relay"):
	case <-time.After(20 * time.Second):
		h.t.Fatalf("%s never dialed %s", p.name, transport)
	}
	h.t.Cleanup(func() { _ = conn.Close() })
	rt := rpc.New(runtime, conn)
	rt.OnRequest = func(_ context.Context, method string, _ json.RawMessage) (any, error) {
		if method == "session.start" {
			return map[string]any{"session": proto.Session{
				SessionID: winPiVisitor, Agent: "pi", Cwd: h.cwd, Status: proto.StatusOffline,
			}}, nil
		}
		return map[string]bool{"ok": true}, nil
	}
	go func() { _ = rt.Serve(h.t.Context(), conn) }()
	companion := runtime == "pi-files"
	hello := map[string]any{
		"runtime": runtime, "agent": "pi", "name": "Pi", "version": "1.0.0", "protocol": 1,
		"caps": map[string]bool{"assistant": true, "send": true, "start": companion, "standing_memory": true},
	}
	if companion {
		hello["launchers"] = []map[string]string{{"name": "pi-web", "agent": "pi"}}
	}
	if err := rt.Call(h.t.Context(), "runtime.hello", hello, nil); err != nil {
		h.t.Fatal(err)
	}
	return rt, func() { _ = conn.Close() }
}

func (h *winVisitorHarness) runs(rt *rpc.Peer, status string, ids ...string) {
	h.t.Helper()
	var rows []any
	now := time.Now()
	for _, id := range ids {
		rows = append(rows, map[string]any{
			"session_id": id, "cwd": h.cwd, "agent": "pi", "status": status, "updated_at": now,
		})
	}
	if err := rt.Notify("runtime.sessions", map[string]any{"sessions": rows}); err != nil {
		h.t.Fatal(err)
	}
	_ = rt.Call(h.t.Context(), "test.taken", nil, nil)
	winWaitUntil(h.t, "node lists sessions", func() bool {
		raw, err := h.call("sessions.list", map[string]any{})
		var list struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err != nil || json.Unmarshal(raw, &list) != nil {
			return false
		}
		return !slices.ContainsFunc(ids, func(id string) bool {
			return !slices.ContainsFunc(list.Sessions, func(s proto.Session) bool {
				return s.SessionID == id && s.Status == status
			})
		})
	})
}

func (h *winVisitorHarness) callTool(p *winTestProc, session string) string {
	h.t.Helper()
	h.took()
	line, _ := json.Marshal(map[string]any{
		"kind": "mcp.call", "name": "example_tool", "args": map[string]any{}, "session_id": session,
	})
	answer := p.order(winProcOrder{Do: "ask", Target: h.hookSock, Line: string(line)})
	asked := h.took()
	switch {
	case len(asked) == 0 && strings.Contains(answer, `"is_error":true`):
		return "refused"
	case len(asked) == 1:
		return fmt.Sprint(asked[0]["session_id"])
	default:
		h.t.Fatalf("%s naming %q: asked %v, answered %s", p.name, session, asked, answer)
		return ""
	}
}

func winWaitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for end := time.Now().Add(20 * time.Second); !ok(); <-tick.C {
		if time.Now().After(end) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

const (
	winPiVisitor = "01a10000-0000-7000-8000-0000000000e1"
	winPiOther   = "01a10000-0000-7000-8000-0000000000e3"
	winPiOwners  = "01a10000-0000-7000-8000-0000000000e4"
	winPiMadeUp  = "01a10000-0000-7000-8000-0000000000e5"
)

func TestWindowsVisitorAttributionOverUnixSocketAndNamedPipe(t *testing.T) {
	for _, transport := range []string{"unix", "pipe"} {
		for _, tc := range []struct {
			runtime string
			runs    []string
			wantAs  string
		}{
			{runtime: "pi-4242", runs: []string{winPiVisitor}, wantAs: winPiVisitor},
			{runtime: "pi-web", runs: []string{winPiVisitor, winPiOwners}, wantAs: "refused"},
		} {
			t.Run(transport+"/"+tc.runtime, func(t *testing.T) {
				states := map[string]json.RawMessage{
					winPiOwners: json.RawMessage(`{"launcher":"pi-web"}`),
					winPiOther:  json.RawMessage(`{"visitor":true,"launcher":"claude","stop_cause":"exit"}`),
				}
				h := newWinVisitorHarness(t, states)
				procs := newWinTestProcs(t)

				// Start companion to register the visitor session.
				companion := procs.start("companion")
				h.connectRuntime(companion, transport, "pi-files")
				if _, err := h.call("session.start", map[string]any{
					"launcher": "pi-web", "visitor": true, "cwd": h.cwd,
					"session_id": "01a10000-0000-7000-8000-0000000000e2",
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := h.call("session.send", map[string]any{
					"session_id": winPiVisitor, "visitor": true, "text": "hello", "client_msg_id": "first",
				}); err != nil {
					t.Fatal(err)
				}

				// Connect the Pi runtime over the chosen Windows transport and spawn a grandchild command.
				pi := procs.start("pi")
				rt, _ := h.connectRuntime(pi, transport, tc.runtime)
				h.runs(rt, proto.StatusWorking, tc.runs...)
				grandchild := pi.child("command").child("its-child")

				for _, named := range []string{"", winPiOwners, winPiOther, winPiMadeUp} {
					if got := h.callTool(grandchild, named); got != tc.wantAs {
						t.Errorf("grandchild naming %q attributed to %q, want %q", named, got, tc.wantAs)
					}
				}
				if got := h.callTool(grandchild, winPiVisitor); got != winPiVisitor {
					t.Errorf("grandchild naming own visitor session attributed to %q, want %q", got, winPiVisitor)
				}

				// An unrelated owner process keeps its own attribution.
				ownerProc := procs.start("owner")
				if got := h.callTool(ownerProc, winPiOwners); got != winPiOwners {
					t.Errorf("owner process attributed to %q, want %q", got, winPiOwners)
				}

				// Once Pi stops listing the visitor session, its descendant is no longer attributed to the visitor.
				h.runs(rt, proto.StatusIdle, winPiOwners)
				if got := h.callTool(grandchild, winPiOwners); got != winPiOwners {
					t.Errorf("after visitor ended, grandchild attributed to %q, want %q", got, winPiOwners)
				}
			})
		}
	}
}
