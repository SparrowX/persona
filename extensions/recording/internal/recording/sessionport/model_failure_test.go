package sessionport

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"
)

// What a failed call says about the next one goes by the host's code, whatever the message says.
func TestModelFailureOf(t *testing.T) {
	body := ""
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "m.sock"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(body))
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	client, err := NewClient(ln.Addr().String(), "grant")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	answer := func(code string) string {
		return fmt.Sprintf(`{"error":%q,"message":"refused, paused, unavailable, timeout"}`, code)
	}
	for _, tc := range []struct {
		name, body string
		want       ModelFailure
	}{
		{"the provider's error", answer("model_failed"), ModelFailedOnTheWay},
		{"the host's own error", answer("internal"), ModelFailedOnTheWay},
		{"no code", `not JSON`, ModelFailedOnTheWay},
		{"no model", answer("model_unavailable"), ModelNone},
		{"no such port", answer("unsupported"), ModelNone},
		{"the spending cap is reached", answer("spending_cap_exceeded"), ModelNone},
		{"paused", answer("model_paused"), ModelPaused},
		{"refused", answer("model_refused"), ModelRefused},
		{"out of time", answer("timeout"), ModelTimedOut},
		{"no JSON", answer("invalid_output"), ModelNoJSON},
	} {
		body = tc.body
		_, err := client.AssignedModel(t.Context(), ModelSlotTitle, ModelCompleteInput{})
		if got := ModelFailureOf(err); err == nil || got != tc.want {
			t.Errorf("%s: %s (%v), want %s", tc.name, got, err, tc.want)
		}
	}
}

// A host that is not there or does not answer says nothing about the input: only its own word that the model ran out of
// time does.
func TestModelFailureOfNoAnswer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gone.sock")
	client, err := NewClient(path, "grant")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if _, err := client.AssignedModel(t.Context(), ModelSlotTitle, ModelCompleteInput{}); err == nil || ModelFailureOf(err) != ModelFailedOnTheWay {
		t.Errorf("nobody there: %v is %s", err, ModelFailureOf(err))
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := client.AssignedModel(ctx, ModelSlotTitle, ModelCompleteInput{}); err == nil || ModelFailureOf(err) != ModelFailedOnTheWay {
		t.Errorf("no answer: %v is %s", err, ModelFailureOf(err))
	}
}
