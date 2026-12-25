//go:build !windows

package localclitest_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/testkit/fakeexe"
)

// TestMain is also `personad launch`, which the node types into its shells, and `personad runner`.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "launch" {
		if err := node.Launch(context.Background(), os.Args[2], os.Args[3:], ""); err != nil {
			_, _ = os.Stderr.WriteString(err.Error() + "\n")
			os.Exit(1)
		}
		os.Exit(0)
	}
	if len(os.Args) > 1 && os.Args[1] == "runner" {
		if err := noderunner.Command(context.Background(), os.Args[2:], "fixture"); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	for _, k := range []string{"PERSONA_HOME", "PERSONA_ASSISTANT", "CLAUDE_CONFIG_DIR", "CODEX_HOME", "ZDOTDIR",
		"PERSONA_NODE_SESSION_DIR", "PERSONA_MODEL_SOURCE_HOSTS", "XDG_CONFIG_HOME", "TMUX", "TMUX_PANE", "HERDR_PANE_ID",
		"HERDR_SOCKET_PATH", "HERDR_SESSION"} {
		_ = os.Unsetenv(k)
	}
	// A developer's own Claude Code settings in the environment are not the fixture's.
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "ANTHROPIC_") || strings.HasPrefix(k, "CLAUDE_") {
			_ = os.Unsetenv(k)
		}
	}
	os.Exit(m.Run())
}

// Names are made up, and unrelated: nothing decides by a launcher's name.
var names = []string{"mycc", "alt-wrapper"}

// fakeClaude records each run's arguments and the variables the tests look at, then answers as Claude Code does.
const fakeClaude = `#!/bin/sh
case " $* " in
  *" --version "*|*" -v "*) echo "${FAKE_VERSION:-2.1.308} (Claude Code)"; exit 0 ;;
  *" auth status "*)
    if [ -e "$FAKE_DIR/signed-out" ] && [ "$CLAUDE_CONFIG_DIR" = "$(cat "$FAKE_DIR/signed-out")" ]; then
      echo '{"loggedIn": false, "authMethod": "none"}'; exit 1
    fi
    echo '{"loggedIn": true, "authMethod": "claude.ai"}'; exit 0 ;;
  *" --output-format json "*) # Settings › Models' Test
    echo '{"type":"result","subtype":"success","result":"ok","modelUsage":{"claude-opus-9-20261201":{}}}'; exit 0 ;;
esac
run="$FAKE_DIR/run-$$"
printf '%s\0' "$0" "$@" > "$run.args"
env -0 | grep -z -E '^(CLAUDE_CONFIG_DIR|CLAUDE_CODE_|ANTHROPIC_|MYCC_)' > "$run.env"
echo "$$" >> "$FAKE_DIR/runs"
prev=
sid=
for a in "$@"; do
  if [ "$prev" = --resume ] && ! ls "${CLAUDE_CONFIG_DIR:-$HOME/.claude}"/projects/*/"$a.jsonl" >/dev/null 2>&1; then
    echo "No conversation found with session ID: $a" >&2
    exit 1
  fi
  case "$prev" in --resume|--session-id) sid=$a ;; esac
  prev=$a
done
echo '{"type":"system","subtype":"init"}'
while IFS= read -r line; do
  case "$line" in
    *'"request_id":"persona-models"'*)
      echo '{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[{"value":"opus","displayName":"Opus"}]}}}' ;;
    *'"type":"control_request"'*)
      id=$(printf '%s' "$line" | sed 's/.*"request_id":"\([^"]*\)".*/\1/')
      printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s"}}\n' "$id" ;;
    *'"type":"user"'*)
      dir="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/-assistant"
      mkdir -p "$dir"
      printf '{"type":"user","message":{"role":"user","content":"hello"}}\n' >> "$dir/$sid.jsonl"
      echo '{"type":"result","subtype":"success"}' ;;
  esac
done
`

// wrapper is the script on PATH the probe cannot read: it finds its own directory through symlinks in a loop, sources a
// library, sets its config directory only when none is set, writes a link, and execs claude by path after line 40.
func wrapper(marker string) string {
	return `#!/bin/bash
SOURCE=${BASH_SOURCE[0]}
while [ -h "$SOURCE" ]; do
  DIR=$(cd -P "$(dirname "$SOURCE")" && pwd)
  SOURCE=$(readlink "$SOURCE")
  [[ $SOURCE != /* ]] && SOURCE=$DIR/$SOURCE
done
BIN=$(cd -P "$(dirname "$SOURCE")" && pwd)
source "$BIN/../lib/common.sh"
if [ -z "${CLAUDE_CONFIG_DIR:-}" ]; then
  export CLAUDE_CONFIG_DIR="$HOME/.claude-own"
fi
ln -sfn "$BIN" "$HOME/.wrapper-current"
export MYCC_SCRIPT=` + marker + strings.Repeat("\n# padding", 40) + `
exec "$BIN/claude" "$@"
`
}

type harness struct {
	t       *testing.T
	name    string
	shell   string
	home    string
	fakeDir string
	script  string // the wrapper's real file
	manager *rpc.Peer

	mu     sync.Mutex
	full   map[string]proto.ManagedLauncher
	pulled []string
}

