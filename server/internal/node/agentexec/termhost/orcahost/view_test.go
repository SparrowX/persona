package orcahost

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
)

// When the processes cannot be listed, Orca's own word decides: its agent identity and a live agent row.
func TestOrcaWithoutProcessScan(t *testing.T) {
	v := &orcaView{rows: map[string]orcart.AgentRow{
		"t:a": {PaneKey: "t:a", AgentType: "claude", State: "done", HasLivePty: true},
		"t:b": {PaneKey: "t:b", AgentType: "claude", State: "working"},
	}}
	term := func(leaf, identity string) orcart.Terminal {
		return orcart.Terminal{Handle: "h", TabID: "t", LeafID: leaf, AgentIdentity: identity}
	}
	if a := v.agent(term("a", "claude")); a.Agent != "claude" || a.AgentStatus != proto.StatusDone {
		t.Errorf("a: %+v", a)
	}
	for _, tm := range []orcart.Terminal{term("b", "claude"), term("a", ""), term("c", "claude")} {
		if a := v.agent(tm); a.Agent != "" {
			t.Errorf("%s: an agent %+v", tm.LeafID, a)
		}
	}
	// With the scan, a codex process is codex; its row's state counts only when the row is codex's.
	v = &orcaView{procsKnown: true, procs: map[string][]Process{"t:a": {{pid: 1, agent: "codex"}}},
		rows: map[string]orcart.AgentRow{"t:a": {AgentType: "claude", State: "working"}}}
	if a := v.agent(term("a", "codex")); a.Agent != "codex" || a.AgentStatus != proto.StatusUnknown {
		t.Errorf("codex: %+v", a)
	}
	// The row folds in its subagents (working); the pane's own claude finished its turn.
	row := orcart.AgentRow{AgentType: "claude", State: "working"}
	row.MainAgent = &struct {
		State string `json:"state"`
	}{State: "done"}
	v = &orcaView{procsKnown: true, procs: map[string][]Process{"t:a": {{pid: 1, agent: "claude"}}},
		rows: map[string]orcart.AgentRow{"t:a": row}}
	if a := v.agent(term("a", "claude")); a.AgentStatus != proto.StatusDone {
		t.Errorf("main agent done, children working: %+v", a)
	}
}

// A coordinator's pane is the node's key for it: a terminal this host made that Orca re-keyed since (#5547) is the
// key it was made under. A row naming its own pane, an empty or null field, and an Orca that leaves the field out name
// no coordinator.
func TestOrcaWorkerParentPane(t *testing.T) {
	term := func(tab, leaf string) orcart.Terminal { return orcart.Terminal{Handle: "h", TabID: tab, LeafID: leaf} }
	view := func(rows ...orcart.AgentRow) *orcaView {
		v := &orcaView{procsKnown: true, procs: map[string][]Process{}, rows: map[string]orcart.AgentRow{},
			rekeyed: map[string]string{"tab1:leaf1": "pty:wt@@1"}}
		for _, r := range rows {
			v.rows[r.PaneKey] = r
			v.procs[r.PaneKey] = []Process{{pid: 1, agent: "claude"}}
		}
		return v
	}
	row := func(pane, parent string) orcart.AgentRow {
		return orcart.AgentRow{PaneKey: pane, ParentPaneKey: parent, AgentType: "claude", State: "working"}
	}
	v := view(row("tab2:leaf2", "pty:wt@@1"), row("tab3:leaf3", "tab3:leaf3"), row("tab4:leaf4", "tab2:leaf2"))
	for _, c := range []struct {
		term orcart.Terminal
		want string
	}{
		{term("tab2", "leaf2"), "orca:tab1:leaf1"}, // its coordinator was re-keyed
		{term("tab3", "leaf3"), ""},                // itself
		{term("tab4", "leaf4"), "orca:tab2:leaf2"},
	} {
		if a := v.agent(c.term); a.Agent != "claude" || a.ParentPaneID != c.want {
			t.Errorf("%s: ParentPaneID %q, want %q (%+v)", c.term.PaneKey(), a.ParentPaneID, c.want, a)
		}
	}
	for _, raw := range []string{
		`{"paneKey":"tab5:leaf5","agentType":"claude","state":"working"}`, // an Orca before the field
		`{"paneKey":"tab5:leaf5","parentPaneKey":null,"agentType":"claude","state":"working"}`,
		`{"paneKey":"tab5:leaf5","parentPaneKey":"","agentType":"claude","state":"working"}`,
	} {
		var r orcart.AgentRow
		if err := json.Unmarshal([]byte(raw), &r); err != nil {
			t.Fatal(err)
		}
		if a := view(r).agent(term("tab5", "leaf5")); a.Agent != "claude" || a.ParentPaneID != "" {
			t.Errorf("%s: ParentPaneID %q", raw, a.ParentPaneID)
		}
	}
}

