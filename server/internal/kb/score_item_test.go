package kb

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/kbwire"
)

func authoredBody(nonWhitespace, totalBytes int) string {
	if totalBytes < nonWhitespace {
		totalBytes = nonWhitespace
	}
	return strings.Repeat("a", nonWhitespace) + strings.Repeat(" ", totalBytes-nonWhitespace)
}

func TestCalibrateItemScoreAuthoredDocumentFloors(t *testing.T) {
	validSignals := []string{kbwire.SignalAuthored}
	cases := []struct {
		name           string
		item           *Item
		importance     string
		relevance      int
		wantImportance string
		wantRelevance  int
	}{
		{
			name:       "short body bytes do not qualify",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(150, 499)},
			importance: "P3", relevance: 10, wantImportance: "P3", wantRelevance: 10,
		},
		{
			name:       "too little non-whitespace text does not qualify",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(149, 500)},
			importance: "P3", relevance: 10, wantImportance: "P3", wantRelevance: 10,
		},
		{
			name:       "whitespace-only shell does not qualify",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: strings.Repeat(" ", 600), BodyBytes: 600},
			importance: "P3", relevance: 10, wantImportance: "P3", wantRelevance: 10,
		},
		{
			name:       "exact short-body threshold gets the ordinary floor",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(150, 500)},
			importance: "P3", relevance: 54, wantImportance: "P2", wantRelevance: 55,
		},
		{
			name:       "exact long-body threshold gets the higher floor",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(150, 2048)},
			importance: "P3", relevance: 59, wantImportance: "P2", wantRelevance: 60,
		},
		{
			name:       "higher relevance and importance are preserved",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(200, 800)},
			importance: "P1", relevance: 88, wantImportance: "P1", wantRelevance: 88,
		},
		{
			name:       "higher relevance is not capped when importance rises",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(200, 800)},
			importance: "P3", relevance: 90, wantImportance: "P2", wantRelevance: 90,
		},
		{
			name:       "meeting is not promoted",
			item:       &Item{Kind: KindMeeting, Signals: validSignals, Content: authoredBody(200, 800)},
			importance: "P3", relevance: 10, wantImportance: "P3", wantRelevance: 10,
		},
		{
			name:       "document without authorship is not promoted",
			item:       &Item{Kind: KindDoc, Signals: []string{kbwire.SignalMentions}, Content: authoredBody(200, 800)},
			importance: "P3", relevance: 10, wantImportance: "P3", wantRelevance: 10,
		},
		{
			name: "locked item is returned untouched",
			item: &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(200, 800),
				Tagging: Tagging{Locked: true, Importance: "P1", Relevance: 90}},
			importance: "P3", relevance: 10, wantImportance: "P3", wantRelevance: 10,
		},
		{
			name: "locked importance keeps its stored value",
			item: &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(200, 800),
				Tagging: Tagging{Importance: "P1", LockedFields: []string{"importance"}}},
			importance: "P3", relevance: 10, wantImportance: "P1", wantRelevance: 55,
		},
		{
			name: "locked relevance keeps its stored value",
			item: &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(200, 800),
				Tagging: Tagging{Relevance: 10, LockedFields: []string{"relevance"}}},
			importance: "P3", relevance: 40, wantImportance: "P2", wantRelevance: 10,
		},
		{
			name:       "malformed relevance remains ignored",
			item:       &Item{Kind: KindDoc, Signals: validSignals, Content: authoredBody(200, 800)},
			importance: "P3", relevance: -1, wantImportance: "P2", wantRelevance: -1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotImportance, gotRelevance := calibrateItemScore(tc.item, tc.importance, tc.relevance)
			if gotImportance != tc.wantImportance || gotRelevance != tc.wantRelevance {
				t.Fatalf("calibrateItemScore() = %s/%d, want %s/%d",
					gotImportance, gotRelevance, tc.wantImportance, tc.wantRelevance)
			}
		})
	}
}

func TestTagItemsAppliesAuthoredDocumentScoreFloor(t *testing.T) {
	m := &tagReplyModel{fn: func(_ context.Context, _, _ string, out any) error {
		return json.Unmarshal([]byte(`{"items":[{"id":"docs/doc-score","importance":"P3","relevance":10,"tags":["synthetic"]}]}`), out)
	}}
	e := testEngine(t, m)
	it := &Item{
		Kind: KindDoc, ID: "doc-score", Title: "Synthetic authored document",
		Content: authoredBody(180, 600), Signals: []string{kbwire.SignalAuthored},
	}
	if err := e.Store.PutItem(it); err != nil {
		t.Fatal(err)
	}
	if _, err := e.TagItems(context.Background(), 1); err != nil {
		t.Fatalf("TagItems: %v", err)
	}
	got, ok := e.Store.Item(KindDoc, "doc-score")
	if !ok {
		t.Fatal("tagged document is missing")
	}
	if got.Importance != "P2" || got.Relevance != 55 {
		t.Fatalf("stored score = %s/%d, want P2/55", got.Importance, got.Relevance)
	}
}
