package recordingext

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/meetingroom"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

type companionFakeDocs struct {
	fakeStateDocs
}

func (f *companionFakeDocs) ReadLiveContext(_ context.Context, _ string) (*docwriter.LiveContext, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.meta == nil {
		return nil, docwriter.ErrNotFound
	}
	return &docwriter.LiveContext{
		Meta:          f.meta,
		Room:          f.room,
		Private:       f.private,
		Transcription: f.transcription,
		Revs:          f.revs,
		Live:          cloneCompanionLive(f.live),
	}, nil
}

func (f *companionFakeDocs) ReadLiveDoc(_ context.Context, _ string) (docwriter.Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return cloneCompanionLive(f.live), nil
}

func cloneCompanionLive(l docwriter.Live) docwriter.Live {
	out := cloneLive(l)
	if l.Explainer != nil {
		cp := *l.Explainer
		if cp.Enabled != nil {
			b := *cp.Enabled
			cp.Enabled = &b
		}
		out.Explainer = &cp
	}
	out.Explanations = append([]docwriter.LiveExplanation(nil), l.Explanations...)
	out.PrivateAsks = append([]docwriter.PrivateAsk(nil), l.PrivateAsks...)
	return out
}

func (f *companionFakeDocs) LiveAppend(_ context.Context, _ string, from int, segs []docwriter.LiveSegment) (docwriter.Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if from > len(f.live.Segments) {
		return cloneCompanionLive(f.live), docwriter.LiveGapError{Next: len(f.live.Segments)}
	}
	skip := min(len(f.live.Segments)-from, len(segs))
	f.live.Segments = append(f.live.Segments, segs[skip:]...)
	return cloneCompanionLive(f.live), nil
}

func (f *companionFakeDocs) SetExplainerConfig(_ context.Context, _ string, enabled *bool, contextVal *string, now time.Time) (docwriter.Live, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var cur docwriter.ExplainerConfig
	if f.live.Explainer != nil {
		cur = *f.live.Explainer
	}
	if enabled != nil {
		b := *enabled
		cur.Enabled = &b
	}
	if contextVal != nil {
		cur.Context = *contextVal
		cur.ContextSet = true
	}
	cur.UpdatedAt = now.UTC().Truncate(time.Second)
	f.live.Explainer = &cur
	f.live.ExplainerRev++
	return cloneCompanionLive(f.live), true, nil
}

func (f *companionFakeDocs) AppendExplanations(_ context.Context, _ string, cursor int, items []docwriter.LiveExplanation, now time.Time, maxItems int) (docwriter.Live, int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if cursor > f.live.ExplanationsCursor {
		f.live.ExplanationsCursor = cursor
	}
	seen := map[string]bool{}
	for _, ex := range f.live.Explanations {
		seen[strings.ToLower(ex.NormKey)] = true
	}
	added := 0
	for _, it := range items {
		if len(f.live.Explanations) >= maxItems {
			break
		}
		key := strings.ToLower(it.NormKey)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		f.live.Explanations = append(f.live.Explanations, it)
		added++
	}
	if added > 0 {
		f.live.ExplanationsRev++
		f.live.ExplanationsAt = now.UTC().Truncate(time.Second)
	}
	return cloneCompanionLive(f.live), added, nil
}

func (f *companionFakeDocs) ReplacePrivateAsk(_ context.Context, _ string, ask docwriter.PrivateAsk, maxItems int) (docwriter.Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]docwriter.PrivateAsk, 0, len(f.live.PrivateAsks)+1)
	for _, existing := range f.live.PrivateAsks {
		if !strings.EqualFold(existing.ID, ask.ID) {
			out = append(out, existing)
		}
	}
	if len(out) >= maxItems {
		return docwriter.Live{}, docwriter.ErrInvalidRequest
	}
	out = append(out, ask)
	f.live.PrivateAsks = out
	f.live.PrivateAsksRev++
	return cloneCompanionLive(f.live), nil
}

func (f *companionFakeDocs) UpdatePrivateAsk(_ context.Context, _ string, askID string, fn func(*docwriter.PrivateAsk) error) (docwriter.Live, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.live.PrivateAsks {
		if !strings.EqualFold(f.live.PrivateAsks[i].ID, askID) {
			continue
		}
		if f.live.PrivateAsks[i].State != "pending" {
			return docwriter.Live{}, docwriter.ErrLiveStale
		}
		if err := fn(&f.live.PrivateAsks[i]); err != nil {
			return docwriter.Live{}, err
		}
		f.live.PrivateAsksRev++
		return cloneCompanionLive(f.live), nil
	}
	return docwriter.Live{}, docwriter.ErrLiveStale
}