type run struct {
	args []string
	env  map[string]string
}

func write(t *testing.T, path, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// start is a node on a computer whose shell has a function of the launcher's name that runs the script of that name on
// PATH, with the launchers given registered as the hub sends them.
func start(t *testing.T, name string, launchers ...proto.ManagedLauncher) *harness {
	t.Helper()
	return startWith(t, name, nil, launchers...)
}

// startWith is start on a computer with earlier conversations: seed writes what they left and returns the node's
// stored sessions.
func startWith(t *testing.T, name string, seed func(*harness) map[string]any, launchers ...proto.ManagedLauncher) *harness {
	t.Helper()
	return startShell(t, "/bin/bash", name, seed, launchers...)
}

// startShell is startWith on a computer whose login shell is shell (bash or zsh).
func startShell(t *testing.T, shell, name string, seed func(*harness) map[string]any, launchers ...proto.ManagedLauncher) *harness {
	t.Helper()
	root, err := os.MkdirTemp("", "lc-*") // short: the node's socket lives under it
	if err != nil {
		t.Fatal(err)
	}
	if root, err = filepath.EvalSymlinks(root); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	h := &harness{t: t, name: name, shell: shell, home: filepath.Join(root, "h"), fakeDir: filepath.Join(root, "fake"), full: map[string]proto.ManagedLauncher{}}
	bin, real := filepath.Join(h.home, "bin"), filepath.Join(h.home, "real")
	h.script = filepath.Join(real, "bin", name)
	for _, dir := range []string{h.fakeDir, bin, filepath.Join(real, "bin")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fakeexe.WriteMode(t, filepath.Join(real, "bin", "claude"), fakeClaude, 0o700)
	// The claude on PATH is plain claude, not the one the script runs: a run's first argument says which ran.
	fakeexe.WriteMode(t, filepath.Join(bin, "claude"), fakeClaude, 0o700)
	fakeexe.WriteMode(t, h.script, wrapper("first"), 0o700)
	write(t, filepath.Join(real, "lib", "common.sh"), "export ANTHROPIC_BASE_URL=https://script-gateway.example.com\n", 0o600)
	if err := os.Symlink(h.script, filepath.Join(bin, name)); err != nil {
		t.Fatal(err)
	}
	rc := "export PATH=" + bin + ":/usr/bin:/bin\nexport ANTHROPIC_AUTH_TOKEN=shell-token\n" +
		"function " + name + " { command " + name + " \"$@\"; }\n"
	write(t, filepath.Join(h.home, ".bashrc"), rc, 0o600)
	write(t, filepath.Join(h.home, ".bash_profile"), ". ~/.bashrc\n", 0o600)
	write(t, filepath.Join(h.home, ".zshrc"), rc, 0o600)

	t.Setenv("HOME", h.home)
	t.Setenv("SHELL", shell)
	t.Setenv("PERSONA_HOME", filepath.Join(h.home, ".p"))
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("FAKE_DIR", h.fakeDir)
	t.Setenv("PERSONA_SKILLS_DIR", filepath.Join(root, "skills"))
	t.Setenv("PERSONA_PLUGIN_SKILLS_DIR", filepath.Join(root, "plugin-skills"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex"))

	sessions := map[string]any{}
	if seed != nil {
		sessions = seed(h)
	}
	n, err := node.New("0.15.0-test")
	if err != nil {
		t.Fatalf("node.New: %v", err)
	}
	cNode, cMgr := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	serveErr, mgrDone := make(chan error, 1), make(chan struct{})
	config := node.DefaultLocalConfig()
	go func() { serveErr <- node.ServeStandalone(ctx, n, config, cNode, cNode) }()
	stateReady := make(chan struct{})
	var readyOnce sync.Once
	h.manager = rpc.New("manager", cMgr)
	h.manager.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		switch method {
		case "state.load":
			readyOnce.Do(func() { close(stateReady) })
			return map[string]any{"sessions": sessions}, nil
		case "launchers.pull":
			var p struct {
				Name string `json:"name"`
			}
			_ = json.Unmarshal(params, &p)
			h.mu.Lock()
			defer h.mu.Unlock()
			h.pulled = append(h.pulled, p.Name)
			return map[string]any{"launcher": h.full[p.Name]}, nil
		case "assistant.model":
			return map[string]any{"launcher": h.name, "origin": "user", "origin_known": true}, nil
		case "assistant.context":
			return map[string]any{"context": ""}, nil
		case "assistant.state.get":
			return map[string]any{"states": map[string]any{}}, nil
		}
		return map[string]any{"ok": true, "tools": []any{}}, nil
	}
	go func() {
		defer close(mgrDone)
		_ = h.manager.Serve(ctx, cMgr)
	}()
	t.Cleanup(func() {
		cancel()
		_ = cMgr.Close()
		_ = cNode.Close()
		for _, done := range []<-chan struct{}{mgrDone} {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
			}
		}
		select {
		case <-serveErr:
		case <-time.After(10 * time.Second):
		}
	})
	h.call("node.configure", map[string]any{"machine_id": "test-box", "manager_id": "assistant", "engines": []string{},
		"extra_path": []string{bin}, "herdr_autostart": false}, nil)
	select {
	case <-stateReady:
	case <-time.After(10 * time.Second):
		t.Fatal("the node did not load its state")
	}
	poll(t, func() bool { _, err := os.Stat(config.HookPath); return err == nil },
		func() string { return "the node has no local socket at " + config.HookPath })
	h.register(launchers...)
	return h
}

func (h *harness) register(launchers ...proto.ManagedLauncher) {
	h.t.Helper()
	var catalog []proto.ManagedLauncher
	h.mu.Lock()
	for _, l := range launchers {
		h.full[l.Name] = l
		catalog = append(catalog, l.Public())
	}
	h.mu.Unlock()
	h.call("launchers.catalog", map[string]any{"launchers": catalog}, nil)
}

func (h *harness) call(method string, params, out any) {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.t.Context(), 30*time.Second)
	defer cancel()
	if err := h.manager.Call(ctx, method, params, out); err != nil {
		h.t.Fatalf("%s: %v", method, err)
	}
}

// poll asks done every 20 ms until it holds, and fails with what after 20 s.
func poll(t *testing.T, done func() bool, what func() string) {
	t.Helper()
	tick, deadline := time.NewTicker(20*time.Millisecond), time.After(20*time.Second)
	defer tick.Stop()
	for !done() {
		select {
		case <-tick.C:
		case <-deadline:
			t.Fatal(what())
		}
	}
}

// runs are the sessions the fake claude behind the script has run.
func (h *harness) runs() []run {
	h.t.Helper()
	b, _ := os.ReadFile(filepath.Join(h.fakeDir, "runs"))
	var out []run
	for _, pid := range strings.Fields(string(b)) {
		args, err := os.ReadFile(filepath.Join(h.fakeDir, "run-"+pid+".args"))
		if err != nil {
			h.t.Fatal(err)
		}
		env, _ := os.ReadFile(filepath.Join(h.fakeDir, "run-"+pid+".env"))
		r := run{args: strings.Split(strings.TrimSuffix(string(args), "\x00"), "\x00"), env: map[string]string{}}
		for _, kv := range strings.Split(strings.TrimSuffix(string(env), "\x00"), "\x00") {
			k, v, _ := strings.Cut(kv, "=")
			r.env[k] = v
		}
		out = append(out, r)
	}
	return out
}

func (h *harness) waitRuns(n int) []run {
	h.t.Helper()
	var got []run
	poll(h.t, func() bool { got = h.runs(); return len(got) >= n },
		func() string { return fmt.Sprintf("claude ran %d times, want %d", len(got), n) })
	return got
}

// chat sends a first message of a new main chat on launcher, as the hub does, and returns the conversation's id.
func (h *harness) chat(launcher string) string {
	h.t.Helper()
	id, err := h.send(launcher)
	if err != nil {
		h.t.Fatalf("assistant.send: %v", err)
	}
	return id
}

func (h *harness) send(launcher string, extra ...string) (string, error) {
	ctx, cancel := context.WithTimeout(h.t.Context(), time.Minute)
	defer cancel()
	var res struct {
		SessionID string `json:"session_id"`
	}
	params := map[string]any{"launcher": launcher, "cwd": filepath.Join(h.home, ".p", "assistant"), "text": "hello",
		"model_fingerprint": "local-1"}
	for i := 0; i+1 < len(extra); i += 2 {
		params[extra[i]] = extra[i+1]
	}
	err := h.manager.Call(ctx, "assistant.send", params, &res)
	return res.SessionID, err
}

// ended waits for conversation id's turn to be over and returns the error it ended with, "" for none.
func (h *harness) ended(id string) string {
	h.t.Helper()
	var res struct {
		Sessions []proto.Session `json:"sessions"`
	}
	var turnError string
	poll(h.t, func() bool {
		h.call("sessions.list", map[string]any{}, &res)
		i := slices.IndexFunc(res.Sessions, func(s proto.Session) bool { return s.SessionID == id })
		if i < 0 || res.Sessions[i].Status == proto.StatusWorking {
			return false
		}
		turnError = res.Sessions[i].TurnError
		return true
	}, func() string { return fmt.Sprintf("the turn of %s did not end: %+v", id, res.Sessions) })
	return turnError
}

// launch is `personad launch <launcher> args…` typed in an interactive shell that has the function of that name, as in
// a pane.
func (h *harness) launch(launcher string, args ...string) {
	h.t.Helper()
	exe, err := os.Executable()
	if err != nil {
		h.t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(h.t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, h.shell, append([]string{"-ic", `exec "$0" launch "$@"`, exe, launcher}, args...)...)
	cmd.Stdin = strings.NewReader("")
	if out, err := cmd.CombinedOutput(); err != nil {
		h.t.Fatalf("personad launch %s: %v\n%s", launcher, err, out)
	}
}

func flagValue(args []string, flag string) (values []string) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			values = append(values, args[i+1])
		} else if v, ok := strings.CutPrefix(a, flag+"="); ok {
			values = append(values, v)
		}
	}
	return values
}

