// Package routetest exercises channel routing through the assistant's real adapters.
//
//persona:layer testkit
package routetest

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/wireids"
)

const direct = "v2:direct:chat"
const alias = "chat:root"

// Receive returns a repeatable delivery for retry and persistence tests.
func Receive(t *testing.T, receive func(context.Context, assistantwire.ChannelReceive) error, m channel.Message) func() error {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return func() error {
		return receive(t.Context(), assistantwire.ChannelReceive{Channel: "examplechat", Message: raw})
	}
}

// Scenario seeds a fresh store before the manager loads its channel preferences.
type Scenario string

// Guest runs each ownership case against a fresh assistant.
func Guest(t *testing.T, run func(*testing.T, Scenario)) {
	for _, name := range []Scenario{"two_live", "alias_live", "changed", "queued", "offline", "unknown_device", "missing", "first_repeat", "isolated"} {
		t.Run(string(name), func(t *testing.T) { run(t, name) })
	}
}

// Check calls the real adapter with hooks for a concurrent write and a later owner reply.
type Check func(bind func() bool, duringLookup func(func()), reply func() string)

// Seed initializes the visitor ledger and both route keys before the first read.
func (name Scenario) Seed(t *testing.T, st *platformtest.MemStore) Check {
	st.SetRaw("assistant.larkx_dm_sessions", []byte(`{"visitor/chat":{"session_id":"new","machine_id":"server","full_session":true}}`))
	if name == "isolated" {
		st.SetRaw("assistant.larkx_dm_sessions", []byte(`{"visitor/chat":{"session_id":"new","machine_id":"server","full_session":false}}`))
	}
	topics := assistantwire.ChannelTopics{Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{}, Aliases: map[string]assistantwire.ChannelTopicID{}}
	add := func(key string, id assistantwire.ChannelTopicID, session wireids.SessionID) {
		topics.Aliases[key] = id
		topics.Entities[id] = assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{MachineID: "server", SessionID: session, At: time.Now().UTC()}}
	}
	if name != "first_repeat" && name != "isolated" {
		add(direct, "a", "old")
		if name == "queued" || name == "changed" {
			topics.Aliases[alias] = "a"
		} else {
			add(alias, "b", "other")
		}
	}
	if err := st.PutSetting(t.Context(), "channels", map[string]any{"larkx": map[string]any{"thread_topics": topics}}); err != nil {
		t.Fatal(err)
	}
	return func(bind func() bool, duringLookup func(func()), reply func() string) {
		read := func() (int64, []byte) {
			rev, err := st.SettingsWithRevisions(t.Context(), map[string]any{"channels": new(json.RawMessage)})
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := st.Raw("channels")
			return rev["channels"], raw
		}
		version, before := read()
		changed := false
		// Compare against what the concurrent writer saved, including its revision.
		if name == "changed" {
			duringLookup(func() {
				changed = true
				version, before = read()
			})
		}
		ok := bind()
		afterVersion, after := read()
		var prefs map[string]struct {
			Topics assistantwire.ChannelTopics `json:"thread_topics"`
		}
		if err := json.Unmarshal(after, &prefs); err != nil {
			t.Fatal(err)
		}
		saved := prefs["larkx"].Topics
		if name != "missing" && name != "first_repeat" {
			if name == "changed" && (!changed || saved.Entities["a"].Binding.SessionID != "winner") {
				t.Fatalf("concurrent binding missing: hook=%v bound=%v revision=%d->%d", changed, ok, version, afterVersion)
			}
			if ok || afterVersion != version || !bytes.Equal(before, after) || len(saved.Entities) != len(topics.Entities) {
				t.Fatalf("refusal: bound=%v revision=%d->%d identical=%v topics=%d->%d", ok, version, afterVersion, bytes.Equal(before, after), len(topics.Entities), len(saved.Entities))
			}
			return
		}
		id := saved.Aliases[direct]
		if !ok || len(saved.Aliases) != 2 || id == "" || saved.Aliases[alias] != id || len(saved.Entities) != 1 || saved.Entities[id].Binding.SessionID != "new" {
			t.Fatalf("bind=%v saved=%+v", ok, saved)
		}
		if name == "first_repeat" {
			if !bind() {
				t.Fatal("repeat refused")
			}
			_, raw := read()
			prefs = nil
			if err := json.Unmarshal(raw, &prefs); err != nil {
				t.Fatal(err)
			}
			repeated := prefs["larkx"].Topics
			if len(repeated.Entities) != 1 || repeated.Aliases[alias] != id || repeated.Aliases[direct] != id || repeated.Entities[id].Binding.SessionID != "new" {
				t.Fatalf("repeat changed route: %+v", repeated)
			}
		}
		if got := reply(); got != "new" {
			t.Fatalf("owner reply after reload went to %q", got)
		}
	}
}

// Lookup checks the production resolver against the legacy and structured binding matrix.
func Lookup(t *testing.T, legacyKey, topicKey string, lookup func(*testing.T, time.Time, int, map[string]*assistantwire.ChannelThreadBinding) string) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	const missing = -1
	for _, tc := range []struct {
		name                     string
		idleHours                int
		legacyAge, structuredAge int // hours
		want                     string
	}{
		{"live primary wins over newer alias", 2, 1, 2, "structured"},
		{"expired primary falls back", 2, 1, 3, "legacy"},
		{"missing primary falls back", 2, 1, missing, "legacy"},
		{"both expired", 2, 3, 3, ""},
		{"default TTL includes day thirty", 0, 1, 30 * 24, "structured"},
		{"default TTL expires after day thirty", 0, 3, 30*24 + 1, "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := map[string]*assistantwire.ChannelThreadBinding{}
			if tc.legacyAge != missing {
				stored[legacyKey] = &assistantwire.ChannelThreadBinding{MachineID: "server", SessionID: "legacy", At: now.Add(-time.Duration(tc.legacyAge) * time.Hour)}
			}
			if tc.structuredAge != missing {
				stored[topicKey] = &assistantwire.ChannelThreadBinding{MachineID: "server", SessionID: "structured", At: now.Add(-time.Duration(tc.structuredAge) * time.Hour)}
			}
			got := lookup(t, now, tc.idleHours, stored)
			if got != tc.want {
				t.Fatalf("binding = %q, want %q", got, tc.want)
			}
		})
	}
}
