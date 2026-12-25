package missingreply

import (
	"testing"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestEmptyNudgeConfigResolve(t *testing.T) {
	on, off := true, false
	two, five, zero, seven := 2, 5, 0, 7
	for _, tc := range []struct {
		name        string
		cfg         emptyNudgeProfile
		wantEnabled bool
		wantMax     int
	}{
		{name: "unset defaults on and two", cfg: emptyNudgeProfile{}, wantEnabled: true, wantMax: 2},
		{name: "disabled", cfg: emptyNudgeProfile{Enabled: &off}, wantEnabled: false, wantMax: 2},
		{name: "explicit two", cfg: emptyNudgeProfile{Enabled: &on, MaxAttempts: &two}, wantEnabled: true, wantMax: 2},
		{name: "cap five", cfg: emptyNudgeProfile{MaxAttempts: &seven}, wantEnabled: true, wantMax: 5},
		{name: "zero normalizes to default", cfg: emptyNudgeProfile{MaxAttempts: &zero}, wantEnabled: true, wantMax: 2},
		{name: "five accepted", cfg: emptyNudgeProfile{MaxAttempts: &five}, wantEnabled: true, wantMax: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.cfg.Resolve()
			if got.Enabled() != tc.wantEnabled || got.MaxAttempts() != tc.wantMax {
				t.Fatalf("Resolve = (enabled=%v max=%d), want (%v,%d)", got.Enabled(), got.MaxAttempts(), tc.wantEnabled, tc.wantMax)
			}
		})
	}
	for _, n := range []int{1, 2, 3, 4, 5} {
		if !ValidMaxAttempts(n) {
			t.Fatalf("ValidMaxAttempts(%d) = false", n)
		}
	}
	for _, n := range []int{0, -1, 6, 99} {
		if ValidMaxAttempts(n) {
			t.Fatalf("ValidMaxAttempts(%d) = true", n)
		}
	}
}

func TestMissingReplyEpisodeCountsMultipleNudges(t *testing.T) {
	owner := proto.Item{ID: "u1#0", Seq: 1, Role: "user", Kind: proto.KindText, Text: "Summarize the run.", ClientMsgID: "app-1"}
	nudge := func(id string, seq int) proto.Item {
		text := prompts.RenderAssistantAnswerAgain(prompts.AssistantAnswerAgain{Language: "en"})
		return proto.Item{ID: id, Seq: seq, Role: "user", Kind: proto.KindText, Text: text, Injected: &proto.Injected{Kind: proto.InjectedSystem, State: "answer_again"}}
	}
	empty := func(id string, seq int) proto.Item {
		return proto.Item{ID: id, Seq: seq, Role: "assistant", Kind: proto.KindText, Text: " \n "}
	}
	ep, ok := missingReplyEpisodeOf([]proto.Item{owner, nudge("u4#0", 4), empty("a5#0", 5), nudge("u6#0", 6), empty("a7#0", 7)})
	if !ok {
		t.Fatal("owner plus two nudges must parse as one episode")
	}
	if ep.nudges != 2 || ep.owner.ID != owner.ID || len(ep.tail) != 1 || ep.tail[0].ID != "a7#0" {
		t.Fatalf("episode = %+v", ep)
	}
	if !missingFinalReply(ep.tail) {
		t.Fatal("the last whitespace-only tail must still count as missing")
	}
}