type companionSessionServer struct {
	mu                sync.Mutex
	explainerCalls    int
	privateAskCalls   int
	boundSendCalls    int
	deliverCalls      int
	lastExplainerUser string
	lastPrivateUser   string
	explainerReply    func(call int, user string) string
	privateReply      func(call int, user string) string
}

func startCompanionSessionServer(t *testing.T, impl *companionSessionServer) *sessionport.Client {
	t.Helper()
	path := filepath.Join(t.TempDir(), "companion.sock")
	mux := http.NewServeMux()
	mux.HandleFunc("/session/assigned-model", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Slot  string `json:"slot"`
			Input struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			} `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		user := ""
		if len(req.Input.Messages) > 0 {
			user = req.Input.Messages[0].Content
		}
		switch req.Slot {
		case sessionport.ModelSlotExplainer:
			impl.mu.Lock()
			impl.explainerCalls++
			call := impl.explainerCalls
			impl.lastExplainerUser = user
			fn := impl.explainerReply
			impl.mu.Unlock()
			reply := `{"items":[]}`
			if fn != nil {
				reply = fn(call, user)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"text": reply, "model": "explainer-m", "stop_reason": "end_turn"})
		case sessionport.ModelSlotPrivateAsk:
			impl.mu.Lock()
			impl.privateAskCalls++
			call := impl.privateAskCalls
			impl.lastPrivateUser = user
			fn := impl.privateReply
			impl.mu.Unlock()
			reply := "Direct private answer."
			if fn != nil {
				reply = fn(call, user)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"text": reply, "model": "private-m", "stop_reason": "end_turn"})
		default:
			t.Errorf("unexpected slot %q", req.Slot)
			http.Error(w, "unexpected slot", http.StatusBadRequest)
		}
	})
	mux.HandleFunc("/session/bound/send", func(w http.ResponseWriter, _ *http.Request) {
		impl.mu.Lock()
		impl.boundSendCalls++
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"state": "sent"})
	})
	mux.HandleFunc("/session/bound/start", func(w http.ResponseWriter, _ *http.Request) {
		impl.mu.Lock()
		impl.boundSendCalls++
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"machine_id": "m1", "session_id": "s-main"})
	})
	mux.HandleFunc("/session/deliver", func(w http.ResponseWriter, _ *http.Request) {
		impl.mu.Lock()
		impl.deliverCalls++
		impl.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"accepted": true})
	})
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	c, err := sessionport.NewClient(path, "tok", sessionport.WithCallTimeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func boolPtr(b bool) *bool { return &b }

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-tick.C:
			if cond() {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func (a *runtimeApp) explainerIdle(id string) bool {
	a.explainerMu.Lock()
	defer a.explainerMu.Unlock()
	st := a.explainers[id]
	return st == nil || (!st.running && st.timer == nil)
}

func TestExplainerDefaultOffToggleDedupAndEmptySkip(t *testing.T) {
	srv := &companionSessionServer{
		explainerReply: func(call int, _ string) string {
			if call == 1 {
				return `{"items":[{"term":"Speculative Decoding","at":12,"explanation":"Drafts multiple tokens quickly and verifies them in parallel."}]}`
			}
			// Second round: returns empty items -> silent skip (cursor advances, rev unchanged).
			return `{"items":[]}`
		},
	}
	client := startCompanionSessionServer(t, srv)
	docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "listener",
	}}
	var eventsMu sync.Mutex
	var events []liveAPIEvent
	policyChecked := make(chan struct{}, 8)
	app := &runtimeApp{
		docs:              docs,
		sessions:          client,
		zone:              time.UTC,
		explainerInterval: 5 * time.Millisecond,
		explainerMinChars: 20,
		explainerTimeout:  2 * time.Second,
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			select {
			case policyChecked <- struct{}{}:
			default:
			}
			return sessionport.PolicySnapshot{
				LiveExplainerSupported: true,
				LiveExplainerEnabled:   false,
				PrivateAskSupported:    true,
				PrivateAskEnabled:      sessionport.OptionalBoolOf(true),
				PrivateAskMode:         "direct",
			}, nil
		},
		apiBroadcast: func(_ context.Context, _ string, payload any) error {
			if ev, ok := payload.(liveAPIEvent); ok {
				eventsMu.Lock()
				events = append(events, ev)
				eventsMu.Unlock()
			}
			return nil
		},
	}
	handler := newRecordingAPI(app)

	// 1. Default OFF: posting live lines must NOT call the explainer model.
	req := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/live",
		strings.NewReader(`{"from":0,"segments":[{"start":10,"end":20,"text":"Today we discuss speculative decoding and draft verification latency."}]}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /live = %d %s", rec.Code, rec.Body.String())
	}
	select {
	case <-policyChecked:
	case <-time.After(2 * time.Second):
		t.Fatal("explainer pass did not inspect policy")
	}
	waitUntil(t, 2*time.Second, "explainer idle while default off", func() bool {
		return app.explainerIdle(httpContractID)
	})
	srv.mu.Lock()
	if srv.explainerCalls != 0 {
		t.Fatalf("explainer called %d times while default off", srv.explainerCalls)
	}
	srv.mu.Unlock()

	// 2. Toggle ON + set per-meeting scene context via PUT /{id}/explainer.
	putReq := httptest.NewRequest(http.MethodPut, recordingAPIPrefix+"/"+httpContractID+"/explainer",
		strings.NewReader(`{"enabled":true,"context":"Systems architecture seminar"}`))
	putRec := httptest.NewRecorder()
	handler.ServeHTTP(putRec, putReq)
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT /explainer = %d %s", putRec.Code, putRec.Body.String())
	}

	// Wait for explanation to be generated and stored.
	waitUntil(t, 2*time.Second, "first explanation stored", func() bool {
		docs.mu.Lock()
		defer docs.mu.Unlock()
		return len(docs.live.Explanations) == 1
	})
	docs.mu.Lock()
	if len(docs.live.Explanations) != 1 || docs.live.Explanations[0].Term != "Speculative Decoding" {
		t.Fatalf("explanations = %+v", docs.live.Explanations)
	}
	revAfterFirst := docs.live.ExplanationsRev
	docs.mu.Unlock()

	srv.mu.Lock()
	if !strings.Contains(srv.lastExplainerUser, "Systems architecture seminar") {
		t.Fatalf("explainer prompt missing scene context: %s", srv.lastExplainerUser)
	}
	srv.mu.Unlock()

	// 3. Second live append where model returns empty array -> throttle timer fires and cursor advances silently without bumping rev.
	req2 := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/live",
		strings.NewReader(`{"from":1,"segments":[{"start":21,"end":30,"text":"Sounds good, let us take a quick five minute break now."}]}`))
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("second POST /live = %d %s", rec2.Code, rec2.Body.String())
	}
	waitUntil(t, 2*time.Second, "second pass cursor advance", func() bool {
		docs.mu.Lock()
		defer docs.mu.Unlock()
		return docs.live.ExplanationsCursor >= 2
	})
	docs.mu.Lock()
	if docs.live.ExplanationsCursor != 2 || docs.live.ExplanationsRev != revAfterFirst {
		t.Fatalf("cursor=%d rev=%d, want cursor=2 rev=%d", docs.live.ExplanationsCursor, docs.live.ExplanationsRev, revAfterFirst)
	}
	docs.mu.Unlock()

	// 4. Verify GET /live?parts=explainer,explanations returns the stored data.
	getReq := httptest.NewRequest(http.MethodGet, recordingAPIPrefix+"/"+httpContractID+"/live?parts=explainer,explanations", nil)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /live = %d %s", getRec.Code, getRec.Body.String())
	}
	if !strings.Contains(getRec.Body.String(), "Speculative Decoding") || !strings.Contains(getRec.Body.String(), "Systems architecture seminar") {
		t.Fatalf("GET /live missing companion fields: %s", getRec.Body.String())
	}

	// Privacy check: zero calls to bound/send or deliver.
	srv.mu.Lock()
	if srv.boundSendCalls != 0 || srv.deliverCalls != 0 {
		t.Fatalf("privacy leak: boundSend=%d deliver=%d", srv.boundSendCalls, srv.deliverCalls)
	}
	srv.mu.Unlock()
}

