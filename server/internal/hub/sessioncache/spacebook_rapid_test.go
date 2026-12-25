package sessioncache

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	modelHosts = []string{"orca", "herdr"}
	modelNames = []string{"a", "b", "c", "d"}
	modelIDs   = []string{"w1", "w2", "w3"}
)

// modelSpace is a workspace as it really is. The code only sees rows, so it cannot know which is which.
type modelSpace struct {
	host, id, name string
	sessions       []string
	called         map[string]bool // the names lists have shown it under
	shown          int             // the last list that showed it
}

// asListed is what a list said of a workspace: its name (while part of its rows were behind the old one, and also the
// new) and the sessions that lists have had in it under that name. silent is since when its host says nothing.
type asListed struct {
	name, also string
	sessions   []string
	silent     time.Time
}

// modelComputer is a computer with its workspaces. known is what the lists say is there: each host's as the last list
// with anything of that host showed them, while a session listed in it has not turned up elsewhere, for as long as the
// code remembers them.
type modelComputer struct {
	name   string
	spaces []*modelSpace
	known  map[*modelSpace]asListed
	ended  []string // sessions that can be resumed
	lists  int
	last   map[string]lastListed
}

// lastListed is where a session was listed last, and when.
type lastListed struct {
	space *modelSpace
	id    string
	list  int
}

func newComputer(name string) *modelComputer {
	return &modelComputer{name: name, known: map[*modelSpace]asListed{}, last: map[string]lastListed{}}
}

// A failing case prints what was drawn: computers and workspaces by name, not by address.
func (s *modelSpace) GoString() string    { return fmt.Sprintf("%s %q %v", s.id, s.name, s.sessions) }
func (c *modelComputer) GoString() string { return c.name }

// modelHub is the real code (the book, and the saved pins and mutes through RenamePreferenceSpace) beside a book that
// is never handed over to another process.
type modelHub struct {
	book, stayed *SpaceBook
	pins, mutes  httpauth.PreferencePins
	now          time.Time
	sessions     int
}

func (h *modelHub) carry(r assistantwire.TodoSpaceRenamed) bool {
	read := func(p *httpauth.PreferencePins) func(context.Context) (httpauth.PreferencePins, bool) {
		return func(context.Context) (httpauth.PreferencePins, bool) { return *p, true }
	}
	save := func(p *httpauth.PreferencePins) func(context.Context, httpauth.PreferencePins) error {
		return func(_ context.Context, next httpauth.PreferencePins) error { *p = next; return nil }
	}
	return httpauth.RenamePreferenceSpace(context.Background(), httpauth.PreferenceDeps{Writing: new(sync.Mutex),
		ReadPins: read(&h.pins), SavePins: save(&h.pins), ReadMutes: read(&h.mutes), SaveMutes: save(&h.mutes)},
		r.MachineID+"/"+r.Old, r.MachineID+"/"+r.New) == nil
}

func (h *modelHub) session() string { h.sessions++; return fmt.Sprintf("s%d", h.sessions) }

// open makes a workspace of a host under one of its ids that no other has now; one that is gone may have had it.
func (c *modelComputer) open(t *rapid.T, h *modelHub) {
	host := rapid.SampledFrom(modelHosts).Draw(t, "host")
	id := host + ":" + rapid.SampledFrom(modelIDs).Draw(t, "id")
	if !slices.ContainsFunc(c.spaces, func(s *modelSpace) bool { return s.id == id }) {
		c.spaces = append(c.spaces, &modelSpace{host: host, id: id, name: rapid.SampledFrom(modelNames).Draw(t, "name"),
			sessions: []string{h.session()}, called: map[string]bool{}})
	}
}

// with has do change one of the workspaces, if there is any.
func (c *modelComputer) with(t *rapid.T, do func(*modelSpace)) {
	if len(c.spaces) > 0 {
		do(rapid.SampledFrom(c.spaces).Draw(t, "workspace"))
	}
}

// takeOut ends one of ids, if there is any, and gives it to its next place; false leaves it where it is.
func takeOut(t *rapid.T, ids *[]string, next func(id string) bool) {
	if len(*ids) == 0 {
		return
	}
	i := rapid.IntRange(0, len(*ids)-1).Draw(t, "session")
	if next((*ids)[i]) {
		*ids = slices.Delete(slices.Clone(*ids), i, i+1)
	}
}

// goesInto puts a session into a workspace, unless that is another one under the very id the session was listed in and no
// list has shown it since: that looks like a rename to anybody.
func (c *modelComputer) goesInto(id string, to *modelSpace) bool {
	if was, ok := c.last[id]; ok && was.space != to && was.id == to.id && to.shown <= was.list {
		return false
	}
	to.sessions = append(to.sessions, id)
	return true
}