// settingsOf is the run's --settings file, nil without one.
func settingsOf(t *testing.T, r run) map[string]any {
	t.Helper()
	path := flagValue(r.args, "--settings")
	if len(path) == 0 {
		return nil
	}
	b, err := os.ReadFile(path[0])
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func local(name string) proto.ManagedLauncher {
	return proto.ManagedLauncher{Name: name, Agent: "claude", Local: true, Program: name, Delivery: proto.DeliveryOnDemand}
}

// The registered script starts the main chat: no probe, nothing of Persona's in its environment or settings (#4406).
func TestLocalLauncherRunsItsScriptAsTheShellWould(t *testing.T) {
	for _, name := range names {
		// hooks in --settings: a claude too old to load them as a plugin
		for _, variant := range []string{"plugin", "source-hosts", "settings-hooks"} {
			t.Run(name+"/"+variant, func(t *testing.T) {
				switch variant {
				case "source-hosts":
					t.Setenv("PERSONA_MODEL_SOURCE_HOSTS", "script-gateway.example.com")
				case "settings-hooks":
					t.Setenv("FAKE_VERSION", "2.0.14")
				}
				l := local(name)
				l.Args = []string{"--append-system-prompt=two words\nand a line", "--empty="}
				h := start(t, name, l)
				id := h.chat(name)
				h.waitRuns(1)
				if got := h.ended(id); got != "" { // every probe of a start runs before its turn
					t.Fatalf("turn error %q", got)
				}
				runs := h.runs()
				if len(runs) != 1 {
					t.Fatalf("claude ran %d times: the script runs once, and nothing probes it", len(runs))
				}
				r := runs[0]
				if want := filepath.Join(h.home, "real", "bin", "claude"); r.args[0] != want {
					t.Fatalf("ran %s, want the script's claude %s", r.args[0], want)
				}
				for _, a := range l.Args {
					if !slices.Contains(r.args, a) {
						t.Fatalf("argument %q did not arrive: %q", a, r.args)
					}
				}
				if got := r.env["ANTHROPIC_BASE_URL"]; got != "https://script-gateway.example.com" {
					t.Fatalf("ANTHROPIC_BASE_URL = %q, want the script's", got)
				}
				if got := r.env["ANTHROPIC_AUTH_TOKEN"]; got != "shell-token" {
					t.Fatal("the shell's credential did not reach the script")
				}
				for k := range r.env {
					if strings.HasPrefix(k, "ANTHROPIC_") && k != "ANTHROPIC_BASE_URL" && k != "ANTHROPIC_AUTH_TOKEN" {
						t.Fatalf("Persona set %s", k)
					}
				}
				if r.env["CLAUDE_CODE_DISABLE_ARTIFACT"] != "" {
					t.Fatal("Persona turned Artifacts off")
				}
				settings := settingsOf(t, r)
				if _, hooks := settings["hooks"]; hooks != (variant == "settings-hooks") {
					t.Fatalf("hooks in --settings = %v: %q", hooks, r.args)
				}
				for _, key := range []string{"apiKeyHelper", "enableArtifact", "model"} {
					if _, set := settings[key]; set {
						t.Fatalf("settings set %s", key)
					}
				}
				env, _ := settings["env"].(map[string]any)
				for k := range env {
					if strings.HasPrefix(k, "ANTHROPIC_") {
						t.Fatalf("settings set env %s", k)
					}
				}
				if len(flagValue(r.args, "--model")) != 0 {
					t.Fatalf("no model is registered or picked: %q", r.args)
				}
			})
		}
	}
}

// The registered CLAUDE_CONFIG_DIR, "~/" expanded, is where the main chat and an Agent's pane both run.
func TestLocalLauncherConfigDirectory(t *testing.T) {
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			l := local(name)
			l.Env = "CLAUDE_CONFIG_DIR=~/.claude-registered"
			h := start(t, name, l)
			want := filepath.Join(h.home, ".claude-registered")
			id := h.chat(name)
			if got := h.waitRuns(1)[0].env["CLAUDE_CONFIG_DIR"]; got != want {
				t.Fatalf("main chat CLAUDE_CONFIG_DIR = %q, want %q", got, want)
			}
			if got := h.ended(id); got != "" {
				t.Fatalf("the turn's record is where it belongs, yet: %s", got)
			}
			h.launch(name)
			if got := h.waitRuns(2)[1].env["CLAUDE_CONFIG_DIR"]; got != want {
				t.Fatalf("pane CLAUDE_CONFIG_DIR = %q, want %q", got, want)
			}
		})
	}
}

