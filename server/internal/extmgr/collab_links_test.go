package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// cardStore keeps interaction records beside the settings.
type cardStore struct {
	*memStore
	cards map[string]*db.InteractionRecord
	err   error
}

func (s *cardStore) InteractionRecord(_ context.Context, id string) (*db.InteractionRecord, error) {
	return s.cards[id], s.err
}

// The owner links a closed roundtable to targets that exist; anything missing, private or out of reach links nothing.
func TestCollabLinkRoute(t *testing.T) {
	h := newTestManager(t)
	card := func(kind string, private bool, status string) *db.InteractionRecord {
		return &db.InteractionRecord{Interaction: proto.Interaction{Kind: kind, Private: private}, Status: status}
	}
	until := func(status string, due time.Time) *db.InteractionRecord {
		return &db.InteractionRecord{Interaction: proto.Interaction{Kind: proto.IxQuestion, ExpiresAt: due}, Status: status}
	}
	store := &cardStore{memStore: newMemStore(), cards: map[string]*db.InteractionRecord{
		"ix_open": card(proto.IxQuestion, false, "pending"), "ix_answered": card(proto.IxQuestion, false, "resolved"),
		"ix_expired": card(proto.IxQuestion, false, "expired"), "ix_withdrawn": card(proto.IxQuestion, false, "cancelled"),
		"ix_overdue": until("pending", time.Now().Add(-time.Second)), "ix_in_time": until("pending", time.Now().Add(time.Hour)),
		"ix_answered_in_time": until("resolved", time.Now().Add(-time.Second)),
		"ix_private":          card(proto.IxQuestion, true, "pending"), "ix_tool": card(proto.IxPermission, false, "pending")}}
	h.store = store
	t.Cleanup(h.stopCollab)
	approveCollab(t, h)
	h.opts.DispatchCollabTurn = func(context.Context, collabwire.TurnDispatchRequest, func(context.Context) error) (collabwire.TurnDispatchOutput, error) {
		return collabwire.TurnDispatchOutput{Text: "Two weeks.\nLink todo: todo_1"}, nil
	}
	todos := map[string]bool{"todo_1": true, "todo_2": true}
	offline := false
	withAssistant(h).on(assistantwire.MethodHTTP, func(raw json.RawMessage) (any, error) {
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		id, ok := strings.CutPrefix(req.Path, "/api/v1/todos/")
		if !ok || req.Method != http.MethodGet || req.Header[assistantwire.RoleHeader][0] != roleFull {
			t.Errorf("unexpected assistant request %+v", req)
		}
		switch {
		case offline:
			return nil, errors.New("offline")
		case id == "todo_broken":
			return assistantwire.HTTPResponse{Status: http.StatusServiceUnavailable}, nil
		case id == "todo_al":
			id = "todo_alias_target"
		case !todos[id]:
			return assistantwire.HTTPResponse{Status: http.StatusNotFound}, nil
		}
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: json.RawMessage(`{"todo":{"id":"` + id + `","title":"T"}}`)}, nil
	})
	mux, tok := h.routes(), deviceToken("phone-collab-links", roleFull)
	call(t, mux, http.MethodPut, "/api/v1/settings/collab", tok, `{"enabled":true}`)
	_, created := call(t, mux, http.MethodPost, "/api/v1/collab/groups", tok, `{"name":"RT","members":[
		{"participant_id":"host","display_name":"Host","kind":"persona_agent","role":"chair","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-host"}},
		{"participant_id":"ann","display_name":"Ann","kind":"persona_agent","role":"member","binding":{"endpoint_kind":"persona_conversation","conversation_id":"c-ann"}}]}`)
	group := "/api/v1/collab/groups/" + created["group"].(map[string]any)["id"].(string)
	_, out := call(t, mux, http.MethodPost, group+"/roundtable", tok, `{"topic":"Cadence"}`)
	run := group + "/runs/" + out["run"].(map[string]any)["id"].(string)
	h.collab.executor.Wait()
	if code, _ := call(t, mux, http.MethodPut, run+"/links", tok, `{"todo_ids":["todo_1"]}`); code != http.StatusConflict {
		t.Fatalf("linking an open roundtable: %d", code)
	}
	call(t, mux, http.MethodPost, run+"/summary", tok, `{}`)
	h.collab.executor.Wait()
	resolution := func() map[string]any {
		_, detail := call(t, mux, http.MethodGet, group, tok, "")
		return detail["runs"].([]any)[0].(map[string]any)["resolution"].(map[string]any)
	}
	if r := resolution(); r["linked_todo_ids"] != nil || len(r["proposed_todo_ids"].([]any)) != 1 {
		t.Fatalf("the chair's proposal = %v", r)
	}
	for body, want := range map[string]int{
		`{"todo_ids":["todo_gone"]}`:              http.StatusBadRequest,
		`{"todo_ids":["todo_1","todo_gone"]}`:     http.StatusBadRequest,
		`{"todo_ids":["todo_al"]}`:                http.StatusBadRequest,
		`{"todo_ids":[""]}`:                       http.StatusBadRequest,
		`{"todo_ids":["todo_broken"]}`:            http.StatusServiceUnavailable,
		`{"decision_card_ref":"ix_gone"}`:         http.StatusBadRequest,
		`{"decision_card_ref":"ix_private"}`:      http.StatusBadRequest,
		`{"decision_card_ref":"ix_tool"}`:         http.StatusBadRequest,
		`{"decision_card_ref":"ix_expired"}`:      http.StatusBadRequest,
		`{"decision_card_ref":"ix_overdue"}`:      http.StatusBadRequest, // expired, not swept yet
		`{"decision_card_ref":"ix_withdrawn"}`:    http.StatusBadRequest,
		`{"todo_ids":["todo_1"],"run":"another"}`: http.StatusBadRequest,
	} {
		if code, out := call(t, mux, http.MethodPut, run+"/links", tok, body); code != want {
			t.Fatalf("%s: %d %v, want %d", body, code, out, want)
		}
		if r := resolution(); r["linked_todo_ids"] != nil || r["decision_card_ref"] != nil {
			t.Fatalf("%s linked something: %v", body, r)
		}
	}
	for _, id := range []string{"ix_open", "ix_in_time", "ix_answered_in_time"} {
		if code, out := call(t, mux, http.MethodPut, run+"/links", tok, `{"decision_card_ref":"`+id+`"}`); code != http.StatusOK {
			t.Fatalf("%s: %d %v", id, code, out)
		}
	}
	watch := deviceToken("watch-collab-links", "answer")
	if code, _ := call(t, mux, http.MethodPut, run+"/links", watch, `{"todo_ids":["todo_1"]}`); code != http.StatusForbidden {
		t.Fatalf("a restricted device linked: %d", code)
	}
	if code, out := call(t, mux, http.MethodPut, run+"/links", tok, `{"todo_ids":["todo_1"],"decision_card_ref":"ix_answered"}`); code != http.StatusOK {
		t.Fatalf("link: %d %v", code, out)
	}
	// A todo deleted since, and records out of reach, do not get in the way of what is already linked.
	delete(todos, "todo_1")
	store.err = errors.New("database is away")
	if code, out := call(t, mux, http.MethodPut, run+"/links", tok, `{"todo_ids":["todo_1","todo_2"],"decision_card_ref":"ix_answered"}`); code != http.StatusOK {
		t.Fatalf("adding beside a deleted todo: %d %v", code, out)
	}
	offline = true
	if code, _ := call(t, mux, http.MethodPut, run+"/links", tok, `{"todo_ids":["todo_3"]}`); code != http.StatusServiceUnavailable {
		t.Fatalf("offline lookup: %d", code)
	}
	if code, out := call(t, mux, http.MethodPut, run+"/links", tok, `{}`); code != http.StatusOK || resolution()["linked_todo_ids"] != nil {
		t.Fatalf("removing the links: %d %v", code, out)
	}
}

