package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Synthetic English fixtures for kb.recent's optional by_observed mode.
func seedObservedDoc(t *testing.T, e *kb.Engine, id string, at, seen time.Time) {
	t.Helper()
	it := &kb.Item{
		Kind:    kb.KindDoc,
		ID:      id,
		Title:   "Synthetic doc " + id,
		Content: "Synthetic body stored for " + id,
		At:      at,
		Seen:    seen,
	}
	if err := e.Store.PutItem(it); err != nil {
		t.Fatalf("put %s: %v", id, err)
	}
}

func recentIDs(t *testing.T, out any) []string {
	t.Helper()
	res, ok := out.(assistantwire.KBRecentResult)
	if !ok {
		t.Fatalf("result type %T", out)
	}
	ids := make([]string, 0, len(res.Items))
	for _, en := range res.Items {
		ids = append(ids, en.Kind+"/"+en.ID)
	}
	return ids
}

func callRecent(t *testing.T, s *Component, raw string) (assistantwire.KBRecentResult, error) {
	t.Helper()
	out, ok, err := s.Request(context.Background(), assistantwire.MethodKBRecent, json.RawMessage(raw))
	if err != nil {
		return assistantwire.KBRecentResult{}, err
	}
	if !ok {
		t.Fatal("kb.recent was not handled")
	}
	return out.(assistantwire.KBRecentResult), nil
}

func TestKBRPCRecentByObservedFiltersSortsAndPaginates(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)

	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	since := now.Add(-24 * time.Hour)
	oldSource := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	// Written at the source weeks ago but first stored inside the window.
	seedObservedDoc(t, e, "late-stored-10", oldSource, now.Add(-2*time.Hour))
	seedObservedDoc(t, e, "late-stored-09", oldSource, now.Add(-3*time.Hour))
	// Inclusive lower boundary: Seen exactly at since.
	seedObservedDoc(t, e, "boundary-in", oldSource, since)
	// Exclusive upper boundary: observed exactly at until.
	seedObservedDoc(t, e, "boundary-out", oldSource, now.Add(-1*time.Hour))
	// Old in both source and observed time.
	seedObservedDoc(t, e, "old-everywhere", oldSource, oldSource)

	sinceJSON := since.Format(time.RFC3339)

	// Default mode stays source-time based: every doc has an old At.
	def, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(def.Items) != 0 || def.Total != 0 {
		t.Fatalf("default recent must keep source-time behavior, got %v total=%d", recentIDs(t, def), def.Total)
	}

	// by_observed keeps the stored-time pickups, newest observed first.
	obs, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs/boundary-out", "docs/late-stored-10", "docs/late-stored-09", "docs/boundary-in"}
	if got := recentIDs(t, obs); strings.Join(got, ",") != strings.Join(want, ",") || obs.Total != 4 {
		t.Fatalf("observed ids = %v total=%d, want %v", got, obs.Total, want)
	}
	if obs.NextOffset != nil {
		t.Fatalf("no paging expected, next=%v", *obs.NextOffset)
	}

	// The upper bound is exclusive on observed time: the entry at exactly until
	// drops out and the rest keep observed order.
	untilJSON := now.Add(-1 * time.Hour).Format(time.RFC3339)
	bounded, err := callRecent(t, s, `{"since":"`+sinceJSON+`","until":"`+untilJSON+`","kinds":["docs"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, bounded); strings.Join(got, ",") != "docs/late-stored-10,docs/late-stored-09,docs/boundary-in" {
		t.Fatalf("observed until boundary ids = %v", got)
	}

	// Paging follows the observed ordering.
	p1, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"],"by_observed":true,"limit":2,"offset":0}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, p1); strings.Join(got, ",") != "docs/boundary-out,docs/late-stored-10" {
		t.Fatalf("page 1 = %v", got)
	}
	if p1.Total != 4 || p1.NextOffset == nil || *p1.NextOffset != 2 {
		t.Fatalf("page 1 total/next = %d/%v", p1.Total, p1.NextOffset)
	}
	p2, err := callRecent(t, s, `{"since":"`+sinceJSON+`","kinds":["docs"],"by_observed":true,"limit":2,"offset":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, p2); strings.Join(got, ",") != "docs/late-stored-09,docs/boundary-in" {
		t.Fatalf("page 2 = %v", got)
	}
	if p2.NextOffset != nil {
		t.Fatalf("last page must not offer another offset: %v", *p2.NextOffset)
	}
}

