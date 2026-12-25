package recordingext

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
)

// The host's code says what failed; the words of its message never do.
func TestModelErrorsGoByTheHostsCode(t *testing.T) {
	classes := []error{summarywriter.ErrModelUnavailable, summarywriter.ErrModelPaused, summarywriter.ErrModelRefused, summarywriter.ErrModelTimeout, summarywriter.ErrModelNoObject, summarywriter.ErrModelFailed}
	for _, tc := range []struct {
		status        int
		code, message string
		want          error
	}{
		{422, "model_refused", "declined", summarywriter.ErrModelRefused},
		{502, "timeout", "timed out", summarywriter.ErrModelTimeout},
		{502, "invalid_output", "not JSON", summarywriter.ErrModelNoObject},
		{503, "model_paused", "quota", summarywriter.ErrModelPaused},
		{503, "model_unavailable", "no model", summarywriter.ErrModelUnavailable},
		{503, "unsupported", "no such port", summarywriter.ErrModelUnavailable},
		{502, "model_failed", "connect: connection refused", summarywriter.ErrModelFailed},
		{500, "internal", "failed to connect: dial tcp: connection refused", summarywriter.ErrModelFailed},
		{500, "internal", "timeout: context deadline exceeded", summarywriter.ErrModelFailed},
		{500, "", "refused, paused, truncated, timeout", summarywriter.ErrModelFailed},
	} {
		m := modelHost(t, 5*time.Second, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(tc.status)
			_, _ = fmt.Fprintf(w, `{"error":%q,"message":%q}`, tc.code, tc.message)
		})
		_, err := m.CompleteJSON(t.Context(), purposeMeetingMinutes, "s", "u", 10)
		for _, class := range classes {
			if errors.Is(err, class) != (class == tc.want) {
				t.Errorf("%s %q: %v; is %v: %t", tc.code, tc.message, err, class, errors.Is(err, class))
			}
		}
	}
}

// What the asker of a question in a meeting is told goes by the same rule as the minutes' errors.
func TestAskErrorOf(t *testing.T) {
	for code, want := range map[string]string{
		"timeout": meetingroom.AskErrorModelTimeout, "model_paused": meetingroom.AskErrorModelUnavailable, "model_unavailable": meetingroom.AskErrorModelUnavailable,
		"spending_cap_exceeded": meetingroom.AskErrorModelUnavailable, "model_failed": meetingroom.AskErrorModelError, "invalid_output": meetingroom.AskErrorModelError,
	} {
		m := modelHost(t, 5*time.Second, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
			_, _ = fmt.Fprintf(w, `{"error":%q,"message":"503: unavailable, paused, timeout"}`, code)
		})
		_, err := m.sessions.AssignedModel(t.Context(), sessionport.ModelSlotAnswer, sessionport.ModelCompleteInput{})
		if told := askErrorOf(t.Context(), err); told != want {
			t.Errorf("%s: told %s, want %s", code, told, want)
		}
	}
	late, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	if told := askErrorOf(late, errors.New("anything")); told != meetingroom.AskErrorModelTimeout {
		t.Errorf("the question's own time ran out: told %s", told)
	}
	if err := classifyModelError(fmt.Errorf("stopping: %w", context.Canceled)); errors.Is(err, summarywriter.ErrModelFailed) || !errors.Is(err, context.Canceled) {
		t.Errorf("a stop is no failure: %v", err)
	}
}
