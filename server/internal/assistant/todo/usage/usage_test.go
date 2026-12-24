package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func newManager(t *testing.T) (*platformtest.FakeBase, *component) {
	t.Helper()
	host := platformtest.NewBase(t)
	host.SetDevices(connected("one"), connected("two"))
	c := &component{host: host, enabled: func(context.Context) bool { return true }, now: time.Now, price: (&models.Component{}).ModelPrice}
	return host, c
}

func connected(id string) assistantwire.Device {
	return assistantwire.Device{ID: id, Online: true, Reachable: true, SessionUsage: true}
}

func call(t *testing.T, h *platformtest.FakeBase, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	m := http.NewServeMux()
	for _, p := range h.Patterns() {
		m.HandleFunc(p, h.Route(p))
	}
	w := httptest.NewRecorder()
	m.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func get[T any](t *testing.T, h *platformtest.FakeBase, path string) T {
	t.Helper()
	w := call(t, h, "GET", path, "")
	var out T
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
	}
	return out
}

func snapshot(id wireids.SessionID, rows ...proto.SessionUsageRow) proto.SessionUsage {
	return proto.SessionUsage{SessionID: id, Agent: "claude", Found: true, Rows: rows}
}

func row(id string, input int64) proto.SessionUsageRow {
	return proto.SessionUsageRow{TokenUsage: proto.TokenUsage{ID: id, Model: "claude-opus-5-5", Input: input}}
}

func TestIndependentUsageAcrossBatchesAndRefreshes(t *testing.T) {
	// Two tasks sharing part of a fork and one linking both. The order of reads and cache hits must not matter.
	for _, first := range []string{"a", "b", "both", "a,b", "b,a"} {
		t.Run(first, func(t *testing.T) {
			h, c := newManager(t)
			var calls atomic.Int32
			h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
				if method != proto.MethodSessionUsage || machine != "one" {
					t.Errorf("unexpected call %s %s", machine, method)
				}
				calls.Add(1)
				var out []proto.SessionUsage
				for _, id := range params.(proto.SessionUsageParams).SessionIDs {
					unique := int64(2)
					if id == "b" {
						unique = 5
					}
					out = append(out, snapshot(id, row("shared", 100), row(id.String(), unique)))
				}
				return out, nil
			})
			c.links = func(ctx context.Context, id string, add func(string, string, string)) (bool, error) {
				if id == "a" || id == "both" {
					add("one", "a", "A")
					add("one", "a", "A")
				}
				if id == "b" || id == "both" {
					add("one", "b", "B")
				}
				return id != "gone", nil
			}
			c.routes()
			const list = "/api/v1/todos/usage?ids="
			get[assistantwire.TodoUsageList](t, h, list+first)
			if calls.Load() != 1 {
				t.Fatalf("first batch made %d calls", calls.Load())
			}
			all := get[assistantwire.TodoUsageList](t, h, list+"a,b,both,gone").Todos
			if len(all) != 3 || all["a"].Usage.Total != 102 || all["b"].Usage.Total != 105 || all["both"].Usage.Total != 107 {
				t.Fatalf("totals: %+v", all)
			}
			detail := get[assistantwire.TodoUsageDetail](t, h, "/api/v1/tasks/both/usage")
			if detail.Summary.Usage.Total != 107 || detail.Summary.Usage.Requests != 3 || len(detail.Sessions) != 2 || detail.Sessions[0].Usage.Total+detail.Sessions[1].Usage.Total != 107 {
				t.Fatalf("detail: %+v", detail)
			}
			if calls.Load() > 2 {
				t.Fatalf("cache missed, calls: %d", calls.Load())
			}
			if w := call(t, h, "GET", "/api/v1/todos/gone/usage", ""); w.Code != 404 {
				t.Fatalf("missing task: %d", w.Code)
			}
		})
	}
}

