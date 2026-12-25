package db

import (
	"context"
	"encoding/json"
	"testing"
)

// What a rewind left is stored with the session, as the node put it: the messages with whatever was typed, less the NUL that
// PostgreSQL takes in no text. A later put without it, by which the node says that it is settled, clears it, also when the writer
// folds the two into one.
func TestNodeRewindIsPersisted(t *testing.T) {
	d, ctx := open(t), context.Background()
	state := func(raw string) (s NodeSession) {
		t.Helper()
		if err := json.Unmarshal([]byte(raw), &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	keys := []string{"pending_rewind_anchor", "pending_rewind_cut_uuid", "pending_rewind_reset", "pending_rewind_cut", "rewind_cuts", "rewind_held"}
	stored := func(s NodeSession) map[string]any {
		t.Helper()
		if err := d.PutNodeSession(ctx, "machine", "session", s); err != nil {
			t.Fatal(err)
		}
		rows, err := d.NodeSessions(ctx, "machine")
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(rows["session"])
		all, out := map[string]any{}, map[string]any{}
		_ = json.Unmarshal(raw, &all)
		for _, k := range keys {
			if v, ok := all[k]; ok {
				out[k] = v
			}
		}
		return out
	}
	pending := state(`{"launcher":"claude","cwd":"/tmp/assistant","pending_rewind_anchor":"a1","pending_rewind_cut_uuid":"u2","pending_rewind_reset":true,
		"pending_rewind_cut":{"from":"u2","last":"a3","keep":true},"rewind_cuts":[{"from":"u7","last":"a8","keep":true}],
		"rewind_held":[{"text":"one\u0000 \"two\"","images":[{"mime":"image/png","data":"AAAA"}],"failed_at":7}]}`)
	settled := state(`{"launcher":"claude","cwd":"/tmp/assistant"}`)
	got, _ := json.Marshal(stored(pending))
	want := `{"pending_rewind_anchor":"a1","pending_rewind_cut":{"from":"u2","keep":true,"last":"a3"},"pending_rewind_cut_uuid":"u2","pending_rewind_reset":true,` +
		`"rewind_cuts":[{"from":"u7","keep":true,"last":"a8"}],"rewind_held":[{"failed_at":7,"images":[{"data":"AAAA","mime":"image/png"}],"text":"one \"two\""}]}`
	if string(got) != want {
		t.Fatalf("stored %s\nwant   %s", got, want)
	}
	if left := stored(settled); len(left) != 0 {
		t.Fatalf("after it was settled: %v", left)
	}
	stored(pending)
	MergeNodeSession(&settled, pending)
	if left := stored(settled); len(left) != 0 {
		t.Fatalf("settled in one write with it: %v", left)
	}
}
