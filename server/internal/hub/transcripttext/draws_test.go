package transcripttext_test

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/hub/transcripttext"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func declares(features ...string) func(string) bool {
	return func(f string) bool { return strings.Contains(" "+strings.Join(features, " ")+" ", " "+f+" ") }
}

// everything is a client that declared every feature.
func everything() transcripttext.Draws {
	return transcripttext.DrawsOf("", func(string) bool { return true })
}

func visualReply() []proto.Item {
	return []proto.Item{
		{ID: "u#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Which region is slow?"},
		{ID: "a#0", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: "Europe is."},
		{ID: "a#1", Seq: 2, Role: "assistant", Kind: proto.KindVisualization, Visualization: &proto.Visualization{Path: "latency.html", Title: "Latency\n by region"}},
		{ID: "a#2", Seq: 2, Role: "assistant", Kind: proto.KindVisualization, Visualization: &proto.Visualization{Path: `C:\pages\errors.html`}},
		{ID: "b#0", Seq: 3, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Bash"},
		{ID: "c#0", Seq: 4, Role: "assistant", Kind: proto.KindVisualization, Visualization: &proto.Visualization{Path: "/home/u/.codex/visualizations/2026/12/24/s/sales.html", Title: "Sales"}},
	}
}

// An app that does not draw a reply's pages is told of each in the reply's own words, so the reply says no less than the
// line the agent wrote; not as an item of its own, which the apps would take for the turn's answer.
func TestAReplysPagesAreNamedToAnAppThatDoesNotDrawThem(t *testing.T) {
	items := visualReply()
	got := transcripttext.ClientItems(i18n.En, transcripttext.DrawsOf("ios-app", declares("tool_views")), items)
	if len(got) != 4 {
		t.Fatalf("%d items: %+v", len(got), got)
	}
	want := "Europe is.\n\n“Latency by region” is a page this app can't show yet. Open this chat in the web app to see it." +
		"\n\n“errors.html” is a page this app can't show yet. Open this chat in the web app to see it."
	if got[1].ID != "a#0" || got[1].Text != want {
		t.Errorf("reply %q", got[1].Text)
	}
	// A reply of a page alone has no words to join: the page becomes them.
	alone := got[3]
	if alone.ID != "c#0" || alone.Kind != proto.KindText || alone.Role != "assistant" || alone.Visualization != nil || !strings.HasPrefix(alone.Text, "“Sales” is a page") {
		t.Errorf("a page alone: %+v", alone)
	}
	if items[1].Text != "Europe is." || items[2].Visualization == nil || items[5].Kind != proto.KindVisualization {
		t.Error("the node's slice was written to")
	}
	for _, l := range []i18n.Lang{i18n.ZhHans, i18n.Ja} {
		reply := transcripttext.ClientItems(l, transcripttext.DrawsOf("android", declares()), items)[1].Text
		if !strings.Contains(reply, "「Latency by region」") || !strings.Contains(reply, "「errors.html」") {
			t.Errorf("%s: %q", l, reply)
		}
	}
}

// The web and HarmonyOS showed the kind before an app could say it does; any other app says so.
func TestPagesReachAnAppThatDrawsThem(t *testing.T) {
	items := visualReply()
	for name, draws := range map[string]transcripttext.Draws{
		"the web":           transcripttext.DrawsOf("web", declares("tool_views", "persona_card_ring", "closeout.markdown.v1")),
		"HarmonyOS":         transcripttext.DrawsOf("harmony", declares("tool_views", "persona_card_ring", "closeout.markdown.v1")),
		"an app that draws": transcripttext.DrawsOf("android", declares("tool_views", "persona_card_ring", "closeout.markdown.v1", "visualizations")),
	} {
		if got := transcripttext.ClientItems(i18n.En, draws, items); &got[0] != &items[0] {
			t.Errorf("%s got a rewritten copy: %+v", name, got)
		}
	}
	plain := items[:2]
	if got := transcripttext.ClientItems(i18n.En, transcripttext.DrawsOf("ios-app", declares("tool_views", "persona_card_ring", "closeout.markdown.v1")), plain); &got[0] != &plain[0] {
		t.Error("a chat without pages was copied")
	}
}

// Tool views reach only a client that asked for them, and the node's slice stays as it was.
func TestToolViewsReachOnlyAClientThatDrawsThem(t *testing.T) {
	lat, lon := 39.9, 116.3
	view := wire.View{Fallback: "Route", Sections: []wire.Section{{Items: []wire.Component{{Type: wire.ComponentMap, Markers: []wire.MapMarker{{ID: "p1", Lat: &lat, Lon: &lon, Label: "Home"}}}}}}}
	items := []proto.Item{
		{ID: "r1", Seq: 1, Role: "user", Kind: proto.KindToolResult, Text: "ok", ToolViews: []wire.View{view}},
		{ID: "f1", Seq: 2, Role: "assistant", Kind: proto.KindFold, Fold: &proto.Fold{Items: 2, Tools: 1, ThroughSeq: 2, ThroughID: "r1", ToolNames: []string{"amap_route"}, Changes: []proto.FoldChange{},
			ToolViews: []proto.FoldToolView{{ItemID: "r1", ToolUseID: "u1", Tool: "amap_route", View: view}}}},
	}
	if got := transcripttext.ClientItems(i18n.En, everything(), items); &got[0] != &items[0] {
		t.Fatal("client with tool_views got unnecessary copy")
	}
	stripped := transcripttext.ClientItems(i18n.En, transcripttext.DrawsOf("", func(f string) bool { return f != proto.FeatureToolViews }), items)
	if len(stripped[0].ToolViews) != 0 || len(stripped[1].Fold.ToolViews) != 0 {
		t.Fatalf("expected tool views stripped for legacy client: %+v", stripped)
	}
	if len(items[0].ToolViews) != 1 || len(items[1].Fold.ToolViews) != 1 {
		t.Fatal("node slice or fold mutated while stripping tool views")
	}
}
