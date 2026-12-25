package orcart_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

func TestActivityMarksFollowDeltas(t *testing.T) {
	f := orcarttest.New(t)
	c := &orcart.Client{MetaPath: f.MetaPath, ReadOnly: true}
	var marks orcart.ActivityMarks
	row := orcart.AgentRow{PaneKey: "chat:leaf", StateStartedAt: 100, UpdatedAt: 250}
	next := orcart.AgentRow{PaneKey: row.PaneKey, StateStartedAt: 101}
	refresh := func(reply any, wantRead, wantUnread, wantErr bool) {
		t.Helper()
		f.Handle("agentActivity.marks", func(map[string]any) any { return reply })
		err := marks.Refresh(t.Context(), c)
		if (err != nil) != wantErr || marks.Read(row) != wantRead || marks.MarkedUnread(row) != wantUnread ||
			marks.Read(next) || marks.MarkedUnread(next) {
			t.Fatalf("read %t, manual %t, err %v", marks.Read(row), marks.MarkedUnread(row), err)
		}
	}
	refresh(orcarttest.Params{"epoch": "one", "revision": 0, "reset": true, "marks": orcarttest.Params{
		"acknowledgedAgentsByPaneKey": orcarttest.Params{row.PaneKey: 100}}}, true, false, false)
	refresh(orcarttest.Params{"epoch": "one", "revision": 0, "unchanged": true}, true, false, false)
	refresh(orcarttest.Fail{Code: "runtime_unavailable"}, true, false, true)
	refresh(orcarttest.Params{"epoch": "one", "revision": 1, "marks": orcarttest.Params{
		"acknowledgedAgentsByPaneKey":  orcarttest.Params{row.PaneKey: nil},
		"manuallyUnreadTurnsByPaneKey": orcarttest.Params{row.PaneKey: 100}}}, false, true, false)
	if at := marks.ReadThrough(next); at.UnixMilli() != 100 || !marks.ReadThrough(orcart.AgentRow{PaneKey: "another"}).IsZero() {
		t.Fatalf("a reminder took back that the chat was read: %v", at)
	}
	refresh(orcarttest.Params{"epoch": "two", "revision": 0, "reset": true, "marks": orcarttest.Params{}}, false, false, false)
	calls := f.Params("agentActivity.marks")
	if len(calls) != 5 || len(calls[0]) != 0 || calls[1]["sinceRevision"] != float64(0) || calls[4]["epoch"] != "one" || calls[4]["sinceRevision"] != float64(1) {
		t.Fatalf("mark cursors %v", calls)
	}
	if err := c.MarkActivityRead(t.Context(), row.PaneKey, 100); err == nil || len(f.Params("agentActivity.setRead")) != 0 {
		t.Fatal("read-only client must not change conversation marks")
	}
}
