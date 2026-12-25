// Package usagetest drives the real Hub HTTP routes for UI placement usage
// capability negotiation against a whole Hub on a disposable database.
//
//persona:layer testkit
package usagetest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub"
	"github.com/nwverse/persona/server/internal/hub/updateprogram/upgradetest"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/update"
)

const ownerToken = "usage-gate-owner-token-0123456789abcdef"

// gateManager is a Manager connected to the real Hub bus that answers the
// Hub's HTTP forward calls.
type gateManager struct {
	id   string
	peer *rpc.Peer
	ws   *websocket.Conn
	hits *atomic.Int32
}

type managerAnswer func(method string, raw json.RawMessage) (any, error)

func answerWith(id string, hits *atomic.Int32) managerAnswer {
	return func(method string, raw json.RawMessage) (any, error) {
		if method != assistantwire.MethodHTTP {
			return nil, nil
		}
		var req assistantwire.HTTPRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		hits.Add(1)
		data, err := json.Marshal(struct {
			Manager string `json:"manager"`
			Method  string `json:"method"`
		}{Manager: id, Method: req.Method})
		return assistantwire.HTTPResponse{Status: http.StatusOK, Body: data}, err
	}
}

func connectManager(t *testing.T, baseURL, id, token string, hits *atomic.Int32) *gateManager {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, err := bus.Dial(ctx, baseURL, token, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	conn := bus.NewConn(ctx, ws)
	peer := rpc.New("g", conn)
	peer.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		return answerWith(id, hits)(method, params)
	}
	go func() { _ = peer.Serve(ctx, conn) }()
	helloCtx, helloCancel := context.WithTimeout(ctx, 5*time.Second)
	defer helloCancel()
	if err := peer.Call(helloCtx, assistantwire.MethodHello, map[string]any{"id": id}, nil); err != nil {
		t.Fatal(err)
	}
	return &gateManager{id: id, peer: peer, ws: ws, hits: hits}
}

// offer re-sends manager.hello with the negotiated capabilities, as the
// rolling-upgrade handshake does after a Manager's feature set changes.
func (m *gateManager) offer(t *testing.T, caps ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := m.peer.Call(ctx, assistantwire.MethodHello, map[string]any{"id": m.id, "capabilities": caps}, nil); err != nil {
		t.Fatal(err)
	}
}

func (m *gateManager) notifyReport(t *testing.T, features ...string) {
	t.Helper()
	if err := m.peer.Notify(extwire.EventReport, extwire.Report{Features: features}); err != nil {
		t.Fatal(err)
	}
}

func startUsageHub(t *testing.T, dsn string) string {
	t.Helper()
	home := t.TempDir()
	addr := upgradetest.Address(t)
	config, err := json.Marshal(map[string]any{
		"listen":              addr,
		"database_url":        dsn,
		"token":               ownerToken,
		"ui_placements_owner": "layouts",
		"assistant":           map[string]any{"external": true},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_DATABASE_URL", "")
	t.Setenv("PERSONA_LISTEN", "")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hub.Run(ctx, update.Build{Version: "v0.0.0-test"}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the hub did not stop")
		}
	})

	baseURL := "http://" + addr
	deadline := time.Now().Add(20 * time.Second)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	for {
		resp, err := http.Get(baseURL + "/api/v1/health")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return baseURL
			}
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("hub.Run exited before health became ready: %v", err)
			}
			t.Fatal("hub exited before health became ready")
		case <-time.After(time.Until(deadline)):
			t.Fatal("hub health did not become ready in time")
		case <-ticker.C:
		}
	}
}

type usageResponse struct {
	status int
	body   map[string]any
}