func TestExplainerAndDirectPrivateAskRunTrulyInParallel(t *testing.T) {
	explainerEntered := make(chan struct{})
	releaseExplainer := make(chan struct{})
	var explainerOnce sync.Once
	var privateFinishedWhileExplainerBlocked atomic.Bool

	srv := &companionSessionServer{
		explainerReply: func(_ int, _ string) string {
			explainerOnce.Do(func() { close(explainerEntered) })
			<-releaseExplainer
			return `{"items":[{"term":"FlashAttention","at":15,"explanation":"IO-aware exact attention tiling in SRAM."}]}`
		},
		privateReply: func(_ int, user string) string {
			if !strings.Contains(user, "FlashAttention") {
				return "Missing transcript context"
			}
			return "It avoids materializing the full N x N attention matrix in HBM."
		},
	}
	client := startCompanionSessionServer(t, srv)
	docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "listener",
		live: docwriter.Live{
			Explainer: &docwriter.ExplainerConfig{Enabled: boolPtr(true), Context: "Systems talk", ContextSet: true},
			Segments:  []docwriter.LiveSegment{{Start: 10, End: 20, Text: "FlashAttention tiles Q K V blocks into on-chip SRAM to cut HBM reads."}},
		},
	}}
	app := &runtimeApp{
		docs:              docs,
		sessions:          client,
		zone:              time.UTC,
		explainerInterval: 5 * time.Millisecond,
		explainerMinChars: 20,
		explainerTimeout:  5 * time.Second,
		privateAskHold:    2 * time.Second,
		privateAskTimeout: 5 * time.Second,
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{
				LiveExplainerSupported: true,
				LiveExplainerEnabled:   true,
				PrivateAskSupported:    true,
				PrivateAskEnabled:      sessionport.OptionalBoolOf(true),
				PrivateAskMode:         "direct",
			}, nil
		},
	}
	handler := newRecordingAPI(app)

	// Start Pipeline A (auto-explainer) and wait until it is blocked inside the model call.
	app.onLiveLines(httpContractID)
	select {
	case <-explainerEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("explainer did not start")
	}

	// While Pipeline A is blocked, fire Pipeline B (direct private ask) — it MUST finish without blocking on Pipeline A!
	askID := "11111111-2222-4333-8444-555555555555"
	req := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"`+askID+`","text":"Why does FlashAttention reduce HBM traffic?","accept_direct":true}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("direct private ask while explainer blocked: status=%d body=%s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "HBM") {
		t.Fatalf("unexpected direct private ask body: %s", rec.Body.String())
	}
	privateFinishedWhileExplainerBlocked.Store(true)

	// Now release Pipeline A and confirm both explanations and private_asks survive cleanly.
	close(releaseExplainer)
	waitUntil(t, 2*time.Second, "parallel explanation stored", func() bool {
		docs.mu.Lock()
		defer docs.mu.Unlock()
		return len(docs.live.Explanations) == 1
	})
	if !privateFinishedWhileExplainerBlocked.Load() {
		t.Fatal("private ask did not finish in parallel")
	}
	docs.mu.Lock()
	defer docs.mu.Unlock()
	if len(docs.live.Explanations) != 1 || len(docs.live.PrivateAsks) != 1 {
		t.Fatalf("explanations=%d private_asks=%d, want 1 each", len(docs.live.Explanations), len(docs.live.PrivateAsks))
	}
	if docs.live.PrivateAsks[0].State != "answered" || docs.live.PrivateAsks[0].Mode != "direct" {
		t.Fatalf("private ask = %+v", docs.live.PrivateAsks[0])
	}
	if srv.boundSendCalls != 0 || srv.deliverCalls != 0 {
		t.Fatalf("privacy leak: boundSend=%d deliver=%d", srv.boundSendCalls, srv.deliverCalls)
	}
}

