package db

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestNodeSessionBoundaryConstraintsJSONAndMerge(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	bc := &proto.BoundaryConstraints{
		NoGitPushMerge: true,
		NoOutwardSend:  true,
		WritableRoots:  []string{"/work/repo/docs"},
		DeniedTools:    []string{"WebFetch"},
	}

	// JSON projection round-trips boundary_constraints identically to state.put / state.load.
	raw, err := json.Marshal(NodeSession{
		Launcher:            "claude",
		Cwd:                 "/work/repo",
		StartedAt:           now,
		BoundaryConstraints: bc,
	})
	if err != nil {
		t.Fatalf("marshal NodeSession: %v", err)
	}
	var decoded NodeSession
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal NodeSession: %v", err)
	}
	if !decoded.BoundaryConstraints.Active() || !decoded.BoundaryConstraints.NoGitPushMerge || !decoded.BoundaryConstraints.NoOutwardSend {
		t.Fatalf("decoded NodeSession lost boundary_constraints: %+v", decoded.BoundaryConstraints)
	}
	if len(decoded.BoundaryConstraints.WritableRoots) != 1 || decoded.BoundaryConstraints.WritableRoots[0] != "/work/repo/docs" {
		t.Fatalf("decoded writable_roots = %+v, want [/work/repo/docs]", decoded.BoundaryConstraints.WritableRoots)
	}

	// MergeNodeSession preserves active constraints when a newer snapshot omits them (e.g. partial put / older node).
	older := NodeSession{Launcher: "claude", Cwd: "/work/repo", StartedAt: now, BoundaryConstraints: bc}
	omittedNewer := NodeSession{Launcher: "claude", Cwd: "/work/repo", StartedAt: now}
	MergeNodeSession(&omittedNewer, older)
	if !omittedNewer.BoundaryConstraints.Active() || !omittedNewer.BoundaryConstraints.NoGitPushMerge || !omittedNewer.BoundaryConstraints.NoOutwardSend {
		t.Fatalf("omitted boundary_constraints wiped persisted constraints: %+v", omittedNewer.BoundaryConstraints)
	}

	// Inactive non-nil struct also latches persisted constraints instead of clearing them.
	inactiveNewer := NodeSession{Launcher: "claude", Cwd: "/work/repo", StartedAt: now, BoundaryConstraints: &proto.BoundaryConstraints{}}
	MergeNodeSession(&inactiveNewer, older)
	if !inactiveNewer.BoundaryConstraints.Active() {
		t.Fatalf("inactive struct wiped persisted boundary_constraints: %+v", inactiveNewer.BoundaryConstraints)
	}

	// Inactive on both sides normalizes to nil.
	bothInactive := NodeSession{Launcher: "claude", Cwd: "/work/repo", StartedAt: now, BoundaryConstraints: &proto.BoundaryConstraints{}}
	MergeNodeSession(&bothInactive, NodeSession{Launcher: "claude", Cwd: "/work/repo", StartedAt: now})
	if bothInactive.BoundaryConstraints != nil {
		t.Fatalf("both inactive should normalize to nil, got %+v", bothInactive.BoundaryConstraints)
	}

	// Tighter incoming constraints replace older constraints cleanly.
	tighter := &proto.BoundaryConstraints{
		NoFileWrites:   true,
		NoGitPushMerge: true,
		NoOutwardSend:  true,
		DeniedTools:    []string{"webfetch", "task_spawn"},
	}
	updatedNewer := NodeSession{Launcher: "claude", Cwd: "/work/repo", StartedAt: now, BoundaryConstraints: tighter}
	MergeNodeSession(&updatedNewer, older)
	if !updatedNewer.BoundaryConstraints.NoFileWrites || len(updatedNewer.BoundaryConstraints.DeniedTools) != 2 {
		t.Fatalf("updated boundary_constraints not preserved: %+v", updatedNewer.BoundaryConstraints)
	}

	// putNodeSessionSQL must project boundary_constraints into settings JSONB and preserve it on NULL updates.
	if !strings.Contains(putNodeSessionSQL, "'boundary_constraints'") {
		t.Fatal("putNodeSessionSQL does not persist boundary_constraints")
	}
}