// list has the computer send its list, of the hosts that answered, takes it as the hub does and checks what came of it.
// behind: the first session of a renamed workspace still has the old name, if it had it so far.
func (c *modelComputer) list(t *rapid.T, h *modelHub, answered []string, behind bool) {
	var rows []proto.Session
	is := map[*modelSpace]asListed{}
	c.lists++
	maps.DeleteFunc(c.known, func(_ *modelSpace, l asListed) bool { return !l.silent.IsZero() && h.now.Sub(l.silent) > placeMemory })
	for _, s := range rapid.Permutation(c.spaces).Draw(t, "order") {
		if !slices.Contains(answered, s.host) || len(s.sessions) == 0 {
			continue
		}
		l := asListed{name: s.name}
		if o := c.known[s]; behind && o.name != s.name && slices.Contains(o.sessions, s.sessions[0]) {
			if l.name = o.name; len(s.sessions) > 1 {
				l.also = s.name
			}
		}
		for i, id := range s.sessions {
			name := s.name
			if i == 0 {
				name = l.name
			}
			if name == l.name || slices.Contains(c.known[s].sessions, id) {
				l.sessions = append(l.sessions, id)
			}
			rows = append(rows, proto.Session{SessionID: id, SpaceKind: s.host, SpaceID: s.id, SpaceName: name})
			c.last[id] = lastListed{s, s.id, c.lists}
		}
		is[s], s.shown = l, c.lists
	}
	listed := maps.Clone(is)
	for s, l := range c.known {
		silent := !slices.ContainsFunc(rows, func(row proto.Session) bool { return row.SpaceKind == s.host })
		if silent && slices.ContainsFunc(l.sessions, func(id string) bool { return c.last[id].space == s }) {
			if l.silent.IsZero() {
				l.silent = h.now
			}
			is[s] = l // its host may not have answered
		}
	}
	if rapid.Bool().Draw(t, "noise") { // rows that say nothing of where anybody is
		rows = append(rows, proto.Session{SessionID: "loose"}, proto.Session{SessionID: "old", SpaceKind: "orca", SpaceID: "orca:w1", SpaceName: "a", Archived: true})
	}
	was, pins, mutes := c.known, h.pins, h.mutes
	said := h.book.Take(c.name, rows, h.now)
	h.book.CarryOver(said, h.carry, 0, 1)
	if len(said) > 0 {
		<-h.book.carried
	}
	if stayed := h.stayed.Take(c.name, rows, h.now); !slices.Equal(said, stayed) {
		t.Fatalf("after a restart the list says %v, without one %v", said, stayed)
	}

	goesBy := func(at map[*modelSpace]asListed, name string, but *modelSpace) (out []*modelSpace) {
		for s, l := range at {
			if (l.name == name || l.also == name) && s != but {
				out = append(out, s)
			}
		}
		return out
	}
	for i, r := range said {
		now, old := goesBy(is, r.New, nil), goesBy(is, r.Old, nil)
		if r.MachineID != c.name || len(now) != 1 || !now[0].called[r.Old] || len(old) != 0 || slices.Contains(said[:i], r) {
			t.Fatalf("%v is not what happened, once: %#v have the new name, %#v the old one", said, now, old)
		}
	}
	for what, p := range map[string][2]httpauth.PreferencePins{"pins": {pins, h.pins}, "mutes": {mutes, h.mutes}} {
		before, after := p[0].Spaces, p[1].Spaces
		chosen := func(keys []string, name string) bool { return slices.Contains(keys, c.name+"/"+name) }
		for s, l := range is {
			had := false
			if o, ok := was[s]; ok {
				had = chosen(before, o.name)
				if _, shown := listed[s]; shown && had && !chosen(after, l.name) {
					stays := slices.ContainsFunc(l.sessions, func(id string) bool { return slices.Contains(o.sessions, id) })
					if stays && len(goesBy(is, l.name, s)) == 0 && len(goesBy(is, o.name, s)) == 0 && len(goesBy(was, o.name, s)) == 0 {
						t.Fatalf("%s: the workspace %s has lost its place as it went from %s to %s: %v → %v", what, s.id, o.name, l.name, before, after)
					}
				}
			}
			if chosen(after, l.name) && !had && !chosen(before, l.name) &&
				!slices.ContainsFunc(said, func(r assistantwire.TodoSpaceRenamed) bool {
					return r.New == l.name && s.called[r.Old] && chosen(before, r.Old)
				}) {
				t.Fatalf("%s: the workspace %s (%s) has what nobody chose for it: %v → %v", what, s.id, l.name, before, after)
			}
		}
		others := func(keys []string) []string {
			return slices.DeleteFunc(slices.Clone(keys), func(k string) bool { return strings.HasPrefix(k, c.name+"/") })
		}
		sorted := slices.Sorted(slices.Values(after))
		if !slices.Equal(others(before), others(after)) || len(after) > len(before) || len(slices.Compact(sorted)) != len(after) ||
			!slices.Equal(p[0].Sessions, p[1].Sessions) || !slices.Equal(p[0].Allowed, p[1].Allowed) {
			t.Fatalf("%s: another computer's, more than before, one twice or a session's: %+v → %+v", what, p[0], p[1])
		}
	}
	if again := h.book.Take(c.name, rows, h.now); again != nil || h.stayed.Take(c.name, rows, h.now) != nil {
		t.Fatalf("the same list again says %v", again)
	}
	c.known = is
	for s, l := range listed {
		s.called[l.name], s.called[cmp.Or(l.also, l.name)] = true, true
	}
}