// An explicit false keeps the old source-time behavior; an unknown field is
// still rejected by strict decoding.
func TestKBRPCRecentByObservedFalseAndStrictDecoding(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	oldSource := now.Add(-30 * 24 * time.Hour)
	seedObservedDoc(t, e, "late", oldSource, now.Add(-time.Hour))
	since := now.Add(-24 * time.Hour).Format(time.RFC3339)

	explicitFalse, err := callRecent(t, s, `{"since":"`+since+`","kinds":["docs"],"by_observed":false}`)
	if err != nil {
		t.Fatal(err)
	}
	if explicitFalse.Total != 0 {
		t.Fatalf("by_observed:false must preserve source-time behavior, got %d", explicitFalse.Total)
	}

	_, err = callRecent(t, s, `{"since":"`+since+`","kinds":["docs"],"by_observd":true}`)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
		t.Fatalf("unknown field must be invalid_params, got %v", err)
	}
}

// Conflicting explicit modes are rejected instead of silently choosing one.
func TestKBRPCRecentConflictingModesInvalidParams(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	since := time.Now().Add(-time.Hour).Format(time.RFC3339)
	_, err := callRecent(t, s, `{"since":"`+since+`","by_observed":true,"by_modified":true}`)
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != bus.CodeInvalidParams {
		t.Fatalf("both modes = %v, want invalid_params", err)
	}
	if err != nil && !strings.Contains(err.Error(), "by_observed") {
		t.Fatalf("error should name the conflict: %v", err)
	}
}

// Entry kinds without a first-seen timestamp fall back to their update time.
// Chats carry no Seen, so observed mode behaves like the source feed for them.
func TestKBRPCRecentByObservedFallsBackWithoutFirstSeen(t *testing.T) {
	s := kbServiceOn(t, newFakeHub(), newKBStore(), t.TempDir(), nil)
	e := kbEng(t, s)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	if err := e.Store.PutChat(&kb.Chat{ID: "synthetic-chat", Name: "Synthetic Chat", LastAt: now.Add(-30 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	since := now.Add(-24 * time.Hour).Format(time.RFC3339)
	obs, err := callRecent(t, s, `{"since":"`+since+`","kinds":["chats"],"by_observed":true}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, obs); strings.Join(got, ",") != "chats/synthetic-chat" {
		t.Fatalf("chat fallback ids = %v", got)
	}

	def, err := callRecent(t, s, `{"since":"`+since+`","kinds":["chats"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := recentIDs(t, def); strings.Join(got, ",") != "chats/synthetic-chat" {
		t.Fatalf("default chat ids = %v", got)
	}
}

// The recent-read cache key separates the observed mode from the source-time
// and modified modes so a cached page can never be served for another mode.
func TestKBRecentParamsKeyIncludesObservedMode(t *testing.T) {
	since := "2026-12-19T12:00:00Z"
	base := assistantwire.KBRecentParams{Since: since, Kinds: []string{"docs"}, Limit: 50}
	sourceKey := kbRecentParamsKey(base)
	observed := base
	observed.ByObserved = true
	observedKey := kbRecentParamsKey(observed)
	modified := base
	modified.ByModified = true
	modifiedKey := kbRecentParamsKey(modified)

	if sourceKey == observedKey || sourceKey == modifiedKey || observedKey == modifiedKey {
		t.Fatalf("keys must differ: source=%q observed=%q modified=%q", sourceKey, observedKey, modifiedKey)
	}
	if !strings.Contains(observedKey, "o=true") {
		t.Fatalf("observed key missing flag: %q", observedKey)
	}
	if !strings.Contains(sourceKey, "o=false") {
		t.Fatalf("source key missing explicit false flag: %q", sourceKey)
	}
}
