//go:build orcaiso

package orcahost_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/proto"
)

// isoPicture is a PNG of one pixel.
const isoPicture = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="

// pictureLocal is the node of these tests with pictures: the one they send lies in dir, and they are read back as the real
// node reads them.
type pictureLocal struct {
	*bookBridgeLocal
	dir string
}

func (l pictureLocal) Images(images []proto.Image) (paths []string, err error) {
	for _, img := range images {
		raw, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			return nil, err
		}
		path := filepath.Join(l.dir, "picture.png")
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, nil
}

func (pictureLocal) Pictures(paths []string) []proto.Image { return orca.Pictures(paths) }

// An Orca chat's waiting messages (#41192) in a real Orca, isolated (docs/operations/testing.md "Isolated Orca runtime
// (#17058)"), with a stand-in for the chat's agent (orcaisotest.ChatAgent): no model, no account, no network. Messages sent
// while the agent works wait and are listed; one is taken back with its picture and two change places; the next goes to
// the agent now, as does one sent for the running turn: into the turn where the agent takes one there, after a stop where
// it does not. What waits goes in at the end of a turn, and after a stop once something else does. Each message reaches the
// agent once, also one sent again, and the chat shows it once.
func TestOrcaIsolatedChatQueue(t *testing.T) {
	for _, tc := range []struct {
		name, agent string
		steers      bool
	}{{"into the running turn", "omp", true}, {"after stopping it", "grok", false}} {
		t.Run(tc.name, func(t *testing.T) {
			const id = "3f0c9a52-1d7e-4b86-a0c4-5e2d8b7f6a19"
			o := orcaisotest.Start(t)
			agent := o.ChatAgent(t, tc.agent, tc.steers)
			if err := o.Client.CreateChat(orcaisotest.Context(t), "persona-"+id, "", "id:"+o.Space, tc.agent, "one", nil, nil); err != nil {
				t.Fatal(err)
			}
			r := runBridgeOn(t, o.Client, pictureLocal{&bookBridgeLocal{book: orca.OpenBook("")}, t.TempDir()}, 50*time.Millisecond)
			within := func(what string, ok func() bool) {
				t.Helper()
				for end := time.Now().Add(20 * time.Second); !ok(); <-time.After(20 * time.Millisecond) {
					if time.Now().After(end) {
						t.Fatalf("no %s; the row is %s with %q waiting, the agent got %q", what, r.row(id).Status, r.row(id).Queued, agent.Got())
					}
				}
			}
			row := func(status string, waits ...string) {
				t.Helper()
				within(status+" row with "+strings.Join(waits, ", ")+" waiting", func() bool {
					return r.row(id).Status == status && slices.Equal(r.row(id).Queued, waits)
				})
			}
			got := func(want ...string) {
				t.Helper()
				within("agent that got "+strings.Join(want, ", "), func() bool { return len(agent.Got()) >= len(want) })
				if all := agent.Got(); !slices.Equal(all, want) {
					t.Fatalf("the agent got %q, want %q", all, want)
				}
			}
			call := func(method string, params map[string]any, want string) {
				t.Helper()
				params["session_id"] = id
				if answer, refused := r.ask(t, method, params); answer != want {
					t.Fatalf("%s %v answers %s %q, want %s", method, params, answer, refused, want)
				}
			}
			send := func(text string, more map[string]any, want string) {
				t.Helper()
				params := map[string]any{"text": text, "client_msg_id": "m-" + text}
				for k, v := range more {
					params[k] = v
				}
				call("session.send", params, want)
			}
			picture := map[string]any{"images": []proto.Image{{Mime: "image/png", Data: isoPicture}}}

			got("one")
			row(proto.StatusWorking)
			send("two", picture, `{"ok":true,"queued":true}`)
			send("two", picture, `{"ok":true,"queued":true}`) // again, as after a lost answer: Orca keeps one
			send("three", picture, `{"ok":true,"queued":true}`)
			send("four", nil, `{"ok":true,"queued":true}`)
			row(proto.StatusWorking, "two", "three", "four")
			call("session.queue.edit", map[string]any{"keep": []int{2, 1}},
				`{"queue":["two","three","four"],"images":[[{"mime":"image/png","data":"`+isoPicture+`"}],[{"mime":"image/png","data":"`+isoPicture+`"}],null]}`)
			row(proto.StatusWorking, "four", "three")
			send("two", picture, `{"ok":true}`) // once more: it was taken back
			call("session.queue.send_now", map[string]any{}, `{"sent":true}`)
			got("one", "four")
			row(proto.StatusWorking, "three")
			send("five", map[string]any{"steer": true}, `{"ok":true}`)
			got("one", "four", "five")
			row(proto.StatusWorking, "three")
			agent.End(t)
			got("one", "four", "five", "three <image>")
			row(proto.StatusWorking)

			send("six", nil, `{"ok":true,"queued":true}`)
			send("seven", nil, `{"ok":true,"queued":true}`)
			row(proto.StatusWorking, "six", "seven")
			call("session.interrupt", map[string]any{}, `{"ok":true}`)
			row(proto.StatusDone, "six", "seven") // Orca holds them until something goes in
			call("session.queue.send_now", map[string]any{}, `{"sent":true}`)
			got("one", "four", "five", "three <image>", "six")
			row(proto.StatusWorking, "seven")
			agent.End(t)
			got("one", "four", "five", "three <image>", "six", "seven")
			agent.End(t)
			row(proto.StatusDone)

			answer, refused := r.ask(t, "session.items", map[string]any{"session_id": id, "limit": 200})
			var page struct {
				Items []proto.Item `json:"items"`
			}
			if err := json.Unmarshal([]byte(answer), &page); err != nil {
				t.Fatalf("%s %q, %v", answer, refused, err)
			}
			var shown []string
			for _, item := range page.Items {
				if item.Role == "user" && item.Text != "" {
					shown = append(shown, item.Text)
				}
			}
			if want := []string{"one", "four", "five", "three", "six", "seven"}; !slices.Equal(shown, want) {
				t.Fatalf("the chat shows %q, want %q", shown, want)
			}
		})
	}
}