// People's pins and mutes stay with the workspaces they were made for, whatever happens to the workspaces, the
// computers and the hub. Random rounds on two computers with the same names, ids and hosts (workspaces opened, closed,
// renamed, two swapping names, an id given out again, sessions started, ended, resumed and moved, a computer that sends
// nothing for a while, a host that has not answered, rows that are behind, a hub restarted) go through the code the hub
// runs. After every list:
//
//   - what is said to be renamed was, once: one workspace has the new name, it is the one that had the old, which is free;
//   - no workspace loses its pin or mute when a session of it is there before and after, unless it shares a name;
//   - none gets one that was not its own or its name's already;
//   - no other computer's changes, none is there twice, and no session's is touched;
//   - the same list again says nothing, and a hub that was restarted says what one that was not does.
func TestRapidSpaceBookKeepsWhatPeopleChose(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		h := &modelHub{book: new(SpaceBook), stayed: new(SpaceBook), now: bookedAt}
		h.pins.Sessions, h.mutes.Sessions, h.mutes.Allowed = []string{"studio/a"}, []string{"mini/a"}, []string{"studio/s1"}
		var computers []*modelComputer
		for _, name := range []string{"studio", "mini"} {
			for _, of := range modelNames { // about half of them are chosen from the start
				for _, p := range []*httpauth.PreferencePins{&h.pins, &h.mutes} {
					if rapid.Bool().Draw(t, "chosen") {
						p.Spaces = append(p.Spaces, name+"/"+of)
					}
				}
			}
			c := newComputer(name)
			for i := range 3 { // one of each host, and one more
				host := modelHosts[i%len(modelHosts)]
				c.spaces = append(c.spaces, &modelSpace{host: host, id: host + ":" + modelIDs[i], name: rapid.SampledFrom(modelNames).Draw(t, "name"),
					sessions: []string{h.session()}, called: map[string]bool{}})
			}
			computers = append(computers, c)
			c.list(t, h, modelHosts, false)
		}
		computer := func(t *rapid.T) *modelComputer { return rapid.SampledFrom(computers).Draw(t, "computer") }
		choose := func(p *httpauth.PreferencePins) func(*rapid.T) {
			return func(t *rapid.T) {
				key := computer(t).name + "/" + rapid.SampledFrom(modelNames).Draw(t, "name")
				if i := slices.Index(p.Spaces, key); i >= 0 {
					p.Spaces = slices.Delete(slices.Clone(p.Spaces), i, i+1)
				} else {
					p.Spaces = append(slices.Clone(p.Spaces), key)
				}
			}
		}
		// rapid draws the first names of these, sorted, more often than the others.
		t.Repeat(map[string]func(*rapid.T){
			"all is listed": func(t *rapid.T) { computer(t).list(t, h, modelHosts, false) },
			"another name": func(t *rapid.T) {
				computer(t).with(t, func(s *modelSpace) { s.name = rapid.SampledFrom(modelNames).Draw(t, "name") })
			},
			"open": func(t *rapid.T) { computer(t).open(t, h) },
			"close": func(t *rapid.T) {
				c := computer(t)
				c.with(t, func(gone *modelSpace) {
					c.ended = append(c.ended, gone.sessions...)
					c.spaces = slices.DeleteFunc(c.spaces, func(s *modelSpace) bool { return s == gone })
				})
			},
			"swap": func(t *rapid.T) {
				c := computer(t)
				c.with(t, func(a *modelSpace) { c.with(t, func(b *modelSpace) { a.name, b.name = b.name, a.name }) })
			},
			"start": func(t *rapid.T) {
				computer(t).with(t, func(s *modelSpace) { s.sessions = append(s.sessions, h.session()) })
			},
			"end": func(t *rapid.T) {
				c := computer(t)
				c.with(t, func(s *modelSpace) {
					takeOut(t, &s.sessions, func(id string) bool { c.ended = append(c.ended, id); return true })
				})
			},
			"resume": func(t *rapid.T) {
				c := computer(t)
				c.with(t, func(to *modelSpace) { takeOut(t, &c.ended, func(id string) bool { return c.goesInto(id, to) }) })
			},
			"move": func(t *rapid.T) {
				c := computer(t)
				c.with(t, func(from *modelSpace) {
					c.with(t, func(to *modelSpace) {
						takeOut(t, &from.sessions, func(id string) bool { return to != from && to.host == from.host && c.goesInto(id, to) })
					})
				})
			},
			"pin":  choose(&h.pins),
			"mute": choose(&h.mutes),
			"list some of it": func(t *rapid.T) {
				computer(t).list(t, h, rapid.SliceOfDistinct(rapid.SampledFrom(modelHosts), rapid.ID).Draw(t, "answered"), false)
			},
			"list with some rows behind, then without": func(t *rapid.T) {
				c := computer(t)
				c.list(t, h, modelHosts, true)
				c.list(t, h, modelHosts, false)
			},
			"restart": func(t *rapid.T) { h.book = restarted(t, h.book) },
			"time goes by": func(t *rapid.T) {
				h.now = h.now.Add(time.Duration(rapid.IntRange(1, 40*24).Draw(t, "hours")) * time.Hour)
			},
		})
	})
}