func requestUsage(t *testing.T, baseURL, method, path, body string) usageResponse {
	t.Helper()
	req, err := http.NewRequest(method, baseURL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+ownerToken)
	req.Header.Set("X-Persona-Client-Protocol", "2")
	req.Header.Set("X-Persona-Min-Hub-Protocol", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out := map[string]any{}
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return usageResponse{status: resp.StatusCode, body: out}
}

// waitUsage polls until the route answers 200 (wantCode empty) or 503 with
// the given rejection code. Capability negotiation and disconnect detection
// are asynchronous.
func waitUsage(t *testing.T, baseURL, method, path, body, wantCode string) usageResponse {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	var last usageResponse
	for {
		last = requestUsage(t, baseURL, method, path, body)
		if wantCode == "" && last.status == http.StatusOK {
			return last
		}
		if wantCode != "" && last.status == http.StatusServiceUnavailable && last.body["code"] == wantCode {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s %s did not settle: got %d %v, want code %q", method, path, last.status, last.body, wantCode)
		}
		select {
		case <-ticker.C:
		case <-time.After(time.Until(deadline)):
		}
	}
}

func seedManager(t *testing.T, store *db.DB, id, token string) {
	t.Helper()
	sum := sha256.Sum256([]byte(token))
	if err := store.SaveBusIdentity(t.Context(), db.BusIdentity{
		ID: id, Role: bus.RoleManager, Name: id,
	}, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
}

// TestUIPlacementUsageCapabilityGate drives real public and private
// /navigation/placements/usage HTTP routes through a whole Hub across
// GET/POST/PATCH/DELETE, asserting fail-closed behavior with and without
// ui_placements_usage_v1 and the manager-disconnect answer.
func TestUIPlacementUsageCapabilityGate(t *testing.T) {
	baseDSN := os.Getenv(dbtest.Env)
	if baseDSN == "" {
		t.Skip(dbtest.Env + " not set")
	}
	dsn, drop, err := dbtest.Own(t.Context(), baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), dsn, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"layouts", "work"} {
		seedManager(t, store, id, "jb_usage_gate_"+id)
	}
	store.Close()

	baseURL := startUsageHub(t, dsn)
	layoutsHits := &atomic.Int32{}
	workHits := &atomic.Int32{}
	layouts := connectManager(t, baseURL, "layouts", "jb_usage_gate_layouts", layoutsHits)
	work := connectManager(t, baseURL, "work", "jb_usage_gate_work", workHits)

	publicLayout := assistantwire.UIPlacementsPath
	privateLayout := "/api/v1/managers/work/navigation/placements"
	publicUsage := assistantwire.UIPlacementsPath + "/usage"
	privateUsage := "/api/v1/managers/work/navigation/placements/usage"
	usageMethods := []string{http.MethodGet, http.MethodPost, http.MethodPatch, http.MethodDelete}
	requestBody := func(method string) string {
		if method == http.MethodPost || method == http.MethodPatch {
			return "{}"
		}
		return ""
	}

	// Extension reports and non-owner Managers cannot advertise the public
	// usage capability or unlock public usage routes when the public owner
	// lacks ui_placements_usage_v1.
	layouts.offer(t, assistantwire.CapabilityUIPlacementsV1)
	work.offer(t, assistantwire.CapabilityUIPlacementsV1, assistantwire.CapabilityUIPlacementsUsageV1)
	work.notifyReport(t, assistantwire.CapabilityUIPlacementsUsageV1, "test-usage-report")

	// Give the asynchronous report processing time to run; the gate must
	// stay closed throughout the window.
	deadline := time.Now().Add(1500 * time.Millisecond)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		got := requestUsage(t, baseURL, http.MethodGet, publicUsage, "")
		if got.status != http.StatusServiceUnavailable || got.body["code"] != assistantwire.CodeUIPlacementsUnavailable {
			t.Fatalf("non-owner report unlocked public usage: %d %v", got.status, got.body)
		}
		select {
		case <-ticker.C:
		case <-time.After(time.Until(deadline)):
		}
	}

	for _, method := range usageMethods {
		before := layoutsHits.Load()
		got := requestUsage(t, baseURL, method, publicUsage, requestBody(method))
		if got.status != http.StatusServiceUnavailable || got.body["code"] != assistantwire.CodeUIPlacementsUnavailable {
			t.Fatalf("public %s without usage capability = %d %v", method, got.status, got.body)
		}
		if layoutsHits.Load() != before {
			t.Fatalf("rejected public %s reached the manager", method)
		}
	}

	for _, method := range usageMethods {
		got := requestUsage(t, baseURL, method, privateUsage, requestBody(method))
		if got.status != http.StatusOK || got.body["manager"] != "work" || got.body["method"] != method {
			t.Fatalf("private %s with usage capability = %d %v", method, got.status, got.body)
		}
	}

	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		got := requestUsage(t, baseURL, method, publicLayout, requestBody(method))
		if got.status != http.StatusOK || got.body["manager"] != "layouts" {
			t.Fatalf("public layout %s without usage capability = %d %v", method, got.status, got.body)
		}
		got = requestUsage(t, baseURL, method, privateLayout, requestBody(method))
		if got.status != http.StatusOK || got.body["manager"] != "work" {
			t.Fatalf("private layout %s without usage capability = %d %v", method, got.status, got.body)
		}
	}

	// Flip capabilities: the public owner gains ui_placements_usage_v1 while
	// the private Manager loses it.
	layouts.offer(t, assistantwire.CapabilityUIPlacementsV1, assistantwire.CapabilityUIPlacementsUsageV1)
	work.offer(t, assistantwire.CapabilityUIPlacementsV1)
	waitUsage(t, baseURL, http.MethodGet, publicUsage, "", "")

	for _, method := range usageMethods {
		got := requestUsage(t, baseURL, method, publicUsage, requestBody(method))
		if got.status != http.StatusOK || got.body["manager"] != "layouts" || got.body["method"] != method {
			t.Fatalf("public %s with usage capability = %d %v", method, got.status, got.body)
		}
		before := workHits.Load()
		got = requestUsage(t, baseURL, method, privateUsage, requestBody(method))
		if got.status != http.StatusServiceUnavailable || got.body["code"] != assistantwire.CodeUIPlacementsUnavailable {
			t.Fatalf("private %s without usage capability = %d %v", method, got.status, got.body)
		}
		if workHits.Load() != before {
			t.Fatalf("rejected private %s reached the manager", method)
		}
	}

	for _, method := range []string{http.MethodGet, http.MethodPatch} {
		got := requestUsage(t, baseURL, method, privateLayout, requestBody(method))
		if got.status != http.StatusOK || got.body["manager"] != "work" {
			t.Fatalf("private layout %s without usage capability = %d %v", method, got.status, got.body)
		}
	}

	// Usage capability alone without base ui_placements_v1 still fails closed.
	work.offer(t, assistantwire.CapabilityUIPlacementsUsageV1)
	before := workHits.Load()
	got := requestUsage(t, baseURL, http.MethodGet, privateUsage, "")
	if got.status != http.StatusServiceUnavailable || got.body["code"] != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("private GET without base placement capability = %d %v", got.status, got.body)
	}
	if workHits.Load() != before {
		t.Fatal("rejected private GET without base capability reached the manager")
	}

	// Downgrading the public owner drops the advertised feature and fails closed again.
	layouts.offer(t, assistantwire.CapabilityUIPlacementsV1)
	waitUsage(t, baseURL, http.MethodGet, publicUsage, "", assistantwire.CodeUIPlacementsUnavailable)
	before = layoutsHits.Load()
	got = requestUsage(t, baseURL, http.MethodGet, publicUsage, "")
	if got.status != http.StatusServiceUnavailable || got.body["code"] != assistantwire.CodeUIPlacementsUnavailable {
		t.Fatalf("downgraded public GET = %d %v", got.status, got.body)
	}
	if layoutsHits.Load() != before {
		t.Fatal("downgraded public GET reached the manager")
	}

	// Disconnecting the public owner reports assistant_offline rather than
	// ui_placements_unavailable.
	_ = layouts.ws.CloseNow()
	waitUsage(t, baseURL, http.MethodGet, publicUsage, "", assistantwire.CodeAssistantOffline)
}