func TestSubagentIDWireCompatibility(t *testing.T) {
	// Older managers and clients exchange the ID as a plain string, including workflow prefixes.
	type legacySubagent struct {
		ID    string                       `json:"id"`
		Usage assistantwire.TodoUsageTotal `json:"usage"`
	}
	for _, id := range []string{"reader", "workflow-1/reader"} {
		raw, err := json.Marshal(legacySubagent{ID: id})
		if err != nil {
			t.Fatal(err)
		}
		var sub assistantwire.TodoUsageSubagent
		if err := json.Unmarshal(raw, &sub); err != nil || sub.ID != assistantwire.TodoUsageSubagentID(id) {
			t.Fatalf("decode %s: %+v, %v", raw, sub, err)
		}
		encoded, err := json.Marshal(sub)
		if err != nil {
			t.Fatal(err)
		}
		var old legacySubagent
		if err := json.Unmarshal(encoded, &old); err != nil || old.ID != id {
			t.Fatalf("legacy decode %s: %+v, %v", encoded, old, err)
		}
	}
}

func TestProviderModelPrices(t *testing.T) {
	const bedrock = "us.anthropic.claude-sonnet-4-5-20250929-v1:0"
	const vertex = "publishers/anthropic/models/claude-sonnet-4-5@20250929"
	key := sessionKey{"one", "session"}
	b := book{lookup: (&models.Component{}).ModelPrice, known: make(map[tier]price)}
	detail := func(model string) assistantwire.TodoUsageDetail {
		t.Helper()
		r := row("request", 1e6)
		r.Model = model
		d := b.detail("task", taskLinks{key: "session"}, map[sessionKey]sample{key: {snapshot: snapshot(key.session, r)}})
		if len(d.Models) != 1 || d.Models[0].Model != model {
			t.Fatalf("lost transcript model %q: %+v", model, d.Models)
		}
		return d
	}
	// An override for the bare ID must not apply to a provider's distinct ID.
	rate := assistantwire.TodoUsageRate{Input: new(7.0)}
	b.table.Prices.Models = map[string]assistantwire.TodoUsageRate{"claude-sonnet-4-5": rate}
	for _, model := range []string{bedrock, vertex} {
		d := detail(model)
		if d.Models[0].PriceSource != "reference" || d.Summary.Usage.Usd == nil || *d.Summary.Usage.Usd != 3 {
			t.Errorf("%s: want $3 from the catalog, got %+v", model, d)
		}
	}
	if d := detail("us.anthropic.claude-sonnet-99-20250929-v1:0"); d.Models[0].PriceSource != "unpriced" || d.Summary.Usage.Usd != nil {
		t.Errorf("unknown generation inherited a price: %+v", d)
	}
	b.table.Prices.Models[bedrock] = rate
	clear(b.known)
	if d := detail(bedrock); d.Models[0].PriceSource != "override" || d.Summary.Usage.Usd == nil || *d.Summary.Usage.Usd != 7 {
		t.Errorf("exact override lost: %+v", d)
	}
}

