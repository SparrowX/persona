package healthtell

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/views"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/healthhost"
)

// reportTransport is the claimed plugin's /workouts/report surface.
type reportTransport struct {
	body string
}

func (t *reportTransport) ServeInternalHTTP(w http.ResponseWriter, _ *http.Request, _, _ string, _ http.Header) error {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(t.body))
	return nil
}

// reportClaimHost supplies only the ClaimHost surface WorkoutReport uses.
type reportClaimHost struct {
	*fakeHost
	transport healthhost.CompatTransport
}

func (h *reportClaimHost) Claimed(context.Context) bool { return true }
func (h *reportClaimHost) ClaimSpaceKnown(context.Context, string, string) (string, bool) {
	return "health", true
}
func (h *reportClaimHost) ClaimGuest(context.Context, string, string) (bool, error) {
	return false, nil
}
func (h *reportClaimHost) ClaimVisitor(context.Context, string, string) string { return "" }
func (h *reportClaimHost) ClaimViewStore() views.ViewStore                     { return nil }
func (h *reportClaimHost) ClaimToolSource() any                                { return h.transport }
func (h *reportClaimHost) ClaimConversationEvent(context.Context, string, assistantwire.AssistantViewEvent) {
}
func (h *reportClaimHost) ClaimCardShown(context.Context, assistantwire.StrengthCard) {}
func (h *reportClaimHost) LegacyHealthOn(context.Context) bool                        { return false }
func (h *reportClaimHost) LegacyTool(context.Context, healthhost.ToolCall) (string, error) {
	return "", nil
}
func (h *reportClaimHost) LegacyWorkoutReport(context.Context, string, string) (assistantwire.StrengthReportPrompt, bool, error) {
	return assistantwire.StrengthReportPrompt{}, false, nil
}
func (h *reportClaimHost) LegacyCardAction(context.Context, healthhost.CardAction) (healthhost.CardResult, error) {
	return healthhost.CardResult{}, nil
}

// TestParseReportStartDayNegativeOffset pins the civil day in the owner zone:
// UTC-midnight parsing shifted America/Los_Angeles reports to the previous day.
func TestParseReportStartDayNegativeOffset(t *testing.T) {
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	got, err := parseReportStartDay("2026-12-23", la)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 23, 0, 0, 0, 0, la)
	if !got.Equal(want) {
		t.Fatalf("start = %v, want %v", got, want)
	}
	if day := got.In(la).Format("2006-01-02"); day != "2026-12-23" {
		t.Fatalf("owner-zone day = %q, want 2026-12-23", day)
	}

	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	got, err = parseReportStartDay("2026-12-23", tokyo)
	if err != nil {
		t.Fatal(err)
	}
	if day := got.In(tokyo).Format("2006-01-02"); day != "2026-12-23" {
		t.Fatalf("positive-offset day = %q", day)
	}

	got, err = parseReportStartDay("2026-12-23", nil)
	if err != nil || got.Format("2006-01-02") != "2026-12-23" {
		t.Fatalf("nil location start = %v err=%v", got, err)
	}
	if _, err := parseReportStartDay("2026-13-40", la); err == nil {
		t.Fatal("invalid day parsed")
	}
}

// TestWorkoutReportKeepsStartDayInOwnerZone drives the claimed report through
// the component and verifies the returned start instant routes the task to
// the same local day despite a negative UTC offset.
func TestWorkoutReportKeepsStartDayInOwnerZone(t *testing.T) {
	c, h, _ := newFake(t)
	la, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	h.SetLocation(la)
	ch := &reportClaimHost{
		fakeHost:  h,
		transport: &reportTransport{body: `{"found":true,"prompt":"report prompt","start_day":"2026-12-23"}`},
	}
	c.SetClaimHost(ch)

	prompt, ok, err := c.WorkoutReport(context.Background(), "workout-1", "en")
	if err != nil || !ok {
		t.Fatalf("report = %+v ok=%v err=%v", prompt, ok, err)
	}
	if prompt.Prompt != "report prompt" {
		t.Fatalf("prompt = %q", prompt.Prompt)
	}
	if day := prompt.Start.In(la).Format("2006-01-02"); day != "2026-12-23" {
		t.Fatalf("start day = %q, want 2026-12-23 (start=%v)", day, prompt.Start)
	}
}

// TestWorkoutReportMissingPluginWorkoutIsEmptyAnswer keeps found=false a clean
// empty result rather than an error.
func TestWorkoutReportMissingPluginWorkoutIsEmptyAnswer(t *testing.T) {
	c, h, _ := newFake(t)
	ch := &reportClaimHost{
		fakeHost:  h,
		transport: &reportTransport{body: `{"found":false}`},
	}
	c.SetClaimHost(ch)
	prompt, ok, err := c.WorkoutReport(context.Background(), "workout-missing", "en")
	if err != nil || ok || prompt.Prompt != "" {
		t.Fatalf("missing report = %+v ok=%v err=%v", prompt, ok, err)
	}
}
