package sessionexec

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/sessionhistory/historywire"
)

func TestParseHistoryParamsAndSourceAllowList(t *testing.T) {
	if p, err := ParseHistoryParams(nil); err != nil || p != (HistoryParams{}) {
		t.Fatalf("empty raw = (%+v, %v), want zero", p, err)
	}
	if _, err := ParseHistoryParams(json.RawMessage(`{bad`)); err == nil {
		t.Fatal("malformed JSON must return an error")
	}
	p, err := ParseHistoryParams(json.RawMessage(`{"source":"traex","limit":25,"assistant":true}`))
	if err != nil || p.Source != HistorySourceTraex || p.Limit != 25 || !p.Assistant {
		t.Fatalf("parsed = (%+v, %v)", p, err)
	}
	for _, valid := range []string{"", historywire.SourceClaude, historywire.SourceCodex, historywire.SourceRuntime, HistorySourceTraex, HistorySourceOmp, HistorySourceCursor} {
		if !ValidHistorySource(valid) {
			t.Errorf("ValidHistorySource(%q) = false, want true", valid)
		}
	}
	if ValidHistorySource("unknown-source") {
		t.Error("ValidHistorySource(unknown-source) = true, want false")
	}
	if err := UnknownHistorySourceError("bogus"); !errors.Is(err, historywire.ErrInvalid) || !strings.Contains(err.Error(), "bogus") {
		t.Fatalf("UnknownHistorySourceError = %v, want ErrInvalid mentioning bogus", err)
	}
}

func TestFinalizeHistoryAnswers(t *testing.T) {
	longTitle := strings.Repeat("hello world ", 60)
	ans := FinalizeHistoryAnswer(historywire.Answer{
		Rows: []historywire.Row{
			{Source: historywire.SourceRuntime, Runtime: "dsh", Session: proto.Session{Title: longTitle}},
			{Source: historywire.SourceClaude, Session: proto.Session{Title: "  kept  "}},
			{Source: historywire.SourceCodex, Session: proto.Session{Agent: "custom", Title: "explicit"}},
		},
	})
	if ans.Rows[0].Session.Agent != "dsh" {
		t.Fatalf("runtime fallback agent = %q, want dsh", ans.Rows[0].Session.Agent)
	}
	if ans.Rows[1].Session.Agent != historywire.SourceClaude {
		t.Fatalf("source fallback agent = %q, want claude", ans.Rows[1].Session.Agent)
	}
	if ans.Rows[2].Session.Agent != "custom" {
		t.Fatalf("explicit agent overwritten: %q", ans.Rows[2].Session.Agent)
	}
	if len(ans.Rows[0].Session.Title) >= len(longTitle) {
		t.Fatalf("title was not bounded by transcript.ListTitle: len=%d", len(ans.Rows[0].Session.Title))
	}

	asst := FinalizeAssistantHistoryAnswer(historywire.Answer{
		Rows: []historywire.Row{{Source: historywire.SourceClaude, Session: proto.Session{Title: longTitle}}},
	})
	if asst.Rows[0].Session.Agent != "" {
		t.Fatalf("assistant finalizer must not invent Agent, got %q", asst.Rows[0].Session.Agent)
	}
	if len(asst.Rows[0].Session.Title) >= len(longTitle) {
		t.Fatalf("assistant title was not bounded: len=%d", len(asst.Rows[0].Session.Title))
	}
}

func TestAssistantHistoryRuntimeKeep(t *testing.T) {
	sub := &proto.Session{SessionID: "sub-1", Assistant: true, ParentSessionID: "parent-1", IsSubagent: true}
	if AssistantHistoryRuntimeKeep(sub, func(string) bool { return true }) {
		t.Fatal("assistant subagent must be excluded")
	}
	if !AssistantHistoryRuntimeKeep(&proto.Session{SessionID: "s1", Assistant: true, PaneID: "w1:p1"}, nil) {
		t.Fatal("explicit Assistant:true must be kept")
	}
	if AssistantHistoryRuntimeKeep(&proto.Session{SessionID: "s2", PaneID: "w1:p1", Cwd: "/home/u/.persona/assistant"}, func(string) bool { return true }) {
		t.Fatal("row with PaneID must be excluded unless explicitly marked Assistant")
	}
	if !AssistantHistoryRuntimeKeep(&proto.Session{SessionID: "s3", Cwd: "/home/u/.persona/assistant"}, nil) {
		t.Fatal("assistant cwd must be kept")
	}
	if !AssistantHistoryRuntimeKeep(&proto.Session{SessionID: "s4", Cwd: "/work/repo"}, func(id string) bool { return id == "s4" }) {
		t.Fatal("fallback runtimeAssistant predicate must be honored")
	}
	if AssistantHistoryRuntimeKeep(&proto.Session{SessionID: "s5", Cwd: "/work/repo"}, func(string) bool { return false }) {
		t.Fatal("ordinary agent row must be excluded")
	}
}
