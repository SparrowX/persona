package larkxdm

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A runtime that takes the id it is given runs a visitor's session under that id and no other.
func TestVisitorStartsOnRuntimesThatTakeAnID(t *testing.T) {
	ctx, send, start := t.Context(), assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionStart
	world := func() (*Service, *stopHost) {
		h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
		s := &Service{}
		s.Bind(h)
		return s, h
	}
	able := true
	runs := func(_ context.Context, _, launcher string) (string, string, bool) {
		if able && slices.Contains([]string{"hermes", "kiro"}, launcher) {
			return launcher, "", false
		}
		return launcher, "", launcher != "claude"
	}
	type look = func(string) (bool, error)
	before := func(context.Context, string) (look, error) {
		return func(id string) (bool, error) { return id == "owner", nil }, nil
	}
	answer := func(method, id string) json.RawMessage {
		if method == start {
			return json.RawMessage(`{"session":{"session_id":"` + id + `"}}`)
		}
		return json.RawMessage(`{"session_id":"` + id + `"}`)
	}
	for _, c := range []struct {
		name, method, runtime string
		p                     map[string]any
	}{
		{"an Agent on Hermes", start, "hermes", map[string]any{"launcher": "hermes"}},
		{"an Agent on Kiro", start, "kiro", map[string]any{"launcher": "kiro", "visitor_runtime": "said by the caller"}},
		{"a conversation on Kiro", send, "kiro", map[string]any{"launcher": "kiro"}},
	} {
		s, h := world()
		key, _ := startIDField(c.method)
		ask := func() (string, func(string) (json.RawMessage, error)) {
			t.Helper()
			p := maps.Clone(c.p)
			root, known, err := s.KeepStart(ctx, "root", "", "box", c.method, p, runs, before)
			given, _ := p[key].(string)
			if err != nil || root != "root" || given == "" || p["visitor_runtime"] != c.runtime {
				t.Fatalf("%s: %v kept under %q: %v", c.name, p, root, err)
			}
			if r, err := s.VisitorKept(ctx, given); r != "root" || err != nil {
				t.Fatalf("%s: %s is not the visitor's before the computer is asked: %q %v", c.name, given, r, err)
			}
			return given, func(id string) (json.RawMessage, error) {
				return s.KeepAnswer(ctx, root, "box", c.method, p, answer(c.method, id), nil, known)
			}
		}
		given, answered := ask()
		if (c.method == send) != strings.HasPrefix(given, c.runtime+"-") {
			t.Errorf("%s: under %s", c.name, given)
		}
		if res, err := answered(given); err != nil || res == nil {
			t.Errorf("%s: refused under the id it was given: %v", c.name, err)
		}
		for _, id := range []string{"another", "owner", ""} {
			_, answered = ask()
			if res, err := answered(id); err == nil || res != nil {
				t.Errorf("%s: took the answer %q", c.name, id)
			}
			if r, err := s.VisitorKept(ctx, id); r != "" || err != nil {
				t.Errorf("%s: kept %q as %q: %v", c.name, id, r, err)
			}
		}
		if !slices.Equal(*h.stopped, []string{"box/another"}) {
			t.Errorf("%s: stopped %v, not only the session it did not ask for", c.name, *h.stopped)
		}
	}

	s, _ := world()
	refused := func(name, root, method string, p map[string]any, before func(context.Context, string) (look, error)) {
		t.Helper()
		if _, _, err := s.KeepStart(ctx, root, "parent", "box", method, p, runs, before); err == nil {
			t.Errorf("%s was sent: %v", name, p)
		}
	}
	unread := func(context.Context, string) (look, error) {
		return func(string) (bool, error) { return false, errors.New("unreadable") }, nil
	}
	refused("a start whose conversation cannot be told", Unsure, start, map[string]any{"launcher": "hermes"}, before)
	refused("a start beside sessions that cannot be read", "root", start, map[string]any{"launcher": "hermes"}, unread)
	refused("a start under an id already known", "root", start, map[string]any{"launcher": "hermes", "session_id": "owner"}, before)
	refused("a conversation on a runtime that has none", "root", send, map[string]any{"launcher": "hermes"}, before)
	refused("a start in a terminal", "root", start, map[string]any{"launcher": "kiro", "in_pane": "p1"}, before)
	refused("a start in another engine", "root", start, map[string]any{"launcher": "hermes", "host": "paseo"}, before)
	able = false
	for _, p := range []map[string]any{{"launcher": "hermes"}, {"launcher": "kiro"}} {
		if _, _, err := s.KeepStart(ctx, "root", "parent", "box", start, p, runs, before); !errors.Is(err, ErrNodeNeedsVisitorUpdate) {
			t.Errorf("%v on a computer that cannot hold it to its id: %v", p, err)
		}
	}
}

