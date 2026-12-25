package proto_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func genValidBoundaryRoot(t *rapid.T) string {
	seg := rapid.StringMatching(`[a-z][a-z0-9_-]{0,8}`)
	kind := rapid.IntRange(0, 3).Draw(t, "root_kind")
	switch kind {
	case 0:
		return "/work/" + seg.Draw(t, "a") + "/" + seg.Draw(t, "b")
	case 1:
		return "/work/" + seg.Draw(t, "a")
	case 2:
		return "~/" + seg.Draw(t, "home_sub")
	default:
		return seg.Draw(t, "rel_a") + "/" + seg.Draw(t, "rel_b")
	}
}

func genValidBoundaryTool(t *rapid.T) string {
	return rapid.StringMatching(`[a-z][a-z0-9_-]{1,16}`).Draw(t, "tool")
}

func genValidBoundaryConstraints(t *rapid.T) *proto.BoundaryConstraints {
	noWrites := rapid.Bool().Draw(t, "no_file_writes")
	noGit := rapid.Bool().Draw(t, "no_git_push_merge")
	noOutward := rapid.Bool().Draw(t, "no_outward_send")
	var roots []string
	if !noWrites {
		n := rapid.IntRange(0, 4).Draw(t, "n_roots")
		for range n {
			roots = append(roots, genValidBoundaryRoot(t))
		}
	}
	nTools := rapid.IntRange(0, 4).Draw(t, "n_tools")
	var tools []string
	for range nTools {
		tools = append(tools, genValidBoundaryTool(t))
	}
	bc := &proto.BoundaryConstraints{
		NoFileWrites:   noWrites,
		NoGitPushMerge: noGit,
		NoOutwardSend:  noOutward,
		WritableRoots:  roots,
		DeniedTools:    tools,
	}
	norm, err := bc.Normalize()
	if err != nil {
		t.Fatalf("generated boundary failed Normalize: %v (%+v)", err, bc)
	}
	return norm
}

func TestBoundaryConstraintsNormalizeIdempotentProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		bc := genValidBoundaryConstraints(t)
		again, err := bc.Normalize()
		if err != nil {
			t.Fatalf("second Normalize failed: %v", err)
		}
		if !bc.Equal(again) {
			t.Fatalf("Normalize not idempotent: %+v vs %+v", bc, again)
		}
		raw, err := json.Marshal(bc)
		if err != nil {
			t.Fatalf("json.Marshal: %v", err)
		}
		var decoded *proto.BoundaryConstraints
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatalf("json.Unmarshal: %v", err)
		}
		if !bc.Equal(decoded) {
			t.Fatalf("JSON round-trip mismatch: %+v vs %+v", bc, decoded)
		}
	})
}

func TestBoundaryConstraintsMergeLatticeProperty(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		a := genValidBoundaryConstraints(t)
		b := genValidBoundaryConstraints(t)

		ab := proto.MergeBoundaryConstraints(a, b)
		ba := proto.MergeBoundaryConstraints(b, a)
		if !ab.Equal(ba) {
			t.Fatalf("Merge not commutative:\n  ab=%+v\n  ba=%+v", ab, ba)
		}

		aa := proto.MergeBoundaryConstraints(a, a)
		if !aa.Equal(a) {
			t.Fatalf("Merge not idempotent: %+v vs %+v", aa, a)
		}

		// Monotonicity: every boolean restriction and denied tool in a or b remains in Merge(a, b).
		if a.Active() {
			if !ab.Active() {
				t.Fatalf("Merge dropped active constraint: a=%+v b=%+v ab=%+v", a, b, ab)
			}
			if a.NoFileWrites && !ab.NoFileWrites {
				t.Fatal("Merge weakened NoFileWrites")
			}
			if a.NoGitPushMerge && !ab.NoGitPushMerge {
				t.Fatal("Merge weakened NoGitPushMerge")
			}
			if a.NoOutwardSend && !ab.NoOutwardSend {
				t.Fatal("Merge weakened NoOutwardSend")
			}
			for _, dt := range a.DeniedTools {
				if !slices.Contains(ab.DeniedTools, dt) {
					t.Fatalf("Merge dropped denied tool %q: %+v", dt, ab.DeniedTools)
				}
			}
		}

		// Merging valid constraints always produces a valid normalized constraint.
		if _, err := ab.Normalize(); err != nil {
			t.Fatalf("Merge produced invalid constraints: %v (%+v)", err, ab)
		}
	})
}