func TestPrivateAskDisabledAndFollowUpRefAndMainChatMode(t *testing.T) {
	srv := &companionSessionServer{
		privateReply: func(_ int, user string) string {
			if strings.Contains(user, "PagedAttention") {
				return "PagedAttention eliminates contiguous KV pre-allocation waste."
			}
			return "General answer."
		},
	}
	client := startCompanionSessionServer(t, srv)
	docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "listener",
		live: docwriter.Live{
			Explanations: []docwriter.LiveExplanation{{
				ID: "exp_card1", Term: "PagedAttention", NormKey: "pagedattention", At: 42, Clock: "10:00",
				Explanation: "Stores KV cache in non-contiguous fixed-size pages.",
			}},
		},
	}}

	// 1. Disabled in settings -> 403 private_ask_disabled (both direct-capable and legacy clients).
	policy := sessionport.PolicySnapshot{
		LiveExplainerSupported: true,
		PrivateAskSupported:    true,
		PrivateAskEnabled:      sessionport.OptionalBoolOf(false),
		PrivateAskMode:         "direct",
	}
	app := &runtimeApp{
		docs:              docs,
		sessions:          client,
		zone:              time.UTC,
		privateAskHold:    2 * time.Second,
		privateAskTimeout: 2 * time.Second,
		policySnapshot:    func(context.Context, string) (sessionport.PolicySnapshot, error) { return policy, nil },
	}
	handler := newRecordingAPI(app)
	req := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"aaaaaaaa-1111-4222-8333-444444444444","text":"Explain this","accept_direct":true}`))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || decodeAPIError(t, rec).Code != "private_ask_disabled" {
		t.Fatalf("disabled private ask = %d %s", rec.Code, rec.Body.String())
	}

	// 2. Enabled in direct mode with accept_direct=true and follow-up ref_explanation_id.
	policy = sessionport.PolicySnapshot{
		LiveExplainerSupported: true,
		PrivateAskSupported:    true,
		PrivateAskEnabled:      sessionport.OptionalBoolOf(true),
		PrivateAskMode:         "direct",
	}
	req2 := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"aaaaaaaa-1111-4222-8333-444444444445","text":"Can you give a concrete example?","ref_explanation_id":"exp_card1","accept_direct":true}`))
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), "PagedAttention eliminates") {
		t.Fatalf("follow-up direct ask = %d %s", rec2.Code, rec2.Body.String())
	}
	if !strings.Contains(srv.lastPrivateUser, "specifically following up") {
		t.Fatalf("follow-up prompt did not highlight card: %s", srv.lastPrivateUser)
	}

	// 3. Explicit main_chat mode delegates to rooms.JustMeSend and persists conversation + client_msg_id.
	policy = sessionport.PolicySnapshot{
		Main:                   &sessionport.PolicySessionRef{MachineID: "m1", SessionID: "s-main"},
		LiveExplainerSupported: true,
		PrivateAskSupported:    true,
		PrivateAskEnabled:      sessionport.OptionalBoolOf(true),
		PrivateAskMode:         "main_chat",
	}
	app.rooms = meetingroom.New(
		meetingroom.WithSessions(client),
		meetingroom.WithSettings(&sessionSettings{app: app}),
		meetingroom.WithAgents(&sessionAgentPort{app: app}),
	)
	req3 := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"aaaaaaaa-1111-4222-8333-444444444446","text":"Check my calendar later","accept_direct":true}`))
	rec3 := httptest.NewRecorder()
	handler.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK || !strings.Contains(rec3.Body.String(), `"mode":"main_chat"`) || !strings.Contains(rec3.Body.String(), `"session_id":"s-main"`) {
		t.Fatalf("main_chat fallback = %d %s", rec3.Code, rec3.Body.String())
	}
	docs.mu.Lock()
	var savedMain *docwriter.PrivateAsk
	for i := range docs.live.PrivateAsks {
		if docs.live.PrivateAsks[i].ID == "aaaaaaaa-1111-4222-8333-444444444446" {
			cp := docs.live.PrivateAsks[i]
			savedMain = &cp
		}
	}
	docs.mu.Unlock()
	if savedMain == nil || savedMain.Mode != "main_chat" || savedMain.Conversation == nil || savedMain.Conversation.SessionID != "s-main" || savedMain.ClientMsgID == "" {
		t.Fatalf("persisted main_chat record missing coordinates: %+v", savedMain)
	}
}

func TestJustMeCompatibilityNegotiationAndFailClosedPolicy(t *testing.T) {
	srv := &companionSessionServer{
		privateReply: func(_ int, _ string) string { return "Direct reply" },
	}
	client := startCompanionSessionServer(t, srv)
	docs := &companionFakeDocs{fakeStateDocs: fakeStateDocs{
		meta:           &docwriter.Meta{ID: docwriter.RecordID(httpContractID), Kind: "meeting", StartedAt: time.Now().Add(-time.Minute)},
		attendanceRole: "listener",
	}}
	var policy sessionport.PolicySnapshot
	var policyErr error
	app := &runtimeApp{
		docs:              docs,
		sessions:          client,
		zone:              time.UTC,
		privateAskHold:    2 * time.Second,
		privateAskTimeout: 2 * time.Second,
		policySnapshot:    func(context.Context, string) (sessionport.PolicySnapshot, error) { return policy, policyErr },
	}
	app.rooms = meetingroom.New(
		meetingroom.WithSessions(client),
		meetingroom.WithSettings(&sessionSettings{app: app}),
		meetingroom.WithAgents(&sessionAgentPort{app: app}),
	)
	handler := newRecordingAPI(app)

	// 1. Legacy client (no accept_direct, e.g. existing iOS / older Web) against modern direct-mode Manager
	// MUST receive the legacy main_chat response with required conversation coordinates.
	policy = sessionport.PolicySnapshot{
		Main:                   &sessionport.PolicySessionRef{MachineID: "m1", SessionID: "s-main"},
		LiveExplainerSupported: true,
		PrivateAskSupported:    true,
		PrivateAskEnabled:      sessionport.OptionalBoolOf(true),
		PrivateAskMode:         "direct",
	}
	legacyReq := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"bbbbbbbb-1111-4222-8333-444444444441","text":"Legacy iOS ask"}`))
	legacyRec := httptest.NewRecorder()
	handler.ServeHTTP(legacyRec, legacyReq)
	if legacyRec.Code != http.StatusOK || !strings.Contains(legacyRec.Body.String(), `"conversation":{"machine_id":"m1","session_id":"s-main"}`) {
		t.Fatalf("legacy client negotiation failed: %d %s", legacyRec.Code, legacyRec.Body.String())
	}
	srv.mu.Lock()
	if srv.privateAskCalls != 0 {
		t.Fatalf("legacy client without accept_direct called direct model %d times", srv.privateAskCalls)
	}
	srv.mu.Unlock()

	// 2. Older Manager omits companion capability fields (PrivateAskSupported=false, LiveExplainerSupported=false):
	// modern client with accept_direct=true smoothly falls back to main_chat without calling private_ask slot,
	// GET /live omits explainer, and PUT /explainer returns 501 explainer_unsupported.
	policy = sessionport.PolicySnapshot{
		Main: &sessionport.PolicySessionRef{MachineID: "m1", SessionID: "s-main"},
	}
	oldMgrReq := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"bbbbbbbb-1111-4222-8333-444444444442","text":"Ask against older manager","accept_direct":true}`))
	oldMgrRec := httptest.NewRecorder()
	handler.ServeHTTP(oldMgrRec, oldMgrReq)
	if oldMgrRec.Code != http.StatusOK || !strings.Contains(oldMgrRec.Body.String(), `"mode":"main_chat"`) || !strings.Contains(oldMgrRec.Body.String(), `"session_id":"s-main"`) {
		t.Fatalf("older manager fallback failed: %d %s", oldMgrRec.Code, oldMgrRec.Body.String())
	}
	srv.mu.Lock()
	if srv.privateAskCalls != 0 {
		t.Fatalf("older manager should never receive private_ask model slot, got %d calls", srv.privateAskCalls)
	}
	srv.mu.Unlock()

	liveReq := httptest.NewRequest(http.MethodGet, recordingAPIPrefix+"/"+httpContractID+"/live?parts=explainer,private_asks", nil)
	liveRec := httptest.NewRecorder()
	handler.ServeHTTP(liveRec, liveReq)
	if liveRec.Code != http.StatusOK || strings.Contains(liveRec.Body.String(), `"explainer"`) || !strings.Contains(liveRec.Body.String(), `"private_ask_mode":"main_chat"`) {
		t.Fatalf("older manager GET /live = %d %s", liveRec.Code, liveRec.Body.String())
	}

	putOldReq := httptest.NewRequest(http.MethodPut, recordingAPIPrefix+"/"+httpContractID+"/explainer", strings.NewReader(`{"enabled":true}`))
	putOldRec := httptest.NewRecorder()
	handler.ServeHTTP(putOldRec, putOldReq)
	if putOldRec.Code != http.StatusNotImplemented || decodeAPIError(t, putOldRec).Code != "explainer_unsupported" {
		t.Fatalf("older manager PUT /explainer = %d %s", putOldRec.Code, putOldRec.Body.String())
	}

	// 2b. N-1 Manager that predates private_ask_supported but explicitly emits private_ask_enabled=false:
	// MUST honor explicit false on both POST /just-me (403) and GET /live (private_ask_enabled=false).
	var nMinusOneSnap sessionport.PolicySnapshot
	if err := json.Unmarshal([]byte(`{"main":{"machine_id":"m1","session_id":"s-main"},"private_ask_enabled":false,"private_ask_mode":"direct"}`), &nMinusOneSnap); err != nil {
		t.Fatalf("unmarshal N-1 manager snapshot: %v", err)
	}
	policy = nMinusOneSnap
	nMinusOneReq := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"bbbbbbbb-1111-4222-8333-444444444449","text":"Must be refused","accept_direct":true}`))
	nMinusOneRec := httptest.NewRecorder()
	handler.ServeHTTP(nMinusOneRec, nMinusOneReq)
	if nMinusOneRec.Code != http.StatusForbidden || decodeAPIError(t, nMinusOneRec).Code != "private_ask_disabled" {
		t.Fatalf("N-1 manager explicit false not honored on /just-me: %d %s", nMinusOneRec.Code, nMinusOneRec.Body.String())
	}
	nMinusOneLiveReq := httptest.NewRequest(http.MethodGet, recordingAPIPrefix+"/"+httpContractID+"/live?parts=private_asks", nil)
	nMinusOneLiveRec := httptest.NewRecorder()
	handler.ServeHTTP(nMinusOneLiveRec, nMinusOneLiveReq)
	if nMinusOneLiveRec.Code != http.StatusOK || !strings.Contains(nMinusOneLiveRec.Body.String(), `"private_ask_enabled":false`) {
		t.Fatalf("N-1 manager explicit false not honored on GET /live: %d %s", nMinusOneLiveRec.Code, nMinusOneLiveRec.Body.String())
	}

	// 3. Transient PolicySnapshot read failure MUST fail closed on POST /just-me and PUT /explainer,
	// and MUST NOT fabricate private_ask_enabled=true on GET /live.
	policyErr = errors.New("settings store unavailable")
	failReq := httptest.NewRequest(http.MethodPost, recordingAPIPrefix+"/"+httpContractID+"/just-me",
		strings.NewReader(`{"id":"bbbbbbbb-1111-4222-8333-444444444443","text":"Should fail closed","accept_direct":true}`))
	failRec := httptest.NewRecorder()
	handler.ServeHTTP(failRec, failReq)
	if failRec.Code != http.StatusServiceUnavailable || decodeAPIError(t, failRec).Code != "policy_unavailable" {
		t.Fatalf("policy failure did not fail closed on /just-me: %d %s", failRec.Code, failRec.Body.String())
	}
	putFailReq := httptest.NewRequest(http.MethodPut, recordingAPIPrefix+"/"+httpContractID+"/explainer", strings.NewReader(`{"enabled":true}`))
	putFailRec := httptest.NewRecorder()
	handler.ServeHTTP(putFailRec, putFailReq)
	if putFailRec.Code != http.StatusServiceUnavailable || decodeAPIError(t, putFailRec).Code != "policy_unavailable" {
		t.Fatalf("policy failure did not fail closed on /explainer: %d %s", putFailRec.Code, putFailRec.Body.String())
	}
	liveFailReq := httptest.NewRequest(http.MethodGet, recordingAPIPrefix+"/"+httpContractID+"/live?parts=explainer,private_asks", nil)
	liveFailRec := httptest.NewRecorder()
	handler.ServeHTTP(liveFailRec, liveFailReq)
	if liveFailRec.Code != http.StatusOK || strings.Contains(liveFailRec.Body.String(), `"explainer"`) || strings.Contains(liveFailRec.Body.String(), `"private_ask_enabled"`) {
		t.Fatalf("policy failure leaked fabricated companion policy on GET /live: %d %s", liveFailRec.Code, liveFailRec.Body.String())
	}
}