// The registered model is passed when neither the session nor the registered arguments name one; a picked one, a tier
// alias too, goes as it is. No registered model passes none.
func TestLocalLauncherModel(t *testing.T) {
	name := names[0]
	l := local(name)
	l.Model = "vendor/registered"
	plain := local(names[1])
	plain.Program = name
	h := start(t, name, l, plain)
	cases := []struct {
		launcher string
		args     []string
		want     []string
	}{
		{name, nil, []string{"vendor/registered"}},
		{name, []string{"--model", "picked"}, []string{"picked"}},
		{name, []string{"--model=opus"}, []string{"opus"}},
		{plain.Name, nil, nil},
	}
	for i, c := range cases {
		h.launch(c.launcher, c.args...)
		r := h.waitRuns(i + 1)[i]
		if got := flagValue(r.args, "--model"); !slices.Equal(got, c.want) {
			t.Fatalf("%s %v: --model %v, want %v (%q)", c.launcher, c.args, got, c.want, r.args)
		}
	}
}

// The file on PATH runs, not the function of the same name, so nothing recurses; a changed script runs as it is now,
// with no new registration; the caller's arguments arrive as given.
func TestLocalLauncherRunsTheFileAsItIsNow(t *testing.T) {
	name := names[0]
	h := start(t, name, local(name))
	args := []string{"two words", "", "a\nline"}
	h.launch(name, args...)
	r := h.waitRuns(1)[0]
	if r.env["MYCC_SCRIPT"] != "first" || !slices.Equal(r.args[len(r.args)-len(args):], args) {
		t.Fatalf("ran %q with %q", r.env["MYCC_SCRIPT"], r.args)
	}
	fakeexe.WriteMode(t, h.script, wrapper("second"), 0o700)
	h.launch(name)
	if got := h.waitRuns(2)[1].env["MYCC_SCRIPT"]; got != "second" {
		t.Fatalf("ran %q, want the script as it is now", got)
	}
}

