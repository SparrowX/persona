package extmgr

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httputil"
	"net/url"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
)

// The benchmarks cover the extension-manager reads on the hub's hot paths: routing a relayed API
// request through the registered extensions, building the node agent filters, resolving event
// subscribers for an emitted topic, and listing or looking up the offered extension tools.

func benchManager(tb testing.TB) *Manager {
	tb.Helper()
	h := &Manager{cfg: &Config{}}
	h.opts.Logf = func(string, ...any) {}
	h.extensions = newExtensionsWith(tb.TempDir(), nil, func(string, ...any) {}, h)
	h.extensions.reg = extension.NewRegistry(tb.TempDir(), nil, nil, 0)
	h.extensions.markets.loaded = true
	h.extensions.markets.byID = map[string]*marketState{}
	h.started = make(chan struct{})
	close(h.started)
	h.stopped = make(chan struct{})
	return h
}

func benchManifest(tb testing.TB, id string, contributes map[string]any) *extension.Manifest {
	tb.Helper()
	raw := make(map[string]json.RawMessage, len(contributes))
	for point, value := range contributes {
		encoded, err := json.Marshal(value)
		if err != nil {
			tb.Fatal(err)
		}
		raw[point] = encoded
	}
	return &extension.Manifest{
		ManifestVersion: extension.ManifestVersion, ID: id, Name: "Example " + id, Version: "1.0.0",
		Engines: extension.Engines{ExtensionProtocol: extension.Protocol}, Contributes: raw,
	}
}

func benchAddExtension(tb testing.TB, h *Manager, manifest *extension.Manifest) {
	tb.Helper()
	if err := h.extensions.reg.AddBuiltin(manifest, "/opt/example", true); err != nil {
		tb.Fatal(err)
	}
}

func benchLoadExtensions(tb testing.TB, h *Manager) {
	tb.Helper()
	if err := h.extensions.reg.Load(context.Background()); err != nil {
		tb.Fatal(err)
	}
}

func BenchmarkAPIRoute(b *testing.B) {
	for _, n := range []int{1, 16, 64} {
		b.Run(fmt.Sprintf("extensions=%d", n), func(b *testing.B) {
			h := benchManager(b)
			for i := range n {
				id := fmt.Sprintf("example-%02d", i)
				prefix := fmt.Sprintf("feed%02d", i)
				benchAddExtension(b, h, benchManifest(b, id, map[string]any{
					"api": []map[string]any{{"id": "api", "prefix": prefix}},
				}))
				h.extensions.byID[id] = &hubExtension{
					id: id, proc: &host.Proc{},
					proxy: httputil.NewSingleHostReverseProxy(&url.URL{Scheme: "http", Host: "127.0.0.1:1"}),
				}
			}
			benchLoadExtensions(b, h)
			lastID, lastPrefix := fmt.Sprintf("example-%02d", n-1), fmt.Sprintf("feed%02d", n-1)
			matchPath := "/api/v1/" + lastPrefix + "/items"
			missPath := "/api/v1/not-a-plugin/items"

			b.Run("match", func(b *testing.B) {
				if hp, item := h.extensions.apiRoute("GET", matchPath); hp == nil || hp.id != lastID || item.Prefix != lastPrefix {
					b.Fatalf("prepared match = %v %+v", hp, item)
				}
				b.ReportAllocs()
				for b.Loop() {
					hp, item := h.extensions.apiRoute("GET", matchPath)
					if hp == nil || hp.id != lastID || item.Prefix != lastPrefix {
						b.Fatalf("apiRoute = %v %+v", hp, item)
					}
				}
			})
			b.Run("miss", func(b *testing.B) {
				if hp, _ := h.extensions.apiRoute("GET", missPath); hp != nil {
					b.Fatalf("prepared miss = %v", hp)
				}
				b.ReportAllocs()
				for b.Loop() {
					if hp, _ := h.extensions.apiRoute("GET", missPath); hp != nil {
						b.Fatalf("apiRoute = %v", hp)
					}
				}
			})
		})
	}
}