func TestPriceTiersAndUnknowns(t *testing.T) {
	h, c := newManager(t)
	c.links = func(ctx context.Context, id string, add func(string, string, string)) (bool, error) {
		add("one", id, "session")
		return true, nil
	}
	c.routes()
	h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
		var result []proto.SessionUsage
		for _, id := range params.(proto.SessionUsageParams).SessionIDs {
			r := row("key", 1e6)
			r.CacheRead, r.CacheWrite, r.CacheWrite1h, r.Output = 1e6, 2e6, 1e6, 1e6
			r.Subagent = "reader"
			rows := []proto.SessionUsageRow{r}
			switch id {
			case "unknown":
				x := row("", 1e6)
				x.Model = "not-in-catalog"
				rows = append(rows, x)
			case "fast":
				rows[0].Fast = true
			case "unpriced":
				rows[0].Model = "missing-cache-price"
			case "clamp":
				rows[0].CacheWrite1h = 3e6
			}
			result = append(result, snapshot(id, rows...))
		}
		return result, nil
	})
	normal := c.price
	c.price = func(id string) *proto.ModelPrice {
		if id == "missing-cache-price" {
			return &proto.ModelPrice{Input: 10, Output: 15}
		}
		return normal(id)
	}
	detail := func(id string) assistantwire.TodoUsageDetail {
		return get[assistantwire.TodoUsageDetail](t, h, "/api/v1/todos/"+id+"/usage")
	}
	expect := func(usd *float64, want float64) {
		t.Helper()
		if usd == nil || math.Abs(*usd-want) > 1e-8 {
			t.Fatalf("want $%g, got %v", want, usd)
		}
	}
	d := detail("known")
	if d.Summary.Usage.Total != 5e6 || d.Summary.Usage.CacheWrite1h != 1e6 || len(d.Sessions[0].Subagents) != 1 || d.Models[0].PriceSource != "reference" {
		t.Fatalf("wrong breakdown: %+v", d)
	}
	expect(d.Summary.Usage.Usd, 37.2)
	if got := d.Sessions[0].Subagents[0].ID; got != "reader" {
		t.Fatalf("subagent ID = %q, want reader", got)
	}
	expect(d.Sessions[0].Subagents[0].Usage.Usd, 37.2)
	expect(detail("clamp").Summary.Usage.Usd, 40.2)
	unknown := detail("unknown")
	if unknown.Summary.Usage.Usd != nil || len(unknown.Models) != 2 {
		t.Fatalf("unexpected price: %+v", unknown)
	}
	if unknown.Models[1].PriceSource != "unpriced" || unknown.Models[1].Usage.Usd != nil || unknown.Models[1].Usage.Total != 1e6 {
		t.Fatalf("unknown model got a substitute rate: %+v", unknown)
	}
	expect(unknown.Models[0].Usage.Usd, 37.2)
	for _, id := range []string{"fast", "unpriced"} {
		got := detail(id)
		if got.Summary.Usage.Usd != nil || got.Summary.Usage.Total != 5e6 || got.Models[0].PriceSource != "unpriced" {
			t.Fatalf("%s: %+v", id, got)
		}
	}
	const prices = "/api/v1/usage/prices"
	for _, body := range []string{"null", "{}{}", "{\"typo\":1}", `{"default":{"input":1}}`, `{"models":{" ":{"input":0,"output":0,"cache_read":0,"cache_write":0}}}`, `{"default":{"input":1,"output":-1,"cache_read":0,"cache_write":1}}`} {
		if w := call(t, h, "PUT", prices, body); w.Code != 400 {
			t.Errorf("%s: %d", body, w.Code)
		}
	}
	override := `{"default":{"input":3,"output":2,"cache_read":1,"cache_write":1},"models":{"claude-opus-5-5":{"input":0,"output":0,"cache_read":0,"cache_write":0}}}`
	if w := call(t, h, "PUT", prices, override); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	pricesRead := get[assistantwire.TodoUsagePriceTable](t, h, prices)
	expect(pricesRead.BuiltinDefault.CacheWrite1h, 8)
	expect(pricesRead.Prices.Default.Input, 3)
	d = detail("known")
	if !d.Summary.Custom || d.Models[0].PriceSource != "override" {
		t.Fatalf("override not labelled: %+v", d)
	}
	expect(d.Summary.Usage.Usd, 0)
	if d := detail("unknown"); d.Summary.Usage.Usd != nil || d.Models[1].Usage.Usd != nil {
		t.Fatal("editor defaults must never price an unknown model")
	}
	named := `{"models":{"not-in-catalog":{"input":3,"output":2,"cache_read":1,"cache_write":1}}}`
	if w := call(t, h, "PUT", prices, named); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	expect(detail("unknown").Summary.Usage.Usd, 40.2)
	if w := call(t, h, "PUT", prices, "{}"); w.Code != 200 {
		t.Fatal(w.Body.String())
	}
	expect(detail("known").Summary.Usage.Usd, 37.2)
}

