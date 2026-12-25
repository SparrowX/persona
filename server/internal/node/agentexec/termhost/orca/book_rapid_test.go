package orca

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"pgregory.net/rapid"
)

// The chat whose folder a session's pages are read from, for any list, book and session:
//   - it is the session's: listed under one of its ids or, when none is, kept in the book under one;
//   - there is none only when no chat is the session's, and no chat that is was seen later;
//   - the same question gives the same chat.
func TestRapidChatOfIsTheSessionsOwn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	id := rapid.SampledFrom([]string{"s1", "s2", "s3", "s4", ""})
	rapid.Check(t, func(t *rapid.T) {
		listed, entries, seen := map[string]string{}, []Entry{}, map[string]int64{}
		for n := range rapid.IntRange(0, 6).Draw(t, "chats") {
			chat := fmt.Sprintf("oc-%d", n)
			if rapid.Bool().Draw(t, "listed") {
				listed[chat] = id.Draw(t, "listed as")
			}
			if rapid.Bool().Draw(t, "in the book") {
				e := Entry{Orca: chat, Persona: rapid.SampledFrom([]string{"s1", "s2", "s3"}).Draw(t, "persona"), Provider: id.Draw(t, "provider"),
					Seen: int64(rapid.IntRange(0, 3).Draw(t, "seen"))}
				entries, seen[chat] = append(entries, e), e.Seen
			}
		}
		raw, err := json.Marshal(entries)
		if err == nil {
			err = os.WriteFile(path, raw, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		ids := rapid.SliceOfN(id, 1, 2).Draw(t, "session")
		has := func(of string) bool { return of != "" && (of == ids[0] || of == ids[len(ids)-1]) }

		candidates := map[string]bool{}
		for chat, as := range listed {
			if has(as) {
				candidates[chat] = true
			}
		}
		if len(candidates) == 0 {
			for _, e := range entries {
				if has(e.Persona) || has(e.Provider) {
					candidates[e.Orca] = true
				}
			}
		}
		got := ChatOf(listed, path, ids...)
		if got == "" != (len(candidates) == 0) || got != "" && !candidates[got] {
			t.Fatalf("%v is chat %q, want one of %v", ids, got, candidates)
		}
		for chat := range candidates {
			if seen[chat] > seen[got] {
				t.Fatalf("%v is chat %q, but %q was seen later", ids, got, chat)
			}
		}
		for range 5 {
			if again := ChatOf(listed, path, ids...); again != got {
				t.Fatalf("%v is chat %q, then %q", ids, got, again)
			}
		}
	})
}
