package sessioncache

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

var bookedAt = time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)

// in is session id in workspace space, which is called name.
func in(id, space, name string) proto.Session {
	return proto.Session{SessionID: id, SpaceKind: "orca", SpaceID: space, SpaceName: name}
}

func with(s proto.Session, change func(*proto.Session)) proto.Session { change(&s); return s }

// restarted is b in the next hub process.
func restarted(t rapid.TB, b *SpaceBook) *SpaceBook {
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	next := new(SpaceBook)
	if err := json.Unmarshal(raw, next); err != nil {
		t.Fatalf("does not read: %v: %s", err, raw)
	}
	return next
}

// listed takes lists in turn and gives what each of them said was renamed, as "old→new" ("" for a list that said nothing).
// With restarts another hub process takes each of them.
func listed(t *testing.T, restarts bool, lists ...[]proto.Session) []string {
	b, out := new(SpaceBook), make([]string, len(lists))
	for i, list := range lists {
		if restarts {
			b = restarted(t, b)
		}
		var said []string
		for _, r := range b.Take("studio", list, bookedAt.Add(time.Duration(i)*time.Minute)) {
			if r.MachineID != "studio" {
				said = append(said, r.MachineID+"!")
			}
			said = append(said, r.Old+"→"+r.New)
		}
		out[i] = strings.Join(said, " ")
	}
	return out
}

