//go:build orcaiso

package orcaisotest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// ChatAgent is a stand-in for an agent Orca runs as a chat over the Agent Client Protocol: no model, no account, no
// network. This test binary plays it (playChatAgent), started by a script of the agent's name on the isolated server's
// PATH. A prompt runs until End, or until Orca cancels it.
type ChatAgent struct{ dir string }

// chatAgentDir names, to the process that plays a stand-in, the folder it shares with the test: the messages it got (got,
// a JSON string a line), how many prompts it was given (a file prompt-<n> each), incremental chunks (say-<n>-<k>),
// which ended (end-<n>, holding what it says before that, an update of the protocol a line) and the environment Orca
// started it with (env).
const chatAgentDir = "PERSONA_ORCA_ISO_CHAT_AGENT"

func init() {
	if dir := os.Getenv(chatAgentDir); dir != "" {
		playChatAgent(dir)
		os.Exit(0)
	}
}

// ChatAgent puts a stand-in for the agent Orca starts as the command name on the server's PATH. steers: it says it takes
// a message into a running turn.
func (o *Runtime) ChatAgent(t *testing.T, name string, steers bool) *ChatAgent {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a := &ChatAgent{dir: filepath.Join(o.Root, "agent-"+name)}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if steers {
		a.touch(t, "steers")
	}
	script := fmt.Sprintf("#!/bin/sh\n%s='%s' exec '%s' \"$@\"\n", chatAgentDir, a.dir, binary)
	if err := os.WriteFile(filepath.Join(o.bin(), name), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return a
}

func (a *ChatAgent) touch(t *testing.T, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(a.dir, name), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// End ends the newest prompt's turn.
func (a *ChatAgent) End(t *testing.T) {
	t.Helper()
	a.touch(t, "end-"+strconv.Itoa(chatPrompts(a.dir)))
}

// AskPermission has the stand-in send one ACP session/request_permission during the newest prompt's turn.
func (a *ChatAgent) AskPermission(t *testing.T) {
	t.Helper()
	a.touch(t, "ask-perm-"+strconv.Itoa(chatPrompts(a.dir)))
}

// PermissionOutcomes are the JSON results Orca replied to the stand-in's permission requests, in order.
func (a *ChatAgent) PermissionOutcomes() []string {
	b, _ := os.ReadFile(filepath.Join(a.dir, "perm-outcomes"))
	var out []string
	for line := range strings.Lines(string(b)) {
		if s := strings.TrimSpace(line); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// Tool is a command the stand-in says it ran.
type Tool struct{ Command, Output string }

type chatContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type chatUpdate struct {
	Kind    string         `json:"sessionUpdate"`
	Tool    string         `json:"toolCallId,omitempty"`
	Title   string         `json:"title,omitempty"`
	Does    string         `json:"kind,omitempty"`
	Status  string         `json:"status,omitempty"`
	Input   *chatToolInput `json:"rawInput,omitempty"`
	Content any            `json:"content,omitempty"`
}

type chatToolInput struct {
	Command string `json:"command"`
}

type chatToolOutput struct {
	Type    string      `json:"type"`
	Content chatContent `json:"content"`
}

// Say sends one text chunk for the newest prompt's running turn without ending it.
func (a *ChatAgent) Say(t *testing.T, text string) {
	t.Helper()
	n := strconv.Itoa(chatPrompts(a.dir))
	existing, _ := filepath.Glob(filepath.Join(a.dir, "say-"+n+"-*"))
	k := strconv.Itoa(len(existing) + 1)
	line, err := json.Marshal(chatUpdate{Kind: "agent_message_chunk", Content: chatContent{Type: "text", Text: text}})
	if err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(a.dir, "saytmp-"+n+"-"+k)
	if err := os.WriteFile(tmp, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(a.dir, "say-"+n+"-"+k)); err != nil {
		t.Fatal(err)
	}
}

// Reply ends the newest prompt's turn after the agent said that it ran tools and then text.
func (a *ChatAgent) Reply(t *testing.T, text string, tools ...Tool) {
	t.Helper()
	n := strconv.Itoa(chatPrompts(a.dir))
	var says []chatUpdate
	for i, tool := range tools {
		id := "call-" + n + "-" + strconv.Itoa(i)
		says = append(says, chatUpdate{Kind: "tool_call", Tool: id, Title: tool.Command, Does: "execute", Status: "in_progress", Input: &chatToolInput{Command: tool.Command}},
			chatUpdate{Kind: "tool_call_update", Tool: id, Status: "completed", Content: []chatToolOutput{{Type: "content", Content: chatContent{Type: "text", Text: tool.Output}}}})
	}
	if text != "" {
		says = append(says, chatUpdate{Kind: "agent_message_chunk", Content: chatContent{Type: "text", Text: text}})
	}
	var lines strings.Builder
	for _, u := range says {
		line, err := json.Marshal(u)
		if err != nil {
			t.Fatal(err)
		}
		lines.Write(append(line, '\n'))
	}
	written := filepath.Join(a.dir, "saying-"+n)
	if err := os.WriteFile(written, []byte(lines.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(written, filepath.Join(a.dir, "end-"+n)); err != nil { // whole, or not there yet
		t.Fatal(err)
	}
}

// Got are the messages the agent got, in order, a picture as "<image>".
func (a *ChatAgent) Got() []string {
	b, _ := os.ReadFile(filepath.Join(a.dir, "got"))
	out := []string{}
	for line := range strings.Lines(string(b)) {
		var words string
		if json.Unmarshal([]byte(line), &words) == nil {
			out = append(out, words)
		}
	}
	return out
}

func chatPrompts(dir string) int {
	prompts, _ := filepath.Glob(filepath.Join(dir, "prompt-*"))
	return len(prompts)
}

// playChatAgent speaks the protocol on standard input and output, as far as Orca's chats use it.
func playChatAgent(dir string) {
	if slices.ContainsFunc(os.Args[1:], func(arg string) bool { return arg == "-V" || strings.HasSuffix(arg, "version") }) {
		fmt.Println("omp/99.0.0")
		return
	}
	_ = os.WriteFile(filepath.Join(dir, "env"), []byte(strings.Join(os.Environ(), "\x00")), 0o600)
	var mu sync.Mutex
	put := func(message orcarttest.Params) {
		message["jsonrpc"] = "2.0"
		line, _ := json.Marshal(message)
		mu.Lock()
		defer mu.Unlock()
		_, _ = os.Stdout.Write(append(line, '\n'))
	}
	say := func(id json.RawMessage, key string, value any) { put(orcarttest.Params{"id": id, key: value}) }
	_, err := os.Stat(filepath.Join(dir, "steers"))
	steering := orcarttest.Params{"steering": orcarttest.Params{"supported": err == nil}}
	sessionID := "stand-in-" + strconv.Itoa(os.Getpid())
	stop := func() {}
	for in := bufio.NewReader(os.Stdin); ; {
		line, err := in.ReadBytes('\n')
		if err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Result json.RawMessage `json:"result"`
			Params struct {
				SessionID string                        `json:"sessionId"`
				Prompt    []struct{ Type, Text string } `json:"prompt"`
			} `json:"params"`
		}
		if json.Unmarshal(line, &m) != nil {
			continue
		}
		if m.Method == "" {
			if len(m.Result) > 0 {
				if f, err := os.OpenFile(filepath.Join(dir, "perm-outcomes"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
					_, _ = f.Write(append(m.Result, '\n'))
					_ = f.Close()
				}
			}
			continue
		}
		got := func() {
			var words []string
			for _, block := range m.Params.Prompt {
				if block.Type == "text" {
					words = append(words, block.Text)
				} else {
					words = append(words, "<"+block.Type+">")
				}
			}
			line, _ := json.Marshal(strings.Join(words, " "))
			if f, err := os.OpenFile(filepath.Join(dir, "got"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
				_, _ = f.Write(append(line, '\n'))
				_ = f.Close()
			}
		}
		switch m.Method {
		case "initialize":
			say(m.ID, "result", orcarttest.Params{"protocolVersion": 1, "authMethods": []any{}, "agentInfo": orcarttest.Params{"name": "stand-in", "version": "99.0.0"},
				"agentCapabilities": orcarttest.Params{"loadSession": true, "promptCapabilities": orcarttest.Params{"image": true}, "_meta": steering}, "_meta": steering})
		case "session/new":
			say(m.ID, "result", orcarttest.Params{"sessionId": sessionID})
		case "session/load", "session/resume":
			say(m.ID, "result", orcarttest.Params{})
		case "session/prompt":
			n := chatPrompts(dir) + 1
			_ = os.WriteFile(filepath.Join(dir, "prompt-"+strconv.Itoa(n)), nil, 0o600)
			got()
			ctx, cancel := context.WithCancel(context.Background())
			stop = cancel
			go func() {
				emit := func(raw []byte) {
					for line := range strings.Lines(string(raw)) {
						line = strings.TrimSpace(line)
						if line == "" {
							continue
						}
						put(orcarttest.Params{"method": "session/update", "params": orcarttest.Params{"sessionId": m.Params.SessionID, "update": json.RawMessage(line)}})
					}
				}
				sent := 0
				flushChunks := func() {
					for {
						chunk, err := os.ReadFile(filepath.Join(dir, "say-"+strconv.Itoa(n)+"-"+strconv.Itoa(sent+1)))
						if err != nil {
							return
						}
						sent++
						emit(chunk)
					}
				}
				reason := "end_turn"
				askedPerm := false
				for ended := false; !ended; {
					select {
					case <-ctx.Done():
						reason, ended = "cancelled", true
					case <-time.After(20 * time.Millisecond):
						if !askedPerm {
							if _, err := os.Stat(filepath.Join(dir, "ask-perm-"+strconv.Itoa(n))); err == nil {
								askedPerm = true
								req, _ := json.Marshal(orcarttest.Params{
									"jsonrpc": "2.0",
									"id":      "perm-" + strconv.Itoa(n),
									"method":  "session/request_permission",
									"params": orcarttest.Params{
										"sessionId": sessionID,
										"toolCall": orcarttest.Params{
											"toolCallId": "call-" + strconv.Itoa(n),
											"title":      "Allow Bash?",
											"rawInput":   orcarttest.Params{"command": "echo hello"},
										},
										"options": []any{
											orcarttest.Params{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
											orcarttest.Params{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
										},
									},
								})
								mu.Lock()
								_, _ = os.Stdout.Write(append(req, '\n'))
								mu.Unlock()
							}
						}
						flushChunks()
						says, err := os.ReadFile(filepath.Join(dir, "end-"+strconv.Itoa(n)))
						if err == nil {
							flushChunks()
							emit(says)
							ended = true
						}
					}
				}
				say(m.ID, "result", orcarttest.Params{"stopReason": reason})
			}()
		case "session/cancel":
			stop()
		case "_session/steering":
			got()
			say(m.ID, "result", orcarttest.Params{"outcome": "injected"})
		default:
			if m.ID != nil {
				say(m.ID, "error", orcarttest.Params{"code": -32601, "message": "Method not found"})
			}
		}
	}
}