func BenchmarkAgentFilters(b *testing.B) {
	for _, n := range []int{1, 16, 64} {
		b.Run(fmt.Sprintf("extensions=%d", n), func(b *testing.B) {
			h := benchManager(b)
			for i := range n {
				id := fmt.Sprintf("example-%02d", i)
				benchAddExtension(b, h, benchManifest(b, id, map[string]any{
					"agent_filters": []map[string]any{{
						"id": "runs", "agents": []string{"codex"},
						"originators": []string{fmt.Sprintf("codex-%02d", i)},
					}},
				}))
			}
			benchLoadExtensions(b, h)
			if got := h.agentFilters(); len(got) != n {
				b.Fatalf("prepared filters = %d, want %d", len(got), n)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got := h.agentFilters(); len(got) != n {
					b.Fatalf("agentFilters = %d, want %d", len(got), n)
				}
			}
		})
	}
}

func BenchmarkEventSubscribers(b *testing.B) {
	for _, n := range []int{1, 16, 64} {
		b.Run(fmt.Sprintf("extensions=%d", n), func(b *testing.B) {
			h := benchManager(b)
			for i := range n {
				id := fmt.Sprintf("example-%02d", i)
				manifest := benchManifest(b, id, map[string]any{
					"events": []map[string]any{{"id": "bench", "subscribe": []string{"todo.changed", "agent.finished"}}},
				})
				manifest.Permissions = extension.Permissions{
					Hub: []string{extension.ScopeTodosRead, extension.ScopeAgentsRead},
				}
				benchAddExtension(b, h, manifest)
			}
			benchLoadExtensions(b, h)
			for _, topic := range []string{"todo.changed", "agent.finished"} {
				b.Run(topic, func(b *testing.B) {
					if got := h.extensions.eventSubscribers(topic); len(got) != n {
						b.Fatalf("prepared subscribers = %v, want %d", got, n)
					}
					b.ReportAllocs()
					for b.Loop() {
						if got := h.extensions.eventSubscribers(topic); len(got) != n {
							b.Fatalf("eventSubscribers = %v, want %d", got, n)
						}
					}
				})
			}
		})
	}
}

func BenchmarkOfferedTools(b *testing.B) {
	ctx := context.Background()
	for _, n := range []int{1, 16, 64} {
		b.Run(fmt.Sprintf("extensions=%d", n), func(b *testing.B) {
			h := benchManager(b)
			for i := range n {
				id := fmt.Sprintf("example-%02d", i)
				benchAddExtension(b, h, benchManifest(b, id, map[string]any{
					"mcp_tools": []map[string]any{{
						"id": fmt.Sprintf("example_%02d_find", i), "description": "Find a thing.",
						"access": "read", "input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
					}},
				}))
			}
			benchLoadExtensions(b, h)
			if got := h.offeredTools(ctx); len(got) != n {
				b.Fatalf("prepared offers = %d, want %d", len(got), n)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got := h.offeredTools(ctx); len(got) != n {
					b.Fatalf("offeredTools = %d, want %d", len(got), n)
				}
			}
		})
	}
}

func BenchmarkExtensionAssistantTool(b *testing.B) {
	const n = 16
	h := benchManager(b)
	for i := range n {
		id := fmt.Sprintf("example-%02d", i)
		benchAddExtension(b, h, benchManifest(b, id, map[string]any{
			"mcp_tools": []map[string]any{{
				"id": fmt.Sprintf("example_%02d_find", i), "description": "Find a thing.",
				"access": "read", "input_schema": map[string]any{"type": "object", "properties": map[string]any{}},
			}},
		}))
	}
	benchLoadExtensions(b, h)
	for _, tc := range []struct {
		name string
		ok   bool
	}{
		{fmt.Sprintf("example_%02d_find", n-1), true},
		{"missing_tool", false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			if got := h.ExtensionAssistantTool(tc.name); got != tc.ok {
				b.Fatalf("prepared lookup = %v, want %v", got, tc.ok)
			}
			b.ReportAllocs()
			for b.Loop() {
				if got := h.ExtensionAssistantTool(tc.name); got != tc.ok {
					b.Fatalf("ExtensionAssistantTool = %v, want %v", got, tc.ok)
				}
			}
		})
	}
}
