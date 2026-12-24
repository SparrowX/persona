package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// hubRedirectTestToken is a sentinel bearer secret. The assertions fail if it
// ever reaches the redirect target or appears in an error string.
const hubRedirectTestToken = "ats-redirect-secret-token-0123456789abcdef"

// hubRedirectCloseTransport wraps a response body so tests can prove the caller
// closes it. CheckRedirect returning http.ErrUseLastResponse leaves the 3xx
// response in the caller's hands, so closing it is the caller's job.
type hubRedirectCloseTransport struct {
	base   http.RoundTripper
	closed *atomic.Bool
}

func (t *hubRedirectCloseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	resp.Body = &hubRedirectCloseBody{ReadCloser: resp.Body, closed: t.closed}
	return resp, nil
}

type hubRedirectCloseBody struct {
	io.ReadCloser
	closed *atomic.Bool
}

func (b *hubRedirectCloseBody) Close() error {
	b.closed.Store(true)
	return b.ReadCloser.Close()
}

// trackHubBodyClose installs a tracking transport on client and returns the
// flag set when any response body it yields is closed.
func trackHubBodyClose(client *http.Client) *atomic.Bool {
	closed := &atomic.Bool{}
	base := client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client.Transport = &hubRedirectCloseTransport{base: base, closed: closed}
	return closed
}

// hubRedirectServers are two offline loopback servers on different ports:
// source answers 3xx and points at target, which must never be contacted. The
// different port matters because Go keeps the Authorization header for a
// same-host redirect that only changes port.
type hubRedirectServers struct {
	t *testing.T

	status int

	targetHits atomic.Int32
	sourceHits atomic.Int32

	mu         sync.Mutex
	targetAuth string
	sourceAuth string

	target *httptest.Server
	source *httptest.Server
}