// Each manager looks a target up in its own records only: what another manager of the same hub keeps is missing here.
func TestCollabLinkTargetsStayWithTheirManager(t *testing.T) {
	manager := func(todo, card string) *Manager {
		h := newTestManager(t)
		h.store = &cardStore{memStore: newMemStore(), cards: map[string]*db.InteractionRecord{
			card: {Interaction: proto.Interaction{Kind: proto.IxQuestion}, Status: "pending"}}}
		withAssistant(h).on(assistantwire.MethodHTTP, func(raw json.RawMessage) (any, error) {
			var req assistantwire.HTTPRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if req.Path != "/api/v1/todos/"+todo {
				return assistantwire.HTTPResponse{Status: http.StatusNotFound}, nil
			}
			return assistantwire.HTTPResponse{Status: http.StatusOK, Body: json.RawMessage(`{"todo":{"id":"` + todo + `"}}`)}, nil
		})
		return h
	}
	for own, h := range map[string]*Manager{"a": manager("todo_a", "ix_a"), "b": manager("todo_b", "ix_b")} {
		for _, of := range []string{"a", "b"} {
			var want error
			if of != own {
				want = errCollabLinkMissing
			}
			if err := h.collabTodoExists(t.Context(), wireids.TodoID("todo_"+of)); !errors.Is(err, want) {
				t.Errorf("manager %s on todo_%s: %v", own, of, err)
			}
			if err := h.collabCardExists(t.Context(), wireids.InteractionID("ix_"+of)); !errors.Is(err, want) {
				t.Errorf("manager %s on ix_%s: %v", own, of, err)
			}
		}
	}
}
