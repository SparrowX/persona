package proto

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func TestBoundaryConstraintsNormalizeAndBackwardCompat(t *testing.T) {
	var nilBC *BoundaryConstraints
	if nilBC.Active() {
		t.Fatal("nil BoundaryConstraints must not be active")
	}
	if got, err := nilBC.Normalize(); err != nil || got != nil {
		t.Fatalf("nil.Normalize() = (%+v, %v), want (nil, nil)", got, err)
	}
	empty := &BoundaryConstraints{}
	if empty.Active() {
		t.Fatal("empty BoundaryConstraints must not be active")
	}
	if got, err := empty.Normalize(); err != nil || got != nil {
		t.Fatalf("empty.Normalize() = (%+v, %v), want (nil, nil)", got, err)
	}

	raw, err := json.Marshal(struct {
		OutOfBounds         []string             `json:"out_of_bounds,omitempty"`
		BoundaryConstraints *BoundaryConstraints `json:"boundary_constraints,omitempty"`
	}{
		OutOfBounds: []string{"Do not merge"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "boundary_constraints") {
		t.Fatalf("unset boundary_constraints must be omitted from JSON: %s", raw)
	}

	in := &BoundaryConstraints{
		NoGitPushMerge: true,
		NoOutwardSend:  true,
		WritableRoots:  []string{" /work/repo/sub/ ", "/work/repo/sub", "docs/api"},
		DeniedTools:    []string{" WebFetch ", "mail_send", "webfetch"},
	}
	norm, err := in.Normalize()
	if err != nil {
		t.Fatalf("Normalize valid: %v", err)
	}
	if !norm.Active() {
		t.Fatal("expected normalized constraints to be active")
	}
	if !slices.Equal(norm.WritableRoots, []string{"/work/repo/sub", "docs/api"}) {
		t.Fatalf("WritableRoots = %v, want [/work/repo/sub docs/api]", norm.WritableRoots)
	}
	if !slices.Equal(norm.DeniedTools, []string{"mail_send", "webfetch"}) {
		t.Fatalf("DeniedTools = %v, want [mail_send webfetch]", norm.DeniedTools)
	}
	lines := norm.SummaryLines()
	joined := strings.Join(lines, "\n")
	for _, want := range []string{"no_git_push_merge", "no_outward_send", "writable_roots", "denied_tools"} {
		if !strings.Contains(joined, want) {
			t.Errorf("SummaryLines() missing %q: %v", want, lines)
		}
	}
}

func TestBoundaryConstraintsValidationFailsClosed(t *testing.T) {
	invalidCases := []struct {
		name string
		bc   *BoundaryConstraints
	}{
		{"contradictory_no_file_writes_and_roots", &BoundaryConstraints{NoFileWrites: true, WritableRoots: []string{"/work/repo"}}},
		{"filesystem_root", &BoundaryConstraints{WritableRoots: []string{"/"}}},
		{"home_root_bare", &BoundaryConstraints{WritableRoots: []string{"~"}}},
		{"parent_traversal_relative", &BoundaryConstraints{WritableRoots: []string{"../escape"}}},
		{"parent_traversal_abs", &BoundaryConstraints{WritableRoots: []string{"/work/repo/../../etc"}}},
		{"empty_root_entry", &BoundaryConstraints{WritableRoots: []string{"   "}}},
		{"nul_in_root", &BoundaryConstraints{WritableRoots: []string{"/work/a\x00b"}}},
		{"wildcard_denied_tool", &BoundaryConstraints{DeniedTools: []string{"mail_*"}}},
		{"space_in_denied_tool", &BoundaryConstraints{DeniedTools: []string{"mail send"}}},
		{"empty_denied_tool", &BoundaryConstraints{DeniedTools: []string{""}}},
		{"too_many_roots", &BoundaryConstraints{WritableRoots: make([]string, MaxBoundaryWritableRoots+1)}},
		{"too_many_denied_tools", &BoundaryConstraints{DeniedTools: make([]string, MaxBoundaryDeniedTools+1)}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := tc.bc.Normalize(); err == nil {
				t.Fatalf("expected Normalize error for %+v", tc.bc)
			}
		})
	}
}

func TestMergeBoundaryConstraintsMonotonicNarrowing(t *testing.T) {
	parent := &BoundaryConstraints{
		NoGitPushMerge: true,
		WritableRoots:  []string{"/work/repo"},
		DeniedTools:    []string{"webfetch"},
	}
	childNarrow := &BoundaryConstraints{
		NoOutwardSend: true,
		WritableRoots: []string{"/work/repo/pkg"},
		DeniedTools:   []string{"mail_send"},
	}
	merged := MergeBoundaryConstraints(parent, childNarrow)
	if !merged.NoGitPushMerge || !merged.NoOutwardSend || merged.NoFileWrites {
		t.Fatalf("unexpected flags in merged: %+v", merged)
	}
	if !slices.Equal(merged.WritableRoots, []string{"/work/repo/pkg"}) {
		t.Fatalf("expected narrower child root, got %v", merged.WritableRoots)
	}
	if !slices.Equal(merged.DeniedTools, []string{"mail_send", "webfetch"}) {
		t.Fatalf("expected union of denied tools, got %v", merged.DeniedTools)
	}

	childDisjoint := &BoundaryConstraints{
		WritableRoots: []string{"/other/place"},
	}
	disjointMerged := MergeBoundaryConstraints(parent, childDisjoint)
	if !disjointMerged.NoFileWrites || len(disjointMerged.WritableRoots) != 0 {
		t.Fatalf("disjoint writable_roots must fail closed to NoFileWrites=true, got %+v", disjointMerged)
	}
}