// A computer whose system does not tell a session's process refuses the start. The visitor's Agent or conversation is told
// why in the reader's language, and so is the visitor in their chat.
func TestAVisitorsStartThatTheSystemRefusesSaysWhy(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		for method, launcher := range map[string]string{assistantwire.DeviceSessionStart: "hermes", assistantwire.DeviceAssistantSend: "kiro"} {
			h := &stopHost{testHost: &testHost{store: &testStore{}, lang: lang}, stopped: &[]string{}}
			s := &Service{}
			s.Bind(h)
			p := map[string]any{"launcher": launcher}
			root, known, err := s.KeepStart(t.Context(), "root", "", "box", method, p,
				func(context.Context, string, string) (string, string, bool) { return launcher, "", false },
				func(context.Context, string) (func(string) (bool, error), error) {
					return func(string) (bool, error) { return false, nil }, nil
				})
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.KeepAnswer(t.Context(), root, "box", method, p, nil, &rpc.Error{Code: codeVisitorSystem, Message: "in English"}, known)
			want := i18n.T(lang, "rpc-errors.visitor_system_unsupported", i18n.Args{"launcher": launcher})
			if re := told(t, err); res != nil || re.Code != codeVisitorSystem || re.Message != want || strings.Contains(want, "rpc-errors") {
				t.Errorf("%s in %s is answered %+v, want %q", method, lang, re, want)
			}
			if key := startRefusalKey(refusalCode(err)); i18n.T(lang, key) == key || key == "" {
				t.Errorf("the visitor is told %q in %s", key, lang)
			}
		}
	}
}

// The same start asked again under its id goes on: whether the computer refused it before anything ran, or it runs there and
// only its answer was lost, also once the manager started again. Under that id nothing else is started: not another
// visitor's, not one whose session was stopped, nor one of an id that was given to the owner's start or is known already.
func TestAVisitorsStartIsAskedAgain(t *testing.T) {
	ctx, send, start := t.Context(), assistantwire.DeviceAssistantSend, assistantwire.DeviceSessionStart
	runs := func(_ context.Context, _, launcher string) (string, string, bool) { return launcher, "", false }
	for _, c := range []struct {
		name, method, launcher, id string // id: as the caller names it ("" none)
	}{
		{"an Agent on Hermes", start, "hermes", "chosen-1"}, {"an Agent on Kiro", start, "kiro", "chosen-1"}, {"an Agent under the hub's id", start, "hermes", ""},
		{"a conversation on Kiro", send, "kiro", "chosen-1"}, {"a conversation under the hub's id", send, "kiro", ""},
	} {
		h := &stopHost{testHost: &testHost{store: &testStore{}}, stopped: &[]string{}}
		s := &Service{}
		s.Bind(h)
		there := map[string]bool{"owner": true}
		before := func(context.Context, string) (func(string) (bool, error), error) {
			return func(id string) (bool, error) { return there[id], nil }, nil
		}
		key, _ := startIDField(c.method)
		request := func(id string) map[string]any {
			p := map[string]any{"launcher": c.launcher}
			if id != "" {
				p[key] = id
			}
			return p
		}
		keep := func(s *Service, root string, p map[string]any) (func(string) (bool, error), error) {
			got, known, err := s.KeepStart(ctx, root, "", "box", c.method, p, runs, before)
			if err == nil && got != root {
				t.Fatalf("%s: kept under %q", c.name, got)
			}
			return known, err
		}
		p := request(c.id)
		if _, err := keep(s, "root", p); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		given, _ := p[key].(string)
		again := func(when string, s *Service, id string) {
			t.Helper()
			p := request(id)
			known, err := keep(s, "root", p)
			if err != nil || p[key] != given {
				t.Errorf("%s, %s: under %v, %v", c.name, when, p[key], err)
				return
			}
			answer := map[string]string{start: `{"session":{"session_id":"` + given + `"}}`, send: `{"session_id":"` + given + `","existed":true}`}[c.method]
			if res, err := s.KeepAnswer(ctx, "root", "box", c.method, p, json.RawMessage(answer), nil, known); err != nil || res == nil {
				t.Errorf("%s, %s: its answer was refused: %v", c.name, when, err)
			}
		}
		again("refused before it ran", s, given)
		if c.id != "" {
			again("named as at first", s, c.id)
		}
		there[given] = true
		again("its answer was lost", s, given)
		later := &Service{}
		later.Bind(h)
		again("after the manager started again", later, given)
		if _, err := keep(s, "another", request(given)); err == nil {
			t.Errorf("%s: another visitor's start went on under its id", c.name)
		}
		if len(*h.stopped) > 0 {
			t.Errorf("%s: stopped %v", c.name, *h.stopped)
		}
		s.starts.owners(h, func(now time.Time) bool { made(&s.starts.Stopped)[given] = now; return true })
		if _, err := keep(s, "root", request(given)); err == nil {
			t.Errorf("%s: went on under the id of a session that was stopped", c.name)
		}
		if _, _, err := s.KeepStart(ctx, "", "", "box", c.method, request("kiro-owners"), runs, before); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"kiro-owners", "owner"} {
			if there["kiro-owner"] = true; c.method == send && id == "owner" {
				id = "kiro-owner"
			}
			if _, err := keep(s, "root", request(id)); err == nil {
				t.Errorf("%s: went on under %s, which is the owner's", c.name, id)
			}
		}
	}
}