func TestSnapshotsAcrossMachinesFailuresAndRestart(t *testing.T) {
	h, c := newManager(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	links := func(ctx context.Context, id string, add func(string, string, string)) (bool, error) {
		add("two", "b", "B")
		add("one", "a", "A")
		return true, nil
	}
	c.links = links
	c.routes()
	var calls atomic.Int32
	h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
		calls.Add(1)
		r := row("shared", 100)
		if machine == "one" {
			return []proto.SessionUsage{snapshot("a", r, row("", 2))}, nil
		}
		r.Output = 7
		return []proto.SessionUsage{snapshot("b", r, row("", 5))}, nil
	})
	const path = "/api/v1/todos/both/usage"
	read := func(h *platformtest.FakeBase) assistantwire.TodoUsageSummary {
		return get[assistantwire.TodoUsageDetail](t, h, path).Summary
	}
	if s := read(h); s.Usage.Total != 114 || s.Usage.Requests != 3 || s.Stale || s.Partial || s.Found != 2 {
		t.Fatalf("initial: %+v", s)
	}
	h.SetDevices(connected("one"), assistantwire.Device{ID: "two"})
	if s := read(h); !s.Stale || s.Partial || s.Usage.Total != 114 || calls.Load() != 2 {
		t.Fatalf("offline within TTL: %+v", s)
	}
	h.SetDevices(connected("one"), connected("two"))
	h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
		calls.Add(1)
		return nil, errors.New("transport disconnected")
	})
	now = now.Add(2 * time.Minute)
	for range 3 {
		if s := read(h); !s.Stale || s.Partial || s.Usage.Total != 114 {
			t.Fatalf("failure: %+v", s)
		}
	}
	if calls.Load() != 4 {
		t.Fatalf("retried during backoff: %d", calls.Load())
	}
	// Restart with only an older node and a disconnected one. Neither may be called.
	restarted, next := newManager(t)
	restarted.SetStore(h.Store())
	restarted.SetDevices(assistantwire.Device{ID: "one", Online: true, Reachable: true}, assistantwire.Device{ID: "two"})
	restarted.HandleCalls(func(context.Context, string, string, any) (any, error) {
		t.Error("called an offline or old node")
		return nil, nil
	})
	next.links = links
	next.routes()
	if s := read(restarted); !s.Stale || s.Partial || s.Usage.Total != 114 {
		t.Fatalf("on restart: %+v", s)
	}
	h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
		if machine == "one" {
			return []proto.SessionUsage{{SessionID: "a"}}, nil
		}
		return []proto.SessionUsage{snapshot("b", row("changed", 9))}, nil
	})
	now = now.Add(2 * time.Minute)
	if s := read(h); s.Stale || !s.Partial || s.Found != 1 || s.Usage.Total != 9 {
		t.Fatalf("missing transcript: %+v", s)
	}
}

func TestCoalescedBatchesAndOwnerScope(t *testing.T) {
	h, c := newManager(t)
	c.links = func(ctx context.Context, id string, add func(string, string, string)) (bool, error) {
		for i := range proto.SessionUsageLimit + 1 {
			add("one", fmt.Sprintf("s-%03d", i), "")
		}
		return true, nil
	}
	c.routes()
	var calls atomic.Int32
	h.HandleCalls(func(ctx context.Context, machine, method string, params any) (any, error) {
		ids := params.(proto.SessionUsageParams).SessionIDs
		if len(ids) > proto.SessionUsageLimit {
			t.Errorf("oversized batch: %d", len(ids))
		}
		calls.Add(1)
		out := make([]proto.SessionUsage, 0, len(ids))
		for _, id := range ids {
			out = append(out, snapshot(id, row(id.String(), 1)))
		}
		return out, nil
	})
	for _, pattern := range h.Patterns() {
		for _, header := range []string{assistantwire.RoleHeader, assistantwire.ExtensionHeader} {
			r := httptest.NewRequest(strings.Fields(pattern)[0], "/", nil)
			r.Header.Set(header, "answer")
			w := httptest.NewRecorder()
			h.Route(pattern)(w, r)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s allowed %s: %d", pattern, header, w.Code)
			}
		}
	}
	if calls.Load() != 0 {
		t.Fatal("node call before access check")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			w := call(t, h, "GET", "/api/v1/tasks/usage?ids=one", "")
			var out assistantwire.TodoUsageList
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.Todos["one"].Usage.Total != proto.SessionUsageLimit+1 {
				t.Errorf("incomplete: %s", w.Body)
			}
		})
	}
	wg.Wait()
	if calls.Load() != 2 {
		t.Fatalf("overlapping reads made %d calls, want two chunks", calls.Load())
	}
	ids := strings.Join(slices.Repeat([]string{"id"}, 201), ",")
	for _, suffix := range []string{"", ids} {
		if w := call(t, h, "GET", "/api/v1/todos/usage?ids="+suffix, ""); w.Code != 400 {
			t.Fatalf("bad ids: %d", w.Code)
		}
	}
}

