package devices

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyProfileUsageDoesNotBorrowDefaultOrSiblingWindows(t *testing.T) {
	read := func(source, model string, used float64) proto.UsageAccount {
		return proto.UsageAccount{Local: true, Origin: "box/source/" + source, Windows: []proto.UsageWindow{
			{Model: model, WindowMinutes: 300, UsedPercent: used},
		}}
	}
	profiles := []assistantwire.AgyProfileView{{Launcher: "agy"}, {ID: "one", Launcher: "agy@one"}, {ID: "two", Launcher: "agy@two"}}
	addAgyProfileUsage(profiles, []proto.UsageAccount{{Provider: "antigravity", LocalReadings: []proto.UsageAccount{
		read("runtime:agy", "gemini", 12),
		read("agy-profile:one", "gemini", 40),
		read("agy-profile:two", "claude/gpt", 84),
	}}}, "box")
	if a, b, c := profiles[0], profiles[1], profiles[2]; a.Gemini5h == nil || *a.Gemini5h != 12 ||
		b.Gemini5h == nil || *b.Gemini5h != 40 || b.ClaudeGPT5h != nil ||
		c.Gemini5h != nil || c.ClaudeGPT5h == nil || *c.ClaudeGPT5h != 84 {
		t.Fatalf("readings crossed accounts: %+v", profiles)
	}
}

func TestAgyProfilesHTTPRejectsUnknownInputBeforeCallingNode(t *testing.T) {
	d := newTestDevices(t)
	node := &testNode{}
	connectedMachine(t, d, "box", node)
	handler := d.Handler(http.NotFoundHandler())
	req := httptest.NewRequest(http.MethodPatch, "/api/v1/machines/box/agy-profiles", strings.NewReader(`{"token":"fixture"}`))
	out := httptest.NewRecorder()
	handler.ServeHTTP(out, req)
	if out.Code != http.StatusBadRequest || strings.Contains(out.Body.String(), "fixture") || len(node.seen("agy.profiles")) != 0 {
		t.Fatalf("unexpected response or node calls: %d %s %v", out.Code, out.Body, node.seen("agy.profiles"))
	}
}