// oldSession seeds conversation id as an earlier version left it: started on launcher, in config directory dir.
func (h *harness) oldSession(id, launcher, dir string) map[string]any {
	h.t.Helper()
	cwd := filepath.Join(h.home, ".p", "assistant")
	b, err := json.Marshal(cwd)
	if err != nil {
		h.t.Fatal(err)
	}
	write(h.t, filepath.Join(dir, "projects", "-assistant", id+".jsonl"),
		`{"type":"user","cwd":`+string(b)+`,"message":{"role":"user","content":"earlier"}}`+"\n", 0o600)
	return map[string]any{"launcher": launcher, "cwd": cwd, "config_dir": dir, "origin_known": true}
}

// resume sends a message to conversation id on launcher and returns the run that resumed it.
func (h *harness) resume(launcher, id string) run {
	h.t.Helper()
	before := len(h.runs())
	var res map[string]any
	h.call("assistant.send", map[string]any{"launcher": launcher, "cwd": filepath.Join(h.home, ".p", "assistant"),
		"text": "go on", "session_id": id, "model_fingerprint": "local-" + launcher + id}, &res)
	r := h.waitRuns(before + 1)[before]
	if got := flagValue(r.args, "--resume"); !slices.Equal(got, []string{id}) {
		h.t.Fatalf("--resume %v, want %s: %q", got, id, r.args)
	}
	return r
}

// Conversations from before the registration go on where they are: in Persona's own directory for the name, or in the
// one the script chose.
func TestLocalLauncherResumesEarlierConversations(t *testing.T) {
	const private, own = "a4406000-0000-4000-8000-000000000011", "a4406000-0000-4000-8000-000000000012"
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			h := startWith(t, name, func(h *harness) map[string]any {
				return map[string]any{
					private: h.oldSession(private, name, filepath.Join(h.home, ".p", "profiles", name)),
					own:     h.oldSession(own, name, filepath.Join(h.home, ".claude-own")),
				}
			}, local(name))
			for id, dir := range map[string]string{private: filepath.Join(h.home, ".p", "profiles", name), own: filepath.Join(h.home, ".claude-own")} {
				if got := h.resume(name, id).env["CLAUDE_CONFIG_DIR"]; got != dir {
					t.Fatalf("resumed in %q, want %q", got, dir)
				}
			}
		})
	}
}

// Switching an earlier conversation from a local launcher to claude works as from the computer's own launcher by that
// name: signed out of its directory, claude goes on where it is signed in. The launcher's settings are held on demand:
// the switch reads its directory from them first, never having started it.
func TestLocalLauncherConversationSwitchesToClaude(t *testing.T) {
	const id = "a4406000-0000-4000-8000-000000000013"
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			l := local(name)
			l.Env = "CLAUDE_CONFIG_DIR=~/.claude-registered"
			var registered string
			h := startWith(t, name, func(h *harness) map[string]any {
				registered = filepath.Join(h.home, ".claude-registered")
				write(t, filepath.Join(h.fakeDir, "signed-out"), registered, 0o600)
				return map[string]any{id: h.oldSession(id, name, registered)}
			}, l)
			r := h.resume("claude", id)
			if r.args[0] == filepath.Join(h.home, "real", "bin", "claude") {
				t.Fatalf("ran the script's claude: %q", r.args)
			}
			if got := r.env["CLAUDE_CONFIG_DIR"]; got == registered {
				t.Fatalf("claude resumed in the signed-out directory %q", got)
			}
			h.mu.Lock()
			defer h.mu.Unlock()
			if !slices.Contains(h.pulled, name) {
				t.Fatalf("pulled %v, want %s", h.pulled, name)
			}
		})
	}
}

