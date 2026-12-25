package proto

import (
	"reflect"
	"testing"
)

func TestWithConfiguredTakesTheUsersHomesOutOfDiscovery(t *testing.T) {
	kept := CodexConfig{Homes: []string{"/a", "/b", "/c"}, AutoHomes: []string{"/a", "/b", "/c"},
		Servers: []CodexServer{{ID: "one", Home: "/a", Endpoint: "old"}}}
	got := kept.WithConfigured([]string{"/b", "/d"}, []CodexServer{{ID: "one", Home: "/c", Endpoint: "new"}, {ID: "two", Home: "/e"}})
	want := CodexConfig{Homes: []string{"/a", "/b", "/c", "/d"}, AutoHomes: []string{"/a"},
		Servers: []CodexServer{{ID: "one", Home: "/c", Endpoint: "new"}, {ID: "two", Home: "/e"}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if blocked := PruneCodexConfigForBlocked(got, "/home/me", []string{"/a"}); len(blocked.AutoHomes) != 0 {
		t.Fatalf("a blocked home is still marked: %v", blocked.AutoHomes)
	}
}
