package modelretry_test

import (
	"fmt"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/scheduledrun"
	"github.com/nwverse/persona/server/internal/assistant/startfailure"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modelretry"
	"github.com/nwverse/persona/server/internal/turnerr"
	"pgregory.net/rapid"
)

func TestBrokenStreamContinues(t *testing.T) {
	if got := turnerr.TurnErrorCode("stream-id: 401; HTTP 400"); got != "" {
		t.Fatalf("spurious auth failure: %s", got)
	}
	for id := 400; id <= 599; id++ {
		text := fmt.Sprintf("stream error: stream ID %d; INTERNAL_ERROR; received from peer", id)
		if !modelretry.Temporary(text) || modelretry.RateLimited(text) || modelretry.UpstreamServerError(text) ||
			turnerr.TurnErrorCode(text) != "" || !turnerr.TransientError(text) || turnerr.RateLimitTurnText(text) ||
			scheduledrun.ClassifyTransientErrorText(text) != "network" || scheduledrun.IsLauncherFallbackDeniedText(text) ||
			startfailure.ReadsPassing(fmt.Sprintf("stream_id=%d", id)) || assistantwire.ToolSearchRefused(text+" tool_search") {
			t.Errorf("stream number changed recovery: %s", text)
		}
	}
}

func TestStreamDoesNotChangeRecovery(t *testing.T) {
	type decision struct {
		permanent, temporary, limited, upstream, overloaded, gateway, passing, continued, denied bool
		scheduled, turn                                                                          string
	}
	classify := func(s string) decision {
		return decision{modelretry.Permanent(s), modelretry.Temporary(s), modelretry.RateLimited(s), modelretry.UpstreamServerError(s),
			modelretry.Overloaded(s), modelretry.GatewayOrUpstreamFailure(s), startfailure.ReadsPassing(s), turnerr.TransientError(s),
			scheduledrun.IsLauncherFallbackDeniedText(s), scheduledrun.ClassifyTransientErrorText(s), turnerr.TurnErrorCode(s)}
	}
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.IntRange(400, 599).Draw(t, "id")
		status := fmt.Sprintf("HTTP %d", rapid.IntRange(400, 599).Draw(t, "status"))
		for _, s := range []string{fmt.Sprintf("stream-id: %d; %s", id, status), fmt.Sprintf("%s ... stream_id=%d", status, id)} {
			if got, want := classify(s), classify(status); got != want {
				t.Fatalf("%s: %+v, want %+v", s, got, want)
			}
		}
	})
}
