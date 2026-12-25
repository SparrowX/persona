package db

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// The task's constraints and what a rewind left are written side by side: each comes back in its own field. A put without a rewind
// clears what the last one left, and one without constraints does not lift them.
func TestNodeSessionKeepsConstraintsBesideARewind(t *testing.T) {
	d, ctx := open(t), context.Background()
	limits := &proto.BoundaryConstraints{NoFileWrites: true, NoOutwardSend: true, DeniedTools: []string{"bash"}}
	rewound := NodeSession{Launcher: "claude", Cwd: "workspace", Visitor: true, VisitorProcess: "process", BoundaryConstraints: limits,
		PendingRewindAnchor: "the anchor", PendingRewindCutUUID: "the cut", PendingRewindReset: true,
		PendingRewindCut: json.RawMessage(`{"from":"a","last":"b"}`), RewindCuts: json.RawMessage(`[{"from":"c","last":"d"}]`), RewindHeld: json.RawMessage(`[{"id":"e","text":"held"}]`)}
	plain := NodeSession{Launcher: "claude", Cwd: "workspace", Visitor: true, VisitorProcess: "process"}
	cleared := plain
	cleared.BoundaryConstraints = limits
	for _, step := range []struct {
		name      string
		put, want NodeSession
	}{
		{"both", rewound, rewound},
		{"the rewind is over", cleared, cleared},
		{"rewound again", rewound, rewound},
		{"neither is named", plain, cleared},
	} {
		if err := d.PutNodeSession(ctx, "synthetic-machine", "synthetic-session", step.put); err != nil {
			t.Fatal(step.name, err)
		}
		all, err := d.NodeSessions(ctx, "synthetic-machine")
		if err != nil {
			t.Fatal(step.name, err)
		}
		said := func(s NodeSession) (out map[string]any) {
			raw, err := json.Marshal(NodeSession{Visitor: s.Visitor, VisitorProcess: s.VisitorProcess, BoundaryConstraints: s.BoundaryConstraints,
				PendingRewindAnchor: s.PendingRewindAnchor, PendingRewindCutUUID: s.PendingRewindCutUUID, PendingRewindReset: s.PendingRewindReset,
				PendingRewindCut: s.PendingRewindCut, RewindCuts: s.RewindCuts, RewindHeld: s.RewindHeld})
			if err == nil {
				err = json.Unmarshal(raw, &out)
			}
			if err != nil {
				t.Fatal(step.name, err)
			}
			return out
		}
		if got, want := said(all["synthetic-session"]), said(step.want); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: read back\n%v, want\n%v", step.name, got, want)
		}
	}
}