// #3828: a row blocked by a subagent waiting on the user is blocked, though its main agent works on (it waits for the
// subagent) or has settled: the pane needs the user. A row working only because of its background subagents is not.
func TestOrcaSubagentWaitingNeedsYou(t *testing.T) {
	term := orcart.Terminal{Handle: "h", TabID: "t", LeafID: "a", AgentIdentity: "claude"}
	for _, c := range []struct{ row, main, want string }{
		{"blocked", "working", proto.StatusBlocked},
		{"waiting", "done", proto.StatusBlocked},
		{"working", "done", proto.StatusDone},
		{"blocked", "", proto.StatusBlocked},
	} {
		row := orcart.AgentRow{AgentType: "claude", State: c.row}
		if c.main != "" {
			row.MainAgent = &struct {
				State string `json:"state"`
			}{State: c.main}
		}
		v := &orcaView{procsKnown: true, procs: map[string][]Process{"t:a": {{pid: 1, agent: "claude"}}},
			rows: map[string]orcart.AgentRow{"t:a": row}}
		if a := v.agent(term); a.AgentStatus != c.want {
			t.Errorf("row %s, main %s: %s, want %s", c.row, c.main, a.AgentStatus, c.want)
		}

	}
}

// A folder workspace is called what it is called in Orca, in the layout and in the catalog; a Git worktree by its branch,
// whatever Orca's sidebar shows for it. A read of the workspaces that fails changes no name.
func TestOrcaSpaceNames(t *testing.T) {
	const folder = "/home/example/.orca/bots/bot-2"
	o := orcarttest.New(t)
	bot := orcarttest.Worktree("folder:b", folder, "")
	bot["workspaceKind"], bot["displayName"], bot["bot"], bot["botHome"] = "folder-workspace", "Ελεγκτής", "Ελεγκτής", true
	git := orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x")
	git["workspaceKind"], git["displayName"] = "git", "Login work"
	project := orcarttest.Worktree("notes::/home/example/notes", "/home/example/notes", "") // a folder project's own row
	project["workspaceKind"], project["displayName"] = "git", "All my notes"
	o.SetWorktrees(bot, git, project)
	o.SetTerminals(orcarttest.Terminal("term_1", "tab1", "leaf1", "folder:b", folder, "", "zsh", ""),
		orcarttest.Terminal("term_2", "tab2", "leaf2", "repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x", "zsh", ""))
	h := testHost(o)
	labels := func(spaces []host.Space) map[string]string {
		out := map[string]string{}
		for _, s := range spaces {
			out[s.ID] = s.Label
		}
		return out
	}
	want := map[string]string{"folder:b": "Ελεγκτής", "repo::" + orcaCwd: "feature-x", "notes::/home/example/notes": "notes"}
	catalog, err := h.Spaces(t.Context())
	if err != nil || !maps.Equal(labels(catalog), want) {
		t.Fatalf("catalog %v %v, want %v", labels(catalog), err, want)
	}
	layout, err := h.Snapshot(t.Context())
	if err != nil || !maps.Equal(labels(layout.Spaces), want) {
		t.Fatalf("layout %v %v, want %v", labels(layout.Spaces), err, want)
	}
	o.Handle("worktree.ps", func(orcarttest.Params) any { return orcarttest.Fail{Code: "runtime_busy"} })
	delete(want, "notes::/home/example/notes") // only the terminals' workspaces are known now
	if layout, err = h.Snapshot(t.Context()); err != nil || !maps.Equal(labels(layout.Spaces), want) {
		t.Fatalf("layout without the worktrees %v %v, want %v", labels(layout.Spaces), err, want)
	}
}

// A folder workspace is its own folder's, whatever it is called, and no other's, though it has that folder's name; any
// other workspace is the folder's it is named after.
func TestStandsForFolder(t *testing.T) {
	for _, c := range []struct {
		kind, label, cwd, base string
		want                   bool
	}{
		{"folder-workspace", "Week notes", "/home/example/notes", "notes", true},
		{"folder-workspace", "app", "/home/example/.orca/bots/bot", "app", false},
		{"git", "app", "/w/app", "app", true},
		{"git", "feature-x", "/w/app", "app", false},
		{"", "app", "/w/other", "app", true}, // another engine's: by its name alone
	} {
		if got := StandsForFolder(host.Space{WorkspaceKind: c.kind, Label: c.label, Cwd: c.cwd}, c.base); got != c.want {
			t.Errorf("%+v: %v", c, got)
		}
	}
}

// A worktree on one of Orca's SSH targets is that computer's: it is neither a space of this one's layout nor in its
// workspace catalog, so nothing offers a local action on it.
func TestOrcaLeavesSSHTargetWorktreesOut(t *testing.T) {
	o := orcarttest.New(t)
	local := orcarttest.Worktree("repo::"+orcaCwd, orcaCwd, "refs/heads/feature-x")
	local["hostId"] = "local"
	remote := orcarttest.Worktree("repo::/srv/remote", "/srv/remote", "refs/heads/main")
	remote["hostId"] = "ssh-test-host"
	o.SetWorktrees(local, remote)
	var h host.Host = testHost(o)
	l, err := h.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ids := func(spaces []host.Space) []string {
		var out []string
		for _, s := range spaces {
			out = append(out, s.ID)
		}
		return out
	}
	if got := ids(l.Spaces); !slices.Equal(got, []string{"repo::" + orcaCwd}) {
		t.Fatalf("layout spaces %v", got)
	}
	spaces, err := h.(host.SpaceLister).Spaces(context.Background())
	if err != nil || !slices.Equal(ids(spaces), []string{"repo::" + orcaCwd}) {
		t.Fatalf("catalog spaces %v %v", ids(spaces), err)
	}
}