// A script that sends Claude Code to a directory of its own, whatever was chosen, leaves a new conversation where
// Persona cannot read it: the first turn says so, naming the chosen directory.
func TestLocalLauncherThatMovesTheConfigDirectory(t *testing.T) {
	name := names[0]
	l := local(name)
	l.Env = "CLAUDE_CONFIG_DIR=~/.claude-registered"
	h := start(t, name, l)
	fakeexe.WriteMode(t, h.script, "#!/bin/sh\nexport CLAUDE_CONFIG_DIR=\"$HOME/.elsewhere\"\n"+
		"exec \"$HOME/real/bin/claude\" \"$@\"\n", 0o700)
	got := h.ended(h.chat(name))
	want := filepath.Join(h.home, ".claude-registered")
	if !strings.Contains(got, want) || !strings.Contains(got, "CLAUDE_CONFIG_DIR") {
		t.Fatalf("turn error = %q, want it to name %s", got, want)
	}
}

// The first turn's record is looked for where this conversation was started, which a profile picked for it decides over
// the registered directory.
func TestLocalLauncherChecksTheChosenDirectory(t *testing.T) {
	name := names[0]
	l := local(name)
	l.Env = "CLAUDE_CONFIG_DIR=~/.claude-registered"
	h := start(t, name, l)
	chosen := filepath.Join(h.home, ".claude-chosen")
	id, err := h.send(name, "config_dir", chosen)
	if err != nil {
		t.Fatal(err)
	}
	if got := h.waitRuns(1)[0].env["CLAUDE_CONFIG_DIR"]; got != chosen {
		t.Fatalf("CLAUDE_CONFIG_DIR = %q, want %q", got, chosen)
	}
	if got := h.ended(id); got != "" {
		t.Fatalf("turn error %q", got)
	}
}

// Nothing runs a local launcher's shell function to learn about it, its own --settings naming a model included.
func TestLocalLauncherModelListProbesNothing(t *testing.T) {
	name := names[0]
	l := local(name)
	l.Args = []string{`--settings={"model":"m-own"}`}
	h := start(t, name, l)
	write(t, filepath.Join(h.home, ".bashrc"), "export PATH="+filepath.Join(h.home, "bin")+":/usr/bin:/bin\n"+
		"function "+name+" { touch \"$FAKE_DIR/probed\"; command "+name+" \"$@\"; }\n", 0o600)
	var res proto.LauncherModels
	h.call("launchers.models", map[string]any{"name": name, "refresh": true, "configured": true}, &res)
	if len(res.Models) == 0 {
		t.Fatalf("models: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(h.fakeDir, "probed")); err == nil {
		t.Fatal("the shell function of the launcher's name ran")
	}
}

// A registered program that is not there is the launcher's refusal, naming it: nothing runs.
func TestLocalLauncherProgramMissing(t *testing.T) {
	name := names[0]
	l := local(name)
	l.Program = "~/real/bin/gone"
	h := start(t, name, l)
	_, err := h.send(name)
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != proto.CodeLauncherMissing {
		t.Fatalf("err = %v", err)
	}
	var data map[string]string
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data["launcher"] != name || data["program"] != l.Program || data["delivered"] != "none" ||
		!strings.Contains(re.Message, l.Program) || !strings.Contains(re.Message, filepath.Join("h", "real", "bin", "gone")) {
		t.Fatalf("data %v, message %q", data, re.Message)
	}
	if runs := h.runs(); len(runs) != 0 {
		t.Fatalf("claude ran: %v", runs)
	}
}

// A program that is not Claude Code, or a script that drops the arguments, never answers: the message is not written
// to a conversation, and nothing of its process group is left.
func TestLocalLauncherThatDoesNotAnswer(t *testing.T) {
	for i, c := range []struct{ name, script string }{
		{"exits", "#!/bin/sh\nIFS= read -r line\nprintf '%s\\n' \"$line\" >> \"$FAKE_DIR/input\"\nexit 3\n"},
		{"hangs", "#!/bin/sh\nsleep 300 &\necho $! > \"$FAKE_DIR/child\"\n" +
			"while IFS= read -r line; do printf '%s\\n' \"$line\" >> \"$FAKE_DIR/input\"; done\nwait\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			name := names[i]
			h := start(t, name, local(name))
			fakeexe.WriteMode(t, h.script, c.script, 0o700)
			_, err := h.send(name)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != assistantwire.CodeAssistantStartFailed || !strings.Contains(re.Message, name) {
				t.Fatalf("err = %v", err)
			}
			input, _ := os.ReadFile(filepath.Join(h.fakeDir, "input"))
			if !strings.Contains(string(input), `"initialize"`) || strings.Contains(string(input), "hello") {
				t.Fatalf("the program read %q, want only the handshake", input)
			}
			if c.name != "hangs" {
				return
			}
			b, err := os.ReadFile(filepath.Join(h.fakeDir, "child"))
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			poll(t, func() bool { return syscall.Kill(pid, 0) != nil },
				func() string { return fmt.Sprintf("the script's child %d is still running", pid) })
		})
	}
}