func TestSpaceBookKnowsARenamedWorkspace(t *testing.T) {
	home := func(s *proto.Session) { s.SpaceRole = proto.SessionSpaceHome }
	archived := func(s *proto.Session) { s.Archived = true }
	herdr, app := func(s *proto.Session) { s.SpaceKind = "herdr" }, func(s *proto.Session) { s.SpaceKind = "codex_app" }
	type list = []proto.Session
	for _, c := range []struct {
		name  string
		lists []list
		want  []string // what each list says; those left out say nothing
	}{
		{"renamed", []list{{in("s1", "w1", "bot-2")}, {in("s1", "w1", "Research")}}, []string{"", "bot-2→Research"}},
		{"said once", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "b")}, {in("s1", "w1", "b")}, {in("s1", "w1", "b"), in("s2", "w1", "b")}}, []string{"", "a→b"}},
		{"renamed back", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "b")}, {in("s1", "w1", "a")}}, []string{"", "a→b", "b→a"}},
		{"one of its sessions is enough", []list{{in("s1", "w1", "a"), in("s2", "w1", "a")}, {in("s2", "w1", "b"), in("s3", "w1", "b")}}, []string{"", "a→b"}},
		{"sessions of several kinds are in it", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "a"), app)}, {with(in("s2", "w1", "b"), app), in("s1", "w1", "b")}}, []string{"", "a→b"}},
		{"two hosts use one id", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "b"), herdr)}, {with(in("s2", "w1", "b"), herdr), in("s1", "w1", "c")}}, []string{"", "a→c"}},
		{"several at once, in the list's order", []list{{in("s1", "w1", "a"), in("s2", "w2", "b"), in("s3", "w3", "c")}, {in("s3", "w3", "z"), in("s2", "w2", "b"), in("s1", "w1", "x")}}, []string{"", "c→z a→x"}},

		{"first list", []list{{in("s1", "w1", "a")}}, nil},
		{"nothing listed, ever", []list{nil, {}, nil}, nil},
		{"same workspace, other sessions and order", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s3", "w2", "b"), in("s1", "w1", "a")}}, nil},
		{"two workspaces swap names", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w1", "b"), in("s2", "w2", "a")}}, nil},
		{"a session moved to another workspace", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w2", "b"), in("s2", "w2", "b")}}, nil},
		{"a session moved to a new workspace", []list{{in("s1", "w1", "a")}, {in("s1", "w2", "b")}}, nil},
		{"the host gave the id to another workspace", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s2", "w1", "b")}}, nil},
		{"and a session of the first is opened there later", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s2", "w1", "b")}, {in("s2", "w1", "b"), in("s1", "w1", "b")}}, nil},
		{"a session moved to another host with that id", []list{{in("s1", "w1", "a")}, {with(in("s1", "w1", "b"), herdr)}}, nil},
		{"another workspace still has the old name", []list{{in("s1", "w1", "main"), in("s2", "w2", "main")}, {in("s1", "w1", "fix"), in("s2", "w2", "main")}}, nil},
		{"and it stays that way when that one goes", []list{{in("s1", "w1", "main"), in("s2", "w2", "main")}, {in("s1", "w1", "fix"), in("s2", "w2", "main")}, {in("s1", "w1", "fix")}}, nil},
		{"two that share a name get new ones: the first takes along what is kept by it", []list{{in("s1", "w1", "a"), in("s2", "w2", "a")}, {in("s2", "w2", "c"), in("s1", "w1", "b")}}, []string{"", "a→c a→b"}},
		{"the home space has the old name", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "b"), with(in("s2", "w0", "a"), home)}}, nil},
		// The next seven are from TestRapidSpaceBookKeepsWhatPeopleChose and TestRapidSpaceBookKindsDoNotMatter: each was a fault.
		{"one comes back as another that had its name since is renamed", []list{{in("s1", "w1", "a"), in("s2", "w2", "a")}, {in("s2", "w2", "a")}, {in("s1", "w1", "b"), in("s2", "w2", "c")}}, []string{"", "", "a→c"}},
		{"a session of a silent host turns up in the renamed one", []list{{in("s1", "w1", "a"), with(in("s2", "w2", "b"), herdr)}, {in("s1", "w1", "b"), in("s2", "w1", "b")}}, []string{"", "a→b"}},
		{"one closed while another host answered again", []list{{in("s1", "w1", "a"), with(in("s2", "w2", "b"), herdr), in("s3", "w3", "b")}, {in("s1", "w1", "a"), in("s3", "w3", "b")},
			{in("s1", "w1", "a"), with(in("s2", "w2", "b"), herdr)}, {with(in("s2", "w2", "c"), herdr)}}, []string{"", "", "", "b→c"}},
		{"a host that does not answer had closed the one with the new name", []list{{in("s1", "w1", "a"), with(in("s2", "w2", "b"), herdr), with(in("s3", "w3", "k"), herdr)},
			{in("s1", "w1", "a"), with(in("s3", "w3", "k"), herdr)}, {in("s1", "w1", "b")}}, []string{"", "", "a→b"}},
		{"a host that has not answered has a workspace with the old name", []list{{in("s1", "w1", "a"), with(in("s2", "w2", "a"), herdr)}, {in("s1", "w1", "b")}, {in("s1", "w1", "b"), with(in("s2", "w2", "a"), herdr)}}, nil},
		{"a host that has not answered has a workspace with the new name", []list{{in("s1", "w1", "a"), with(in("s2", "w2", "b"), herdr)}, {in("s1", "w1", "b")}}, nil},
		{"a session that had left is opened in another workspace with that id", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "a"), app), in("s3", "w3", "k"), with(in("s4", "w4", "l"), app)},
			{in("s1", "w1", "a"), in("s3", "w3", "k"), with(in("s4", "w4", "l"), app)}, {with(in("s2", "w1", "b"), app), in("s3", "w3", "k"), with(in("s4", "w4", "l"), app)}}, nil},
		{"another workspace has the new name already", []list{{in("s1", "w1", "fix"), in("s2", "w2", "main")}, {in("s1", "w1", "main"), in("s2", "w2", "main")}}, nil},
		{"two get one new name", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w1", "x"), in("s2", "w2", "x")}}, nil},
		{"the next name is another's old one", []list{{in("s1", "w1", "a"), in("s2", "w2", "b")}, {in("s1", "w1", "b"), in("s2", "w2", "c")}}, []string{"", "a→b"}},

		{"the home space", []list{{with(in("s1", "w0", "~"), home)}, {with(in("s1", "w0", "Persona ~/"), home)}}, nil},
		{"becomes the home space", []list{{in("s1", "w0", "a")}, {with(in("s1", "w0", "b"), home)}}, nil},
		{"no longer the home space", []list{{with(in("s1", "w0", "a"), home)}, {in("s1", "w0", "b")}}, nil},
		{"archived rows are from before", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "a"), archived)}, {in("s1", "w1", "b"), with(in("s2", "w1", "a"), archived)}}, []string{"", "a→b"}},
		{"only an archived row is left", []list{{in("s1", "w1", "a")}, {with(in("s1", "w1", "b"), archived)}}, nil},

		{"an empty list between", []list{{in("s1", "w1", "a")}, {}, {in("s1", "w1", "b")}}, []string{"", "", "a→b"}},
		{"a list without that host between", []list{{in("s1", "w1", "a"), in("s2", "w2", "k")}, {in("s2", "w2", "k")}, {in("s2", "w2", "k"), in("s1", "w1", "b")}}, []string{"", "", "a→b"}},
		{"a list with only what another app has in it between", []list{{in("s1", "w1", "a")}, {with(in("s2", "w1", "b"), app)}, {in("s1", "w1", "b"), with(in("s2", "w1", "b"), app)}}, []string{"", "", "a→b"}},
		{"another app answers after its workspace was renamed", []list{{in("s1", "w1", "a"), with(in("s2", "w1", "a"), app)}, {in("s1", "w1", "b")}, {in("s1", "w1", "b"), with(in("s2", "w1", "b"), app)}}, []string{"", "a→b", ""}},
		{"a list without its names between", []list{{in("s1", "w1", "a")}, {in("s1", "w1", "")}, {in("s1", "", "")}, {in("s1", "w1", "b")}}, []string{"", "", "", "a→b"}},
		{"half of it is behind", []list{{in("s1", "w1", "a"), in("s2", "w1", "a")}, {in("s1", "w1", "b"), in("s2", "w1", "a")}, {in("s1", "w1", "b")}}, []string{"", "", "a→b"}},
		{"half of it is behind, for good", []list{{in("s1", "w1", "a"), in("s2", "w1", "a")}, {in("s1", "w1", "b"), in("s2", "w1", "a")}, {in("s2", "w1", "a"), in("s1", "w1", "b")}}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			want := make([]string, len(c.lists))
			copy(want, c.want)
			for _, restarts := range []bool{false, true} {
				if got := listed(t, restarts, c.lists...); !slices.Equal(got, want) {
					t.Fatalf("restarts %v: got %q, want %q", restarts, got, want)
				}
			}
		})
	}
}

