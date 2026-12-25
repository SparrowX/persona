//go:build !windows

package rewindtest_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node"
)

const machine = "test-box"

// managerHub is the hub of a manager that needs nothing of it.
type managerHub struct{}

func (managerHub) Call(_ context.Context, _ string, _, out any) error {
	return json.Unmarshal([]byte(`{}`), out)
}
func (managerHub) Notify(string, any) error { return nil }

// managed is the manager's way to the node.
type managed struct{ d *devices.Devices }

func (m managed) Call(ctx context.Context, method string, params, out any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	answer, err := m.d.CallNode(ctx, machine, method, raw)
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(answer, out)
}

// newManagedComputer is a computer whose hub is the manager's own device code on a real store: what a node asks it to keep goes
// through db.NodeSession and PostgreSQL, and only what comes back from there is what its next life knows.
func newManagedComputer(t *testing.T, lines []any) *computer {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	return newComputerOn(t, store, lines)
}

// startManaged starts the manager and, on its first connection, the node. Both end with stop.
func (c *computer) startManaged() {
	c.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	if len(c.saved()) == 0 {
		if err := c.store.PutNodeSession(ctx, machine, conversation, db.NodeSession{Launcher: "claude", Cwd: identity.AssistantDir(c.home), OriginKnown: true, StartedAt: time.Now()}); err != nil {
			c.t.Fatal(err)
		}
	}
	n, err := node.New("test")
	if err != nil {
		c.t.Fatal(err)
	}
	var nodes sync.WaitGroup
	ready := make(chan struct{})
	connected := sync.OnceFunc(func() { close(ready) })
	states := c.states
	if states == nil {
		states = c.store
	}
	d := devices.New(devices.Options{
		Store: states, Hub: managerHub{}, ManagerID: "assistant",
		Answer: func(ctx context.Context, _, method string, params json.RawMessage) (any, bool, error) {
			c.mu.Lock()
			own := c.manager
			c.mu.Unlock()
			if own != nil {
				if out, handled, err := own(ctx, method, params); handled {
					return out, true, err
				}
			}
			out, err := c.answer(ctx, method, params)
			return out, true, err
		},
		Event:       func(_, event string, params json.RawMessage) bool { c.saw(event, params); return false },
		OnConnected: func(string) { connected() },
		DialNode: func(string) func(context.Context) (net.Conn, error) {
			return func(context.Context) (net.Conn, error) {
				ours, its := net.Pipe()
				nodes.Go(func() { _ = n.Serve(ctx, its, its, nil); _ = its.Close() })
				return ours, nil
			}
		},
	})
	raw, _ := json.Marshal(devices.MachineConfig{ID: machine, Kind: "local"})
	d.Configure(devicewire.Config{Machines: []json.RawMessage{raw}})
	ran := make(chan struct{})
	go func() { defer close(ran); _ = d.Run(ctx) }()
	c.stop = sync.OnceFunc(func() { cancel(); <-ran; nodes.Wait() })
	c.remote = managed{d}
	select {
	case <-ready:
	case <-time.After(30 * time.Second):
		c.t.Fatal("the node did not connect")
	}
}

// saved is what the store gives a node that starts.
func (c *computer) saved() map[string]db.NodeSession {
	c.t.Helper()
	rows, err := c.store.NodeSessions(context.Background(), machine)
	if err != nil {
		c.t.Fatal(err)
	}
	return rows
}

// A rewind outlives the node: the turn it left out stays out in its next life, before and after the message that goes on from it.
func TestTheManagerKeepsARewind(t *testing.T) {
	c := newManagedComputer(t, sourced())
	left := []string{"own", "ownA", "sup", "supA"}
	if _, err := c.rewind("rel", false, c.preview("rel").Boundary); err != nil {
		t.Fatal(err)
	}
	c.shows("rewound", left...)
	c.restart()
	c.shows("after a restart", left...)
	c.send("go on")
	c.until("the next message", func() bool { return len(c.taken()) == 1 && len(c.lines()) == len(left)+2 })
	if starts := c.starts(); argAfter(starts[len(starts)-1], "--resume-session-at") != "supA" {
		t.Fatalf("starts %v", starts)
	}
	all := c.lines()
	c.restart()
	c.shows("after the next message and a restart", all...)
}

// So do the messages it took back: a node that ends before they went in sends them in its next life, in order and ahead of a newer one.
func TestTheManagerKeepsHeldMessages(t *testing.T) {
	c := runningOn(newManagedComputer(t, sourced()), "the first one", "the second one")
	release := c.hold()
	defer release()
	if _, err := c.rewind("sch", true, c.preview("sch").Boundary); err != nil {
		t.Fatal(err)
	}
	c.stop()
	release()
	c.stays("nothing sent without a connection", func() bool { return len(c.taken()) == 1 })
	c.start()
	c.call("assistant.send", newer, nil)
	c.got("the running question", "the first one", "the second one", "a newer one")
	if starts := c.starts(); argAfter(starts[len(starts)-1], "--resume-session-at") != "relA" {
		t.Fatalf("starts %v", starts)
	}
	c.restart()
	c.call("assistant.send", map[string]any{"session_id": conversation, "launcher": "claude", "text": "the last one", "origin_known": true}, nil)
	c.got("the running question", "the first one", "the second one", "a newer one", "the last one")
}