// A conversation the program cannot resume fails in Claude Code's own words, not as a program that does not answer.
func TestLocalLauncherKeepsTheResumeError(t *testing.T) {
	const id = "a4406000-0000-4000-8000-000000000014"
	name := names[0]
	h := startWith(t, name, func(h *harness) map[string]any {
		return map[string]any{id: h.oldSession(id, name, filepath.Join(h.home, ".claude-own"))}
	}, local(name))
	fakeexe.WriteMode(t, h.script, "#!/bin/sh\nexport CLAUDE_CONFIG_DIR=\"$HOME/.elsewhere\"\n"+
		"exec \"$HOME/real/bin/claude\" \"$@\"\n", 0o700)
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	err := h.manager.Call(ctx, "assistant.send", map[string]any{"launcher": name, "session_id": id,
		"cwd": filepath.Join(h.home, ".p", "assistant"), "text": "go on", "model_fingerprint": "local-1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "No conversation found") || strings.Contains(err.Error(), "did not answer") ||
		strings.Contains(err.Error(), "没有应答") {
		t.Fatalf("err = %v", err)
	}
}

// Test fails when the model that answered is not the one asked for, as with a script that names a --model of its own.
func TestLocalLauncherCheckNamesTheModelThatAnswered(t *testing.T) {
	name := names[0]
	h := start(t, name, local(name))
	write(t, filepath.Join(h.home, ".claude.json"), `{"hasCompletedOnboarding":true}`, 0o600)
	for model, ok := range map[string]bool{"": true, "opus": true, "claude-opus-9": true, "claude-opus-9-20261201": true,
		"best": true, "sonnet": false, "claude-opus-8": false, "vendor/other": false} {
		var res proto.LauncherCheck
		h.call("launchers.check", map[string]any{"name": name, "model": model}, &res)
		if res.OK != ok || !ok && (!strings.Contains(res.Error, "claude-opus-9-20261201") || !strings.Contains(res.Error, model)) {
			t.Fatalf("%q: %+v", model, res)
		}
	}
}

// A run uses more than one model, and a gateway may answer an alias with another vendor's: any of the run's models
// satisfies the one asked for. An alias answered by a model that is not Claude's names no family to compare, but only
// in a run that used none of Claude's.
func TestLocalLauncherCheckReadsEveryModelThatAnswered(t *testing.T) {
	name := names[0]
	h := start(t, name, local(name))
	write(t, filepath.Join(h.home, ".claude.json"), `{"hasCompletedOnboarding":true}`, 0o600)
	answer := func(usage string) {
		fakeexe.WriteMode(t, h.script, "#!/bin/sh\n"+
			`echo '{"type":"result","subtype":"success","result":"ok","modelUsage":{`+usage+`}}'`+"\n", 0o700)
	}
	for _, c := range []struct {
		usage, asked string
		ok           bool
	}{
		{`"claude-haiku-4-5-20251001":{},"claude-opus-9":{}`, "opus", true},
		{`"claude-haiku-4-5-20251001":{},"claude-opus-9":{}`, "claude-opus-9", true},
		{`"claude-haiku-4-5-20251001":{},"claude-opus-9":{}`, "sonnet", false},
		{`"glm-5":{}`, "opus", true},
		{`"glm-5":{},"claude-haiku-4-5-20251001":{}`, "sonnet", false},
		{`"claude-sonnet-4-6-pinned":{},"glm-air":{}`, "opus", false},
		{`"vendor-main-model-longest":{},"claude-haiku-4-5":{}`, "opus", false},
		{`"vendor-main-model-longest":{},"vendor-small":{}`, "opus", true},
		{`"glm-5":{}`, "claude-opus-9", false},
	} {
		answer(c.usage)
		var res proto.LauncherCheck
		h.call("launchers.check", map[string]any{"name": name, "model": c.asked}, &res)
		if res.OK != c.ok {
			t.Fatalf("%s answered by %s: %+v", c.asked, c.usage, res)
		}
	}
}

// The check shows the run's main model wherever it fits the one asked for, not a helper model that fits too. Another
// launcher always shows the main model, whatever was asked.
func TestLauncherCheckShowsTheMainModel(t *testing.T) {
	name := names[0]
	gateway := proto.ManagedLauncher{Name: "gateway-one", Agent: "claude", BaseURL: "https://gateway.example.com",
		APIKey: "test-key", Delivery: proto.DeliveryOnDemand}
	h := start(t, name, local(name), gateway)
	write(t, filepath.Join(h.home, ".claude.json"), `{"hasCompletedOnboarding":true}`, 0o600)
	answer := func(usage string) {
		script := "#!/bin/sh\n" + `echo '{"type":"result","subtype":"success","result":"ok","modelUsage":{` + usage + `}}'` + "\n"
		fakeexe.WriteMode(t, h.script, script, 0o700)
		fakeexe.WriteMode(t, filepath.Join(h.home, "bin", "claude"), script, 0o700)
	}
	shown := func(launcher, asked, want string) {
		t.Helper()
		var res proto.LauncherCheck
		h.call("launchers.check", map[string]any{"name": launcher, "model": asked}, &res)
		if res.Model != want {
			t.Fatalf("%s asked %s: %+v, want %s", launcher, asked, res, want)
		}
	}
	const main = "vendor-main-model-with-the-longest-name"
	answer(`"a-small":{},"claude-haiku-4-5-20251001":{},"` + main + `":{}`)
	for _, launcher := range []string{name, gateway.Name} {
		shown(launcher, "default", main)
	}
	shown(gateway.Name, "opus", main)
	shown(gateway.Name, "haiku", main)
	answer(`"a-small":{},"` + main + `":{}`)
	shown(name, "opus", main)
}

// A work session on a local launcher needs the registered program, not a claude on PATH.
func TestLocalLauncherStartsWorkWithoutAClaudeOnPath(t *testing.T) {
	name := names[0]
	h := start(t, name, local(name))
	if err := os.Remove(filepath.Join(h.home, "bin", "claude")); err != nil {
		t.Fatal(err)
	}
	options := func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		var res map[string]any
		return h.manager.Call(ctx, "session.start.options", map[string]any{"name": name}, &res)
	}
	if err := options(); err != nil {
		t.Fatalf("session.start.options: %v", err)
	}
	gone := local(name)
	gone.Program, gone.Rev = "mycc-gone", "2"
	h.register(gone)
	if err := options(); err == nil || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("a program that is not there: %v", err)
	}
}