type singleReadStore struct {
	*platformtest.MemStore
	reads int
}

func (s *singleReadStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	s.reads++
	return s.MemStore.Setting(ctx, key, out)
}

type batchReadStore struct {
	*singleReadStore
	batches int
}

func (s *batchReadStore) Settings(_ context.Context, keys []string) (map[string]json.RawMessage, error) {
	s.batches++
	if err, _ := s.Failures(); err != nil {
		return nil, err
	}
	rows := make(map[string]json.RawMessage)
	for _, key := range keys {
		if data, ok := s.Raw(key); ok {
			rows[key] = data
		}
	}
	return rows, nil
}

func TestColdSnapshotReads(t *testing.T) {
	for _, tc := range []struct {
		name             string
		batches, singles int
	}{
		{"batch", 1, 0},
		{"single-key fallback", 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, c := newManager(t)
			h.SetDevices() // Offline reads must come from the durable snapshots.
			single := &singleReadStore{MemStore: h.MemStore()}
			bulk := &batchReadStore{singleReadStore: single}
			if tc.batches > 0 {
				h.SetStore(bulk)
			} else {
				h.SetStore(single)
			}
			a, b, missing := sessionKey{"one", "a"}, sessionKey{"two", "a"}, sessionKey{"one", "b"}
			want := map[sessionKey]int64{a: 3, b: 7}
			for key, tokens := range want {
				if err := single.PutSetting(t.Context(), key.setting(), snapshot(key.session, row("request", tokens))); err != nil {
					t.Fatal(err)
				}
			}
			keys := map[sessionKey]bool{a: true, b: true, missing: true}
			for range 2 { // The warm read must not hit either store method.
				got := c.snapshots(t.Context(), keys)
				if bulk.batches != tc.batches || single.reads != tc.singles {
					t.Fatalf("Settings calls = %d, Setting calls = %d, want %d and %d", bulk.batches, single.reads, tc.batches, tc.singles)
				}
				if len(got) != 3 || got[missing].snapshot.Found {
					t.Fatalf("unexpected snapshots: %+v", got)
				}
				for key, tokens := range want {
					v := got[key]
					if !v.stale || !v.snapshot.Found || len(v.snapshot.Rows) != 1 || v.snapshot.Rows[0].Input != tokens {
						t.Fatalf("%v: %+v", key, v)
					}
				}
			}
		})
	}
}

func TestColdReadFailureBeforeDefinitiveMiss(t *testing.T) {
	for _, mode := range []string{"batch", "single-key fallback"} {
		t.Run(mode, func(t *testing.T) {
			h, c := newManager(t)
			store := &singleReadStore{MemStore: h.MemStore()}
			missing, unavailable := sessionKey{"one", "a"}, sessionKey{"two", "a"}
			keys := map[sessionKey]bool{missing: true, unavailable: true}
			for key := range keys {
				if err := store.PutSetting(t.Context(), key.setting(), snapshot(key.session, row("old", 10))); err != nil {
					t.Fatal(err)
				}
			}
			store.FailSettings(errors.New("store unavailable"))
			if mode == "batch" {
				h.SetStore(&batchReadStore{singleReadStore: store})
			} else {
				h.SetStore(store)
			}
			h.HandleCalls(func(_ context.Context, machine, _ string, _ any) (any, error) {
				if machine == "one" {
					return []proto.SessionUsage{{SessionID: "a", Found: false}}, nil
				}
				return nil, errors.New("node unavailable")
			})
			got := c.snapshots(t.Context(), keys)
			if got[missing].snapshot.SessionID != "a" || got[missing].snapshot.Found || got[unavailable].snapshot.SessionID != "" {
				t.Fatalf("expected one definitive miss and one unanswered session: %+v", got)
			}

			// A fresh manager with both machines offline can only see what was persisted.
			restarted, next := newManager(t)
			restarted.SetDevices()
			store.FailSettings(nil)
			restarted.SetStore(h.Store())
			got = next.snapshots(t.Context(), keys)
			if s := got[missing].snapshot; s.SessionID != "a" || s.Found || len(s.Rows) != 0 {
				t.Errorf("definitive miss did not replace the stored snapshot: %+v", s)
			}
			if s := got[unavailable]; !s.stale || !s.snapshot.Found || len(s.snapshot.Rows) != 1 || s.snapshot.Rows[0].Input != 10 {
				t.Errorf("node error lost the stored snapshot: %+v", s)
			}
		})
	}
}

