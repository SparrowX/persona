package nodecallback_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr/nodecallback"
)

func benchNCBinding(base time.Time) nodecallback.Binding {
	installed := base.Add(-time.Hour).UTC().Truncate(time.Microsecond)
	return nodecallback.NewBinding("box-1", "bench-ext", "slot-bench", installed, 42, true).
		WithEnabled(true).
		WithRunsOnMachine(true).
		WithProcessRun("host-proc-run").
		WithLease(base.Add(15*time.Minute)).
		WithStorageGrant(true, true).
		WithHubScopeChecker(func(string) bool { return true })
}

// BenchmarkRapidNodeCallbackRouteLegacyKB measures a legacy KB callback: policy lookup, binding
// and lease checks, scope check before params, params normalization and executor call.
func BenchmarkRapidNodeCallbackRouteLegacyKB(b *testing.B) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	method := nodecallback.LegacyKBMethods()[0]
	router := nodecallback.NewRouter(nil, func() time.Time { return base })
	binding := benchNCBinding(base)
	params := json.RawMessage(`{"scope":"kb.read","limit":10}`)
	exec := func(_ context.Context, call nodecallback.ResolvedCall) (any, error) {
		if call.Method() == "" {
			return nil, context.Canceled
		}
		return "ok", nil
	}
	ctx := context.Background()
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		out, err := router.Route(ctx, binding, method, params, exec)
		if err != nil || out != "ok" {
			b.Fatalf("Route = (%v, %v), want (ok, nil)", out, err)
		}
		sink++
	}
	if sink == 0 {
		b.Fatal("no route progress")
	}
}

// BenchmarkRapidNodeCallbackRouteStorage measures an opt-in storage callback including the
// host-bound run token derivation.
func BenchmarkRapidNodeCallbackRouteStorage(b *testing.B) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	method := nodecallback.OptInStorageMethods()[0]
	router := nodecallback.NewRouter(nil, func() time.Time { return base })
	router.SetStorageEnabled(true)
	binding := benchNCBinding(base)
	params := json.RawMessage(`{"key":"items/1"}`)
	exec := func(_ context.Context, call nodecallback.ResolvedCall) (any, error) {
		if call.BoundRun() == "" {
			return nil, context.Canceled
		}
		return "ok", nil
	}
	ctx := context.Background()
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		out, err := router.Route(ctx, binding, method, params, exec)
		if err != nil || out != "ok" {
			b.Fatalf("Route = (%v, %v), want (ok, nil)", out, err)
		}
		sink++
	}
	if sink == 0 {
		b.Fatal("no route progress")
	}
}

// BenchmarkRapidNodeCallbackMachineBoundRun measures the deterministic host-bound run token.
func BenchmarkRapidNodeCallbackMachineBoundRun(b *testing.B) {
	installed := time.Date(2026, 12, 20, 11, 0, 0, 123456000, time.UTC)
	var sink int
	b.ReportAllocs()
	for b.Loop() {
		token, err := nodecallback.MachineBoundRun("box-1", "slot-bench", installed, 42, "host-proc-run")
		if err != nil || len(token) == 0 {
			b.Fatalf("MachineBoundRun = (%q, %v)", token, err)
		}
		sink += len(token)
	}
	if sink == 0 {
		b.Fatal("no token progress")
	}
}
