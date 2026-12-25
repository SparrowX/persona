package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestAPICancellationBeforeRecordRun(t *testing.T) {
	a, tf, handler := newAPIApp(t)
	tf.f.setSelected([]string{"m-1a2b"})
	seedExplicitRunForCancellation(t, a)
	ctx, cancel := context.WithCancel(context.Background())
	a.fleet.nodes = cancelAfterNodes{fakeNodes: tf.nodes, cancel: cancel}
	req := httptest.NewRequest(http.MethodGet, "/search/laptop-zc/persona-extensions/conversation?q=quota", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestTimeout || !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("cancelled API response = %d %s, ctx=%v", rec.Code, rec.Body.String(), ctx.Err())
	}
	assertExplicitRunUnchangedAfterCancellation(t, a)
}

func TestParseQuery(t *testing.T) {
	got, err := parseQuery("")
	if err != nil || len(got) != 0 {
		t.Fatalf("empty query = %v, %v", got, err)
	}
	got, err = parseQuery("q=hello+world&q=again&since=7d")
	if err != nil {
		t.Fatalf("parseQuery valid: %v", err)
	}
	if got["q"] != "hello world again" || got["since"] != "7d" {
		t.Fatalf("unexpected parsed query: %v", got)
	}
	if _, err := parseQuery("bad\x7fvalue"); err == nil {
		t.Fatal("expected error for control character in query")
	}
}

func TestHubClientMachinesCanceledContext(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer srv.Close()
	defer close(release)

	c := &hubClient{base: srv.URL, token: "test-token", client: srv.Client()}

	// Pre-canceled context returns context.Canceled immediately without hitting the server.
	preCtx, preCancel := context.WithCancel(context.Background())
	preCancel()
	if _, err := c.Machines(preCtx); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled Machines err = %v, want context.Canceled", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("pre-canceled request hit server %d time(s), want 0", hits.Load())
	}

	// In-flight cancellation aborts the blocking request with context.Canceled.
	inFlightCtx, inFlightCancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.Machines(inFlightCtx)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		inFlightCancel()
		t.Fatal("server did not receive in-flight request")
	}
	inFlightCancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("in-flight canceled Machines err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Machines did not return promptly after context cancellation")
	}
}