// What a session runs in is not part of its workspace: a folder's holds an app's chats beside its terminal host's. When
// everything answers, the same lists say the same renames whatever kinds the sessions are of.
func TestRapidSpaceBookKindsDoNotMatter(t *testing.T) {
	kinds := []string{"orca", "codex_app", "dsh"}
	rapid.Check(t, func(t *rapid.T) {
		one, mixed, kind := new(SpaceBook), new(SpaceBook), map[string]string{}
		rows := rapid.SliceOfNDistinct(rapid.Custom(func(t *rapid.T) proto.Session {
			return in(fmt.Sprintf("s%d", rapid.IntRange(1, 6).Draw(t, "session")), rapid.SampledFrom(modelIDs).Draw(t, "id"), rapid.SampledFrom(modelNames).Draw(t, "name"))
		}), 0, 6, func(s proto.Session) string { return s.SessionID })
		for i, list := range rapid.SliceOfN(rows, 1, 6).Draw(t, "lists") {
			asOne, asMixed := slices.Clone(list), slices.Clone(list)
			for j := range asMixed {
				id := asMixed[j].SessionID
				if kind[id] == "" {
					kind[id] = rapid.SampledFrom(kinds).Draw(t, "kind of "+id)
				}
				asMixed[j].SpaceKind = kind[id]
			}
			for _, k := range kinds { // something of each, always: a kind without any may not have answered
				row := in("always "+k, "always "+k, "always "+k)
				asOne = append(asOne, row)
				row.SpaceKind = k
				asMixed = append(asMixed, row)
			}
			now := bookedAt.Add(time.Duration(i) * time.Minute)
			if a, b := one.Take("studio", asOne, now), mixed.Take("studio", asMixed, now); !slices.Equal(a, b) {
				t.Fatalf("list %d: of one kind %v, of several (%v) %v", i, a, kind, b)
			}
		}
	})
}

// Renames are carried over one at a time, in the order they were handed over, each until it went through or its tries
// were used up, however often each fails.
func TestRapidSpaceBookCarriesOverInTurn(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		tries := rapid.IntRange(1, 4).Draw(t, "tries")
		var b SpaceBook
		var want, got []string
		var busy atomic.Int32
		fails := map[string]int{}
		carry := func(r assistantwire.TodoSpaceRenamed) bool {
			if busy.Add(1) != 1 {
				got = append(got, "two at once")
			}
			defer busy.Add(-1)
			got = append(got, r.Old)
			fails[r.Old]--
			return fails[r.Old] < 0
		}
		var batches [][]assistantwire.TodoSpaceRenamed
		for i, batch := range rapid.SliceOfN(rapid.SliceOfN(rapid.IntRange(0, 5), 0, 4), 1, 6).Draw(t, "how often each fails") {
			var renamed []assistantwire.TodoSpaceRenamed
			for j, n := range batch {
				name := fmt.Sprintf("%d.%d", i, j)
				fails[name] = n
				renamed = append(renamed, assistantwire.TodoSpaceRenamed{MachineID: "studio", Old: name, New: "x"})
				want = append(want, slices.Repeat([]string{name}, min(n+1, tries))...)
			}
			batches = append(batches, renamed)
		}
		for _, renamed := range batches {
			b.CarryOver(renamed, carry, 0, tries)
		}
		if b.carried != nil {
			<-b.carried
		}
		if !slices.Equal(got, want) {
			t.Fatalf("carried %v, want %v", got, want)
		}
	})
}
