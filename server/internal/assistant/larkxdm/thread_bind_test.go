package larkxdm

import (
	"context"
	"strings"
	"testing"
)

// A full-session Start must offer the conversation to the owner channel route under the request topic root.
func TestStartFullSessionBindsOwnerThread(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.startReturnID = func(testStartCall) string { return "sess_full_thread" }

	turn := basePhase1Turn()
	turn.RequestID = "om_root_1"
	turn.FullSession = true
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if len(h.threadBindings) != 1 {
		t.Fatalf("thread bindings = %+v, want exactly one", h.threadBindings)
	}
	got := h.threadBindings[0]
	if got.chatID != "oc_p1" || got.requestID != "om_root_1" || got.session != "sess_full_thread" || got.machine != "mac" {
		t.Fatalf("binding call = %+v, want chat oc_p1 / root om_root_1 / sess_full_thread", got)
	}
}

// An isolated visitor session (FullSession=false) must never touch the owner channel route.
func TestStartIsolatedSessionDoesNotBindOwnerThread(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")

	turn := basePhase1Turn()
	turn.RequestID = "om_iso_root"
	turn.FullSession = false
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if len(h.threadBindings) != 0 {
		t.Fatalf("isolated session must not bind owner threads, got %+v", h.threadBindings)
	}
}

// A workspace research grant downgrades FullSession to the isolated path and must not bind either.
func TestStartWorkspaceGrantDoesNotBindOwnerThread(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")

	turn := basePhase1Turn()
	turn.RequestID = "om_ws_root"
	turn.FullSession = true
	turn.WorkspaceRevision = "rev_1"
	turn.WorkspaceTools = []string{"workspace_code_read"}
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if len(h.threadBindings) != 0 {
		t.Fatalf("workspace research guest must not bind owner threads, got %+v", h.threadBindings)
	}
}

// A verified in-topic request carries the existing topic root; the binding must use it instead of the request id.
func TestStartFullSessionBindsSuppliedTopicRoot(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.startReturnID = func(testStartCall) string { return "sess_topic_root" }

	turn := basePhase1Turn()
	turn.RequestID = "om_in_topic"
	turn.FullSession = true
	turn.TopicRoot = "om_existing_root"
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if len(h.threadBindings) != 1 || h.threadBindings[0].requestID != "om_existing_root" {
		t.Fatalf("binding = %+v, want root om_existing_root", h.threadBindings)
	}
}

// A repeated hand-over of the same started request retries the binding (e.g. the first write failed) without
// starting a second turn.
func TestStartDuplicateRequestRetriesThreadBinding(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.startReturnID = func(testStartCall) string { return "sess_retry" }

	turn := basePhase1Turn()
	turn.RequestID = "om_dup"
	turn.FullSession = true
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(ctx, turn); err != nil {
		t.Fatal(err)
	}
	if len(h.startReqs) != 1 {
		t.Fatalf("duplicate hand-over must not start twice: %+v", h.startReqs)
	}
	if len(h.threadBindings) != 2 {
		t.Fatalf("expected the binding to be retried on the duplicate hand-over, got %+v", h.threadBindings)
	}
}

// A malformed topic root never becomes the route key: empty, "0", separator-bearing and overlong values fall back
// to the request id that roots the answer topic.
func TestGuestTopicRootValidation(t *testing.T) {
	const requestID = "om_request"
	cases := []struct {
		name string
		root string
		want string
	}{
		{"empty falls back", "", requestID},
		{"whitespace falls back", "   ", requestID},
		{"zero placeholder falls back", "0", requestID},
		{"colon separator falls back", "oc_chat:om_other", requestID},
		{"embedded newline falls back", "om_other\nx", requestID},
		{"overlong falls back", strings.Repeat("r", maxGuestTopicRootLen+1), requestID},
		{"valid root is kept", "om_existing_root", "om_existing_root"},
		{"boundary length is kept", strings.Repeat("r", maxGuestTopicRootLen), strings.Repeat("r", maxGuestTopicRootLen)},
	}
	for _, tc := range cases {
		if got := guestTopicRoot(requestID, tc.root); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The binding host failure must not fail the visitor turn.
func TestStartBindingFailureDoesNotBlockTurn(t *testing.T) {
	ctx := context.Background()
	s, h, _ := newTestService("auto")
	delete(s.book.records, "u_guest/oc_dm")
	h.bindThread = func(string, string, string, string) bool { return false }

	turn := basePhase1Turn()
	turn.RequestID = "om_bind_fail"
	turn.FullSession = true
	if err := s.Start(ctx, turn); err != nil {
		t.Fatalf("binding failure must not block Start: %v", err)
	}
	if !s.HasFullSession(ctx, "sess_new") {
		t.Fatal("the full session should still be recorded when binding fails")
	}
}