// Each computer's workspaces are its own, however alike their ids and names are.
func TestSpaceBookKeepsComputersApart(t *testing.T) {
	var b SpaceBook
	a, c := []proto.Session{in("s1", "w1", "a")}, []proto.Session{in("s1", "w1", "b")}
	b.Take("studio", a, bookedAt)
	if got := b.Take("mini", c, bookedAt); got != nil {
		t.Fatalf("another computer's: %v", got)
	}
	want := []assistantwire.TodoSpaceRenamed{{MachineID: "studio", Old: "a", New: "b"}}
	if got := b.Take("studio", c, bookedAt); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// The next hub process goes on where this one stopped: the workspaces of a computer that is away, and those the last list did not show,
// are in the record too.
func TestSpaceBookGoesToTheNextProcess(t *testing.T) {
	var b SpaceBook
	was := []proto.Session{in("s1", "w1", "a"), in("s2", "w2", "k"), with(in("s3", "w1", "h"), func(s *proto.Session) { s.SpaceKind = "herdr" })}
	b.Take("studio", was, bookedAt)
	b.Take("studio", was[1:2], bookedAt)
	b.Take("mini", []proto.Session{in("s1", "w1", "m")}, bookedAt)
	raw, err := json.Marshal(&b)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := json.Marshal(&b); string(again) != string(raw) {
		t.Fatalf("not the same each time:\n%s\n%s", raw, again)
	}
	var next SpaceBook
	if err := json.Unmarshal(raw, &next); err != nil {
		t.Fatal(err)
	}
	now := []proto.Session{in("s1", "w1", "b"), in("s2", "w2", "k"), with(in("s3", "w1", "i"), func(s *proto.Session) { s.SpaceKind = "herdr" })}
	want := []assistantwire.TodoSpaceRenamed{{MachineID: "studio", Old: "a", New: "b"}, {MachineID: "studio", Old: "h", New: "i"}}
	if got := next.Take("studio", now, bookedAt.Add(24*time.Hour)); !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v (record %s)", got, want, raw)
	}
	if got := next.Take("mini", []proto.Session{in("s1", "w1", "n")}, bookedAt); len(got) != 1 || got[0].Old != "m" {
		t.Fatalf("the other computer's: %v", got)
	}
	// A record without it (an older hub's) or one that does not read leaves the book as it is.
	if json.Unmarshal([]byte(`{"studio":7}`), &next) == nil {
		t.Fatal("a record of another shape reads")
	}
	if got := next.Take("studio", []proto.Session{in("s1", "w1", "c")}, bookedAt); len(got) != 1 {
		t.Fatalf("after a record that does not read: %v", got)
	}
}