func TestSnapshotStoreRetries(t *testing.T) {
	h, c := newManager(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	key := sessionKey{"one", "a"}
	read := func(c *component) sample {
		return c.snapshots(t.Context(), map[sessionKey]bool{key: true})[key]
	}
	h.HandleCalls(func(context.Context, string, string, any) (any, error) {
		return []proto.SessionUsage{snapshot("a", row("same", 10))}, nil
	})
	store := h.MemStore()
	store.FailPuts(errors.New("write unavailable"))
	if got := read(c); !got.snapshot.Found || got.stale {
		t.Fatalf("write failure hid an available result: %+v", got)
	}
	store.FailPuts(nil)
	now = now.Add(2 * time.Minute)
	read(c)
	now = now.Add(2 * time.Minute)
	read(c)
	if store.Puts() != 1 {
		t.Errorf("unchanged counters should be saved once after recovery, got %d writes", store.Puts())
	}

	restarted, next := newManager(t)
	restarted.SetStore(store)
	restarted.SetDevices()
	next.now = c.now
	store.FailKey(key.setting(), errors.New("read unavailable"))
	if got := read(next); got.snapshot.Found {
		t.Fatalf("unexpected offline usage during a failed read: %+v", got)
	}
	store.FailKey(key.setting(), nil)
	now = now.Add(2 * time.Minute)
	if got := read(next); !got.snapshot.Found || !got.stale {
		t.Fatalf("offline manager did not retry reading the last snapshot: %+v", got)
	}
}

func TestRolloutOmissionRetriesWithoutClearingSnapshot(t *testing.T) {
	h, c := newManager(t)
	now := time.Now()
	c.now = func() time.Time { return now }
	key, peer := sessionKey{"one", "a"}, sessionKey{"one", "b"}
	keys := map[sessionKey]bool{key: true, peer: true}
	if err := h.Store().PutSetting(t.Context(), key.setting(), snapshot(key.session, row("old", 10))); err != nil {
		t.Fatal(err)
	}
	reply := []proto.SessionUsage{snapshot(peer.session, row("peer", 3))}
	h.HandleCalls(func(context.Context, string, string, any) (any, error) { return reply, nil })
	checkStored := func(found bool, input int64) {
		t.Helper()
		var stored proto.SessionUsage
		ok, err := h.Store().Setting(t.Context(), key.setting(), &stored)
		if err != nil || !ok || stored.SessionID != key.session || stored.Found != found ||
			(found && (len(stored.Rows) != 1 || stored.Rows[0].Input != input)) || (!found && len(stored.Rows) != 0) {
			t.Fatalf("stored snapshot: %+v, %v", stored, err)
		}
	}
	got := c.snapshots(t.Context(), keys)
	if s := got[key]; !s.stale || len(s.snapshot.Rows) != 1 || s.snapshot.Rows[0].Input != 10 || got[peer].stale || !got[peer].snapshot.Found {
		t.Fatalf("omitted session should keep its previous snapshot: %+v", got)
	}
	checkStored(true, 10)
	now = now.Add(retryAfter)
	reply = []proto.SessionUsage{snapshot(key.session, row("new", 20))}
	if s := c.snapshots(t.Context(), keys)[key]; s.stale || len(s.snapshot.Rows) != 1 || s.snapshot.Rows[0].Input != 20 {
		t.Fatalf("retry: %+v", s)
	}
	checkStored(true, 20)
	now = now.Add(refreshAfter)
	reply = []proto.SessionUsage{{SessionID: key.session}}
	if s := c.snapshots(t.Context(), keys)[key]; s.stale || s.snapshot.Found {
		t.Fatalf("definitive miss: %+v", s)
	}
	checkStored(false, 0)
}