func newHubRedirectServers(t *testing.T, status int) *hubRedirectServers {
	t.Helper()
	h := &hubRedirectServers{t: t, status: status}

	h.target = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.targetHits.Add(1)
		h.mu.Lock()
		h.targetAuth = r.Header.Get("Authorization")
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"machines":[],"inserted":true}`)
	}))
	t.Cleanup(h.target.Close)

	h.source = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.sourceHits.Add(1)
		h.mu.Lock()
		h.sourceAuth = r.Header.Get("Authorization")
		h.mu.Unlock()
		w.Header().Set("Location", h.target.URL+"/landed")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, "redirect response body without secrets")
	}))
	t.Cleanup(h.source.Close)

	su, err := url.Parse(h.source.URL)
	if err != nil {
		t.Fatal(err)
	}
	tu, err := url.Parse(h.target.URL)
	if err != nil {
		t.Fatal(err)
	}
	if su.Port() == "" || su.Port() == tu.Port() {
		t.Fatalf("the two redirect servers must listen on different ports, got %q and %q", h.source.URL, h.target.URL)
	}
	return h
}

func (h *hubRedirectServers) targetAuthorization() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.targetAuth
}

func (h *hubRedirectServers) sourceAuthorization() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sourceAuth
}

// assertRedirectBlocked checks every security property of the blocked hop.
func (h *hubRedirectServers) assertRedirectBlocked(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("status %d redirect must surface as an error", h.status)
	}
	if strings.Contains(err.Error(), hubRedirectTestToken) {
		t.Fatalf("the returned error leaks the Hub token: %v", err)
	}
	if got := h.targetHits.Load(); got != 0 {
		t.Fatalf("redirect target was requested %d time(s); credentialed clients must not follow 3xx", got)
	}
	if got := h.targetAuthorization(); got != "" {
		t.Fatalf("the redirect target received an Authorization header: %q", got)
	}
	if got := h.sourceAuthorization(); got != "Bearer "+hubRedirectTestToken {
		t.Fatalf("the source must receive the credentialed request, got Authorization %q", got)
	}
	if h.sourceHits.Load() == 0 {
		t.Fatal("the source server never received the request")
	}
}

// newRedirectOutcomeTask creates a terminal successful task carrying a
// persona todo label, so the DecisionWriter has a real decision to post.
func newRedirectOutcomeTask(t *testing.T, q *Queue) *Task {
	t.Helper()
	task := mustEnqueue(t, q, EnqueueInput{
		Title:  "Redirect regression task",
		Labels: map[string]string{PersonaTodoLabel: "todo_redirect_regression"},
	})
	_, att, err := q.LeaseTask(task.ID, "dispatcher", testMachine, testStart)
	if err != nil {
		t.Fatal(err)
	}
	zero := 0
	done := CompleteAttemptInput{
		Outcome:    StateSucceeded,
		Verdict:    VerdictPass,
		ExitCode:   &zero,
		Message:    "all checks green",
		TaskID:     task.ID,
		FenceToken: att.FenceToken,
		WorkerID:   "dispatcher",
		Now:        testStart.Add(time.Minute),
	}
	if _, err := q.CompleteAttempt(done); err != nil {
		t.Fatal(err)
	}
	return task
}

// TestHubClientsDoNotFollowRedirects covers both hubapi.go clients: the normal
// client and the synchronous session-start client.
func TestHubClientsDoNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h := newHubRedirectServers(t, status)
			c := newHubClient(h.source.URL, hubRedirectTestToken)

			defaultClosed := trackHubBodyClose(c.client)
			if _, err := c.Machines(context.Background()); err != nil {
				h.assertRedirectBlocked(t, err)
			} else {
				t.Fatal("Machines must fail when the Hub answers 3xx")
			}
			if !defaultClosed.Load() {
				t.Fatal("the default hub client did not close the 3xx response body")
			}

			syncClosed := trackHubBodyClose(c.syncStartClient)
			err := c.doWithClient(context.Background(), c.syncStartClient, http.MethodGet, "/api/v1/sessions", nil, nil)
			if err != nil {
				h.assertRedirectBlocked(t, err)
			} else {
				t.Fatal("the sync session-start client must fail when the Hub answers 3xx")
			}
			if !syncClosed.Load() {
				t.Fatal("the sync session-start client did not close the 3xx response body")
			}
		})
	}
}

// TestDecisionWriterDefaultClientDoesNotFollowRedirects covers the nil-client
// default built in writeback.go.
func TestDecisionWriterDefaultClientDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h := newHubRedirectServers(t, status)
			q := newTestQueue(t, DefaultQueueConfig())
			task := newRedirectOutcomeTask(t, q)

			w := NewDecisionWriter(h.source.URL, hubRedirectTestToken, []string{"todos.write"}, nil)
			closed := trackHubBodyClose(w.client)
			_, err := w.WriteTaskOutcome(context.Background(), q, task.ID)
			h.assertRedirectBlocked(t, err)
			if !closed.Load() {
				t.Fatal("the decision writer did not close the 3xx response body")
			}
		})
	}
}

// TestDecisionWriterHardensInjectedClient covers a caller-supplied client that
// did not configure CheckRedirect: the writer must install the no-redirect
// policy on a copy so the bearer token cannot ride a redirect.
func TestDecisionWriterHardensInjectedClient(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h := newHubRedirectServers(t, status)
			q := newTestQueue(t, DefaultQueueConfig())
			task := newRedirectOutcomeTask(t, q)

			var closed atomic.Bool
			injected := &http.Client{Transport: &hubRedirectCloseTransport{base: http.DefaultTransport, closed: &closed}}
			w := NewDecisionWriter(h.source.URL, hubRedirectTestToken, []string{"todos.write"}, injected)
			_, err := w.WriteTaskOutcome(context.Background(), q, task.ID)
			h.assertRedirectBlocked(t, err)
			if !closed.Load() {
				t.Fatal("the injected client's 3xx response body was not closed")
			}
		})
	}
}

// TestPanelInitWriterDoesNotFollowRedirects exercises the client panel.go builds
// during init and hands to NewDecisionWriter.
func TestPanelInitWriterDoesNotFollowRedirects(t *testing.T) {
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h := newHubRedirectServers(t, status)
			a := newTestApp(t)
			// Pre-set a dispatcher so init wires the writer but returns before
			// launching its unbounded background loop.
			a.disp = newDispatcher(a.queue, nil, nil, nil, a.config, a.now)
			task := newRedirectOutcomeTask(t, a.queue)

			in := &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{
				URL:    h.source.URL,
				Token:  hubRedirectTestToken,
				Scopes: []string{"todos.write"},
			}}}
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Fatalf("init failed: %v", err)
			}
			if a.writer == nil {
				t.Fatal("init did not create the decision writer")
			}

			closed := trackHubBodyClose(a.writer.client)
			_, err := a.writer.WriteTaskOutcome(context.Background(), a.queue, task.ID)
			h.assertRedirectBlocked(t, err)
			if !closed.Load() {
				t.Fatal("the panel writer did not close the 3xx response body")
			}
		})
	}
}
