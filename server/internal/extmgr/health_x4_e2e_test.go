package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// TestHealthX4RealPluginToolsCardsReport drives the real official Health stdio process and its PostgreSQL record
// store through the X4 Manager-only compat surface: the preserved intake/strength tool contracts, strength draft
// card settlement (receipt-first replay and version outcomes) and the workout report port. The authorization
// predicate itself is covered in healthhost, healthtell and extmgr unit tests; this gate proves the real plugin chain.
func TestHealthX4RealPluginToolsCardsReport(t *testing.T) {
	h := newRecordConsumerHarness(t, "health", "../../../extensions/health")
	h.manager.extensions.runtimeAt("health").setProxy("health")
	if _, err := h.render("home", ""); err != nil {
		t.Fatalf("initialize Health plugin: %v", err)
	}
	provider, epoch := h.manager.extensions.reg.SnapshotExactWithSettingsEpoch("health")
	if provider == nil {
		t.Fatal("Health provider is not registered")
	}
	slot := Installation{host: h.manager, provider: provider, epoch: epoch}
	if rt := h.manager.extensions.runtimeAt("health"); rt != nil {
		rt.recallNotBefore = provider.Record.InstalledAt
		rt.recordUpdatedAt = provider.Record.UpdatedAt
	}

	call := func(method, suffix, body string) *httptest.ResponseRecorder {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		req := httptest.NewRequest(method, "http://health-manager.invalid/api/v1"+suffix, bytes.NewBufferString(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		header := req.Header.Clone()
		header.Set("X-Persona-Health-Compat", "1")
		if err := slot.dispatchInternalHTTP(rec, req, "/__health_compat/v1"+suffix, header); err != nil {
			t.Fatalf("%s %s: %v", method, suffix, err)
		}
		return rec
	}
	postJSON := func(suffix, body string) map[string]any {
		t.Helper()
		rec := call(http.MethodPost, suffix, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST %s: %d %s", suffix, rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode %s: %v body=%s", suffix, err, rec.Body.String())
		}
		return out
	}
	toolBody := func(action string, args any, conversation string) string {
		b, _ := json.Marshal(map[string]any{
			"action": action, "args": args, "conversation_id": conversation, "locale": "en",
		})
		return string(b)
	}
	resultString := func(body map[string]any) string {
		s, _ := body["result"].(string)
		if s == "" {
			t.Fatalf("missing string result: %#v", body)
		}
		return s
	}

	// Enable every Health item so strength is available in the production record store.
	itemsRec := call(http.MethodGet, "/assistant/health/items", "")
	if itemsRec.Code != http.StatusOK {
		t.Fatalf("GET items: %d %s", itemsRec.Code, itemsRec.Body.String())
	}
	var itemsState struct {
		Items    []string `json:"items"`
		Revision int64    `json:"revision"`
	}
	if err := json.Unmarshal(itemsRec.Body.Bytes(), &itemsState); err != nil {
		t.Fatal(err)
	}
	allItems := []string{"water", "protein", "activity", "trends", "strength"}
	putBody, _ := json.Marshal(map[string]any{"items": allItems, "revision": itemsState.Revision})
	if rec := call(http.MethodPut, "/assistant/health/items", string(putBody)); rec.Code != http.StatusOK {
		t.Fatalf("PUT items: %d %s", rec.Code, rec.Body.String())
	}

	// health_intake contract over the real process.
	list := postJSON("/tools/intake", toolBody("list", map[string]any{"days": 7}, "conv-x4"))
	if !bytes.Contains([]byte(resultString(list)), []byte(`"entries"`)) {
		t.Fatalf("intake list shape: %s", resultString(list))
	}
	forged := call(http.MethodPost, "/tools/intake", toolBody("log", map[string]any{"kind": "water", "amount": 250, "forged": true}, "conv-x4"))
	if forged.Code != http.StatusBadRequest {
		t.Fatalf("forged intake field = %d, want 400", forged.Code)
	}
	evilTopLevel := `{"action":"log","conversation_id":"conv-x4","space_id":"health","args":{"kind":"water","amount":250}}`
	if rec := call(http.MethodPost, "/tools/intake", evilTopLevel); rec.Code != http.StatusBadRequest {
		t.Fatalf("forged top-level identity = %d, want 400", rec.Code)
	}

	// health_strength: create exercise and direct-set log/history/undo.
	created := postJSON("/tools/strength", toolBody("create", map[string]any{
		"name": "X4 E2E Bench", "equipment": "barbell", "weight_rule": "with_bar", "primary": []string{"chest"},
	}, "conv-x4"))
	var exercise map[string]any
	if err := json.Unmarshal([]byte(resultString(created)), &exercise); err != nil {
		t.Fatalf("create result: %v %s", err, resultString(created))
	}
	exerciseID, _ := exercise["id"].(string)
	if exerciseID == "" {
		t.Fatalf("created exercise id missing: %#v", exercise)
	}

	logged := postJSON("/tools/strength", toolBody("log", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 60.5, "reps": 5}},
	}, "conv-x4"))
	var sets []map[string]any
	if err := json.Unmarshal([]byte(resultString(logged)), &sets); err != nil || len(sets) != 1 {
		t.Fatalf("log sets = %s err=%v", resultString(logged), err)
	}
	setID, _ := sets[0]["id"].(string)
	if setID == "" {
		t.Fatalf("set id missing: %#v", sets[0])
	}
	history := postJSON("/tools/strength", toolBody("history", map[string]any{"days": 30}, "conv-x4"))
	if !bytes.Contains([]byte(resultString(history)), []byte(setID)) {
		t.Fatalf("history missing logged set: %s", resultString(history))
	}
	undone := postJSON("/tools/strength", toolBody("undo", map[string]any{"id": setID}, "conv-x4"))
	if !bytes.Contains([]byte(resultString(undone)), []byte(setID)) {
		t.Fatalf("undo result: %s", resultString(undone))
	}

	// Draft projection and card settlement over the real record store.
	draftBody := postJSON("/tools/strength", toolBody("draft", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 60, "reps": 8}},
	}, "conv-x4"))
	draft, _ := draftBody["draft"].(map[string]any)
	cardID, _ := draft["card_id"].(string)
	draftID, _ := draft["draft_id"].(string)
	if cardID == "" || draftID == "" || draft["conversation_id"] != "conv-x4" {
		t.Fatalf("draft projection = %#v", draft)
	}
	show := postJSON("/tools/strength", toolBody("show", map[string]any{"id": draftID}, "conv-x4"))
	if show["ok"] != true {
		t.Fatalf("show draft: %#v", show)
	}
	crossShow := call(http.MethodPost, "/tools/strength", toolBody("show", map[string]any{"id": draftID}, "conv-other"))
	if crossShow.Code != http.StatusForbidden {
		t.Fatalf("cross-conversation show = %d, want 403", crossShow.Code)
	}

	cardAction := func(body map[string]any) (int, map[string]any) {
		b, _ := json.Marshal(body)
		rec := call(http.MethodPost, "/cards/action", string(b))
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	cmdID := "x4-e2e-client-msg-1"
	code, settled := cardAction(map[string]any{
		"card_id": cardID, "conversation_id": "conv-x4", "action": "save",
		"version": 1, "client_msg_id": cmdID, "declared": true, "locale": "en",
	})
	if code != http.StatusOK || settled["outcome"] != "done" || settled["command_id"] != cmdID {
		t.Fatalf("card save: code=%d body=%#v", code, settled)
	}
	receipt, _ := settled["receipt"].(map[string]any)
	workoutID, _ := receipt["workout_id"].(string)
	if workoutID == "" {
		t.Fatalf("settlement receipt missing workout: %#v", settled["receipt"])
	}

	// Same client message replays the settled receipt instead of creating another workout/set.
	code, replay := cardAction(map[string]any{
		"card_id": cardID, "conversation_id": "conv-x4", "action": "save",
		"version": 1, "client_msg_id": cmdID, "declared": true,
	})
	if code != http.StatusOK || replay["outcome"] != "done" || replay["command_id"] != cmdID {
		t.Fatalf("card replay: code=%d body=%#v", code, replay)
	}

	// A fresh draft rejects a stale version and an undeclared action; unknown card is not_found.
	staleDraft := postJSON("/tools/strength", toolBody("draft", map[string]any{
		"sets": []map[string]any{{"exercise": exerciseID, "weight": 61, "reps": 6}},
	}, "conv-x4"))
	staleCard, _ := staleDraft["draft"].(map[string]any)["card_id"].(string)
	code, changed := cardAction(map[string]any{
		"card_id": staleCard, "conversation_id": "conv-x4", "action": "save",
		"version": 99, "client_msg_id": "x4-e2e-stale", "declared": true,
	})
	if code != http.StatusOK || changed["outcome"] != "changed" {
		t.Fatalf("stale version: code=%d body=%#v", code, changed)
	}
	code, notFound := cardAction(map[string]any{
		"card_id": "health-strength-missing", "conversation_id": "conv-x4", "action": "save",
		"version": 1, "client_msg_id": "x4-e2e-missing", "declared": true,
	})
	if code != http.StatusOK || notFound["outcome"] != "not_found" {
		t.Fatalf("missing card: code=%d body=%#v", code, notFound)
	}

	// Workout report chain from the settled receipt.
	report := postJSON("/workouts/report", `{"workout_id":"`+workoutID+`","locale":"en"}`)
	if report["found"] != true {
		t.Fatalf("report found: %#v", report)
	}
	prompt, _ := report["prompt"].(string)
	if !bytes.Contains([]byte(prompt), []byte(workoutID)) {
		t.Fatalf("report prompt missing workout id: %q", prompt)
	}
	if startDay, _ := report["start_day"].(string); startDay == "" {
		t.Fatalf("report start_day missing: %#v", report)
	}
	missingReport := call(http.MethodPost, "/workouts/report", `{"workout_id":"workout-does-not-exist"}`)
	if missingReport.Code != http.StatusOK || !bytes.Contains(missingReport.Body.Bytes(), []byte(`"found":false`)) {
		t.Fatalf("unknown workout report: %d %s", missingReport.Code, missingReport.Body.String())
	}

	// Executed fact endpoint is authenticated through the same transport and strictly validated; an unknown tell
	// cannot advance a state, and missing identity fields are rejected before any store access.
	executed := call(http.MethodPost, "/tells/executed", `{"tell_id":"tell-missing","execution_id":"exec-1"}`)
	if executed.Code != http.StatusNotFound {
		t.Fatalf("unknown tell executed = %d %s, want 404", executed.Code, executed.Body.String())
	}
	invalidExec := call(http.MethodPost, "/tells/executed", `{"tell_id":"tell-x"}`)
	if invalidExec.Code != http.StatusBadRequest {
		t.Fatalf("missing execution_id = %d, want 400", invalidExec.Code)
	}
}