// What an unanswering program printed is quoted without its credentials.
func TestLocalLauncherThatDoesNotAnswerKeepsItsSecrets(t *testing.T) {
	const token = "sk-synthetic-4406-000111222333444555666777888999"
	name := names[0]
	h := start(t, name, local(name))
	fakeexe.WriteMode(t, h.script, "#!/bin/sh\nIFS= read -r line\n"+
		"echo 'error: export ANTHROPIC_AUTH_TOKEN="+token+"' >&2\nexit 3\n", 0o700)
	_, err := h.send(name)
	if err == nil || !strings.Contains(err.Error(), "error: export") || strings.Contains(err.Error(), token) {
		t.Fatalf("err = %v", err)
	}
}

// A script that quits by itself leaves its last words in the start's error: a key among them is masked, whether an
// earlier conversation is resumed or the shell found no such command.
func TestLocalLauncherThatQuitsKeepsItsSecrets(t *testing.T) {
	const token, id = "sk-synthetic-4406-000111222333444555666777888999", "a4406000-0000-4000-8000-000000000016"
	name := names[0]
	for _, c := range []struct {
		what, exit string
		resume     bool
	}{{"resumed", "exit 3", true}, {"command not found", "exit 127", false}} {
		t.Run(c.what, func(t *testing.T) {
			h := startWith(t, name, func(h *harness) map[string]any {
				return map[string]any{id: h.oldSession(id, name, filepath.Join(h.home, ".claude"))}
			}, local(name))
			fakeexe.WriteMode(t, h.script, "#!/bin/sh\necho '+ export ANTHROPIC_AUTH_TOKEN="+token+"' >&2\n"+c.exit+"\n", 0o700)
			var extra []string
			if c.resume {
				extra = []string{"session_id", id}
			}
			_, err := h.send(name, extra...)
			if err == nil || !strings.Contains(err.Error(), "+ export") || strings.Contains(err.Error(), token) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// A background use answers through the script: model.run starts it and reads what it prints.
func TestLocalLauncherAnswersModelRun(t *testing.T) {
	name := names[0]
	h := start(t, name, local(name))
	fakeexe.WriteMode(t, h.script, "#!/bin/sh\ncat >/dev/null\n"+
		`echo '{"type":"result","subtype":"success","result":"from-the-script","modelUsage":{"m":{}}}'`+"\n", 0o700)
	var res proto.ModelRunAnswer
	h.call("model.run", proto.ModelRunParams{Launcher: name, Prompt: "hi", Configured: true}, &res)
	if res.Text != "from-the-script" {
		t.Fatalf("answer = %q", res.Text)
	}
}

// The same under zsh, a Mac's shell: its function of the name is not what runs, so nothing recurses.
func TestLocalLauncherUnderZsh(t *testing.T) {
	zsh, err := exec.LookPath("zsh")
	if err != nil {
		t.Skip("no zsh here")
	}
	name := names[0]
	h := startShell(t, zsh, name, nil, local(name))
	if got := h.ended(h.chat(name)); got != "" {
		t.Fatalf("turn error %q", got)
	}
	h.launch(name, "--verbose")
	for _, r := range h.waitRuns(2) {
		if want := filepath.Join(h.home, "real", "bin", "claude"); r.args[0] != want || r.env["MYCC_SCRIPT"] != "first" ||
			r.env["ANTHROPIC_AUTH_TOKEN"] != "shell-token" {
			t.Fatalf("ran %q with script %q", r.args, r.env["MYCC_SCRIPT"])
		}
	}
}
