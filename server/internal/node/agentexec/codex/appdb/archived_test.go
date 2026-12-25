package appdb

import (
	"maps"
	"reflect"
	"testing"
)

func TestMergeArchivedForRealHome(t *testing.T) {
	first := map[string]bool{"a": true}
	second := map[string]bool{"b": true, "a": true}
	entries := []ArchivedEntry{
		{realHome: "/real", archived: first},
		{realHome: "/other", archived: map[string]bool{"z": true}},
		{realHome: "/real", archived: nil},
		{realHome: "/real", archived: second},
	}
	got := MergeArchivedForRealHome("/real", entries)
	if !maps.Equal(got, map[string]bool{"a": true, "b": true}) {
		t.Fatalf("merged = %v", got)
	}

	// The first matching non-empty set is returned aliased to preserve the
	// immutable-cache fast path.
	only := MergeArchivedForRealHome("/real", []ArchivedEntry{{realHome: "/real", archived: first}})
	if reflect.ValueOf(only).Pointer() != reflect.ValueOf(first).Pointer() || len(only) != 1 {
		t.Fatalf("expected aliased first set, got %v", only)
	}
	if got := MergeArchivedForRealHome("/missing", entries); got != nil {
		t.Fatalf("missing home = %v, want nil", got)
	}
}