// What no list shows any more is forgotten in the end, and only then: a session's workspace, by which that would still be
// known when it is back, and the names of a host that says nothing any more, which nobody else could go by.
func TestSpaceBookForgetsWhatIsGone(t *testing.T) {
	herdr := func(s *proto.Session) { s.SpaceKind = "herdr" }
	k, other := in("s2", "w2", "k"), with(in("s3", "w3", "b"), herdr)
	for _, c := range []struct {
		name           string
		was, left, now []proto.Session
		early, late    int // what the last list says a little before the time is up, and after
	}{
		{"its session is back", []proto.Session{in("s1", "w1", "a"), k}, []proto.Session{k}, []proto.Session{in("s1", "w1", "b")}, 1, 0},
		{"its computer has listed nothing", []proto.Session{in("s1", "w1", "a")}, nil, []proto.Session{in("s1", "w1", "b")}, 1, 0},
		{"a host that says nothing has the name", []proto.Session{in("s1", "w1", "a"), other}, []proto.Session{in("s1", "w1", "a")}, []proto.Session{in("s1", "w1", "b")}, 0, 1},
	} {
		for want, after := range map[*int]time.Duration{&c.early: placeMemory - time.Hour, &c.late: placeMemory + time.Hour} {
			for i := range 4 { // with another list by then, or this one is the first that says something new; with a restart, or without
				b, between, restart := new(SpaceBook), i&1 == 0, i&2 == 0
				b.Take("studio", c.was, bookedAt)
				if restart {
					b = restarted(t, b)
				}
				b.Take("studio", c.left, bookedAt)
				if between {
					b.Take("studio", append(slices.Clone(c.left), in("s4", "w4", "z")), bookedAt.Add(after))
				}
				if got := b.Take("studio", c.now, bookedAt.Add(after)); len(got) != *want {
					t.Errorf("%s, %v later, a list between %v, a restart %v: %v, want %d", c.name, after, between, restart, got, *want)
				}
			}
		}
	}
}

// The renames are carried over one after the other, off the caller's goroutine, and one that fails holds the next ones back until it is
// done or given up.
func TestSpaceBookCarriesOverInOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var b SpaceBook
		var done []string
		fail := map[string]int{"b": 2, "c": 99} // how often each fails first
		returned := make(chan struct{})         // once CarryOver has, each time: it would never on the caller's goroutine
		carry := func(r assistantwire.TodoSpaceRenamed) bool {
			<-returned
			done = append(done, r.Old)
			fail[r.Old]--
			return fail[r.Old] < 0
		}
		rename := func(olds ...string) (out []assistantwire.TodoSpaceRenamed) {
			for _, old := range olds {
				out = append(out, assistantwire.TodoSpaceRenamed{MachineID: "studio", Old: old, New: old + "2"})
			}
			return out
		}
		start := time.Now()
		b.CarryOver(rename("a", "b"), carry, time.Second, 4)
		b.CarryOver(nil, carry, time.Second, 4)
		b.CarryOver(rename("c"), carry, time.Second, 4)
		b.CarryOver(rename("d"), carry, time.Second, 4)
		close(returned)
		<-b.carried
		if got, want := strings.Join(done, ""), "a"+"bbb"+"cccc"+"d"; got != want || time.Since(start) != 5*time.Second {
			t.Fatalf("carried %s in %v, want %s in 5s", got, time.Since(start), want)
		}
	})
}

// The name the rename route starts from: a session in the workspace says it, or else a runtime session of it.
func TestSpaceNameOf(t *testing.T) {
	runtime := func(id, workspace, name string) proto.Session {
		return proto.Session{SessionID: id, SourceKind: "runtime", SpaceID: "p", WorkspaceID: workspace, SpaceName: name}
	}
	list := []proto.Session{in("s0", "w1", ""), runtime("r0", "wks", ""), runtime("r1", "wks", "project"), runtime("r2", "wks", "later"), in("s1", "w1", "a"), in("s2", "w1", "b"),
		{SessionID: "s3", WorkspaceID: "pane", SpaceName: "c"}, in("s4", "wks2", "d"), runtime("r3", "wks2", "e")}
	for id, want := range map[string]string{"w1": "a", "p": "project", "wks": "project", "pane": "", "wks2": "d", "none": ""} {
		if got := SpaceNameOf(list, id); got != want {
			t.Errorf("%s is called %q, want %q", id, got, want)
		}
	}
}
