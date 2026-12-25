package nodecallback_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	contract "github.com/nwverse/persona/server/internal/extension/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/hostmodule"
	"github.com/nwverse/persona/server/internal/extmgr/nodecallback"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
)

var rapidNCErrExec = errors.New("rapid: executor refused")

func rapidNCCode(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

type rapidNCTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func rapidNCRPCError(t rapidNCTB, err error) *rpc.Error {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) || re == nil {
		t.Fatalf("error = %v, want *rpc.Error", err)
	}
	return re
}

// rapidNCValidExt mirrors the hostmodule.ModuleExtensionID shape: bounded lower alnum start, then a-z0-9_-.
func rapidNCValidExt(s string) bool {
	if len(s) == 0 || len(s) > 32 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || i > 0 && (c == '_' || c == '-')
		if !ok {
			return false
		}
	}
	return true
}

func rapidNCValidToken(s string, most int, extra string) bool {
	if len(s) == 0 || len(s) > most {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.ContainsRune("._:-"+extra, rune(c))
		if !ok {
			return false
		}
	}
	return true
}

// TestRapidNodeCallbackPolicyInvariants checks the closed method catalog against the proto
// predicates, the opt-in storage toggle and the sorted accessor lists.
func TestRapidNodeCallbackPolicyInvariants(t *testing.T) {
	legacy := nodecallback.LegacyKBMethods()
	optIn := nodecallback.OptInStorageMethods()
	nodeSafe := nodecallback.NodeSafeMethods()
	hubOnly := nodecallback.HubOnlyMethods()

	if len(legacy) != 13 {
		t.Fatalf("LegacyKBMethods() len = %d, want 13", len(legacy))
	}
	if len(optIn) != 3 {
		t.Fatalf("OptInStorageMethods() len = %d, want 3", len(optIn))
	}
	union := append(append([]string(nil), legacy...), optIn...)
	slices.Sort(union)
	if !slices.Equal(union, nodeSafe) {
		t.Fatalf("legacy+optIn = %v, want NodeSafeMethods %v", union, nodeSafe)
	}
	for _, method := range legacy {
		if slices.Contains(optIn, method) {
			t.Fatalf("method %q is both legacy KB and opt-in storage", method)
		}
	}
	for _, method := range nodeSafe {
		if slices.Contains(hubOnly, method) {
			t.Fatalf("method %q is both NodeSafe and HubOnly", method)
		}
	}
	for name, list := range map[string][]string{"legacy": legacy, "optin": optIn, "nodesafe": nodeSafe, "hubonly": hubOnly} {
		if !slices.IsSorted(list) {
			t.Fatalf("%s list is not sorted: %v", name, list)
		}
		for i, method := range list {
			if i > 0 && list[i-1] == method {
				t.Fatalf("%s list repeats %q", name, method)
			}
		}
	}

	methods := append(append([]string(nil), nodeSafe...), hubOnly...)
	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.SampledFrom(methods).Draw(rt, "method")
		storageOptIn := rapid.Bool().Draw(rt, "storageOptIn")
		policy, ok := nodecallback.Lookup(method)
		if !ok {
			rt.Fatalf("Lookup(%q) missing from catalog", method)
		}
		if policy.Method() != method {
			rt.Fatalf("Lookup(%q).Method() = %q", method, policy.Method())
		}
		if policy.Permission() != contract.Permission(policy.Scope()) || !policy.Permission().Valid() {
			rt.Fatalf("policy %q permission = %q scope = %q", method, policy.Permission(), policy.Scope())
		}
		if policy.NodeSafe() != proto.PluginNodeSafeMethod(method) {
			rt.Fatalf("NodeSafe()=%v disagrees with proto.PluginNodeSafeMethod(%q)=%v", policy.NodeSafe(), method, proto.PluginNodeSafeMethod(method))
		}
		if policy.LegacyKB() {
			if !proto.PluginNodeHubMethod(method) || proto.PluginNodeStorageMethod(method) {
				rt.Fatalf("legacy KB %q proto predicates disagree", method)
			}
			if policy.RequiresOptIn() || policy.Category() != nodecallback.CategoryKB || !policy.NodeSafe() {
				rt.Fatalf("legacy KB %q policy flags disagree: %+v", method, policy)
			}
		}
		if policy.RequiresOptIn() {
			if !proto.PluginNodeStorageMethod(method) || proto.PluginNodeHubMethod(method) {
				rt.Fatalf("opt-in storage %q proto predicates disagree", method)
			}
			if policy.Category() != nodecallback.CategoryStorage || policy.Scope() != nodecallback.ScopeStorage || !policy.NodeSafe() {
				rt.Fatalf("opt-in storage %q policy flags disagree: %+v", method, policy)
			}
		}
		nsPolicy, nsOK := nodecallback.LookupNodeSafe(method)
		if nsOK != policy.NodeSafe() || (nsOK && nsPolicy.Method() != method) {
			rt.Fatalf("LookupNodeSafe(%q) = (%+v, %v), policy NodeSafe=%v", method, nsPolicy, nsOK, policy.NodeSafe())
		}
		wantAllowedOn := policy.NodeSafe() && (policy.LegacyKB() || policy.RequiresOptIn() && storageOptIn)
		gotPolicy, gotAllowed := nodecallback.AllowedOnNode(method, storageOptIn)
		if gotAllowed != wantAllowedOn {
			rt.Fatalf("AllowedOnNode(%q, %v) = (%+v, %v), want allowed=%v", method, storageOptIn, gotPolicy, gotAllowed, wantAllowedOn)
		}
		if gotAllowed && gotPolicy.Method() != method {
			rt.Fatalf("AllowedOnNode(%q, %v) returned policy for %q", method, storageOptIn, gotPolicy.Method())
		}
		// The node relay predicate mirrors the same closed set and opt-in.
		var allowedList []string
		if storageOptIn {
			allowedList = nodecallback.OptInStorageMethods()
		}
		wantRelay := policy.LegacyKB() || policy.RequiresOptIn() && storageOptIn
		if gotRelay := proto.PluginNodeRelayAllowed(method, allowedList); gotRelay != wantRelay {
			rt.Fatalf("PluginNodeRelayAllowed(%q, %v) = %v, want %v", method, allowedList, gotRelay, wantRelay)
		}
		if !policy.NodeSafe() && (policy.LegacyKB() || policy.RequiresOptIn() || policy.Category() == nodecallback.CategoryKB) {
			rt.Fatalf("hub-only method %q carries node-safe flags: %+v", method, policy)
		}
	})
}

// rapidNCBindingSpec is the generated host binding state used by the Router reference model.
type rapidNCBindingSpec struct {
	machineID         string
	extensionID       string
	storageKey        string
	installedAt       time.Time
	effectiveRevision int64
	revisionActive    bool
	enabled           bool
	runsOnMachine     bool
	leaseMode         string // none, live, expired, past
	leaseUntil        time.Time
	publicRuntime     bool
	hasStorageGrant   bool
	processRun        string
	scopeMode         string // nil, allow, deny
	generation        contract.Generation
	invocationID      contract.InvocationID
}

func drawRapidNCBindingSpec(rt *rapid.T, now time.Time) rapidNCBindingSpec {
	spec := rapidNCBindingSpec{
		machineID:         rapid.SampledFrom([]string{"", "box-1", "box-2"}).Draw(rt, "machineID"),
		extensionID:       rapid.SampledFrom([]string{"", "ext", "ext-2", "Bad Ext", "other"}).Draw(rt, "extensionID"),
		storageKey:        rapid.SampledFrom([]string{"", "slot-1", "slot-2"}).Draw(rt, "storageKey"),
		effectiveRevision: rapid.SampledFrom([]int64{-5, 0, 1, 77}).Draw(rt, "effectiveRevision"),
		revisionActive:    rapid.Bool().Draw(rt, "revisionActive"),
		enabled:           rapid.Bool().Draw(rt, "enabled"),
		runsOnMachine:     rapid.Bool().Draw(rt, "runsOnMachine"),
		leaseMode:         rapid.SampledFrom([]string{"none", "live", "expired", "past"}).Draw(rt, "leaseMode"),
		publicRuntime:     rapid.Bool().Draw(rt, "publicRuntime"),
		hasStorageGrant:   rapid.Bool().Draw(rt, "hasStorageGrant"),
		processRun:        rapid.SampledFrom([]string{"", "host-proc-run-1"}).Draw(rt, "processRun"),
		scopeMode:         rapid.SampledFrom([]string{"nil", "allow", "deny"}).Draw(rt, "scopeMode"),
		generation:        contract.Generation(rapid.SampledFrom([]uint64{0, 1, 2, 3}).Draw(rt, "generation")),
		invocationID:      contract.InvocationID(rapid.SampledFrom([]string{"", "inv-1", "bad id", strings.Repeat("i", 129)}).Draw(rt, "invocationID")),
	}
	switch rapid.IntRange(0, 2).Draw(rt, "installedKind") {
	case 0:
		spec.installedAt = time.Time{}
	case 1:
		spec.installedAt = now.Add(-time.Hour).UTC().Truncate(time.Microsecond)
	default:
		spec.installedAt = now.Add(-time.Hour).UTC().Truncate(time.Microsecond).Add(123456789 * time.Nanosecond)
	}
	spec.leaseUntil = now.Add(15 * time.Minute)
	return spec
}

func (s rapidNCBindingSpec) binding() nodecallback.Binding {
	b := nodecallback.NewBinding(s.machineID, s.extensionID, s.storageKey, s.installedAt, s.effectiveRevision, s.revisionActive).
		WithEnabled(s.enabled).
		WithRunsOnMachine(s.runsOnMachine).
		WithProcessRun(s.processRun).
		WithStorageGrant(s.publicRuntime, s.hasStorageGrant).
		WithGuard(s.generation, s.invocationID)
	switch s.leaseMode {
	case "live":
		b = b.WithLease(s.leaseUntil)
	case "expired":
		b = b.WithLeaseExpired()
	case "past":
		b = b.WithLease(s.leaseUntil.Add(-time.Hour))
	}
	switch s.scopeMode {
	case "allow":
		b = b.WithHubScopeChecker(func(string) bool { return true })
	case "deny":
		b = b.WithHubScopeChecker(func(string) bool { return false })
	}
	return b
}

type rapidNCRouteExpect struct {
	code       string
	needle     string
	wantData   string
	execCalled bool
	execErr    bool
	wantBound  string
	wantParams string
}

func rapidNCExpect(
	method string,
	storageOn bool,
	spec rapidNCBindingSpec,
	params json.RawMessage,
	execErr bool,
	guardOn, guardEnabled bool,
	now time.Time,
	activeExt contract.ModuleExtensionID,
	activeGen contract.Generation,
	activePerm contract.Permission,
) rapidNCRouteExpect {
	out := rapidNCRouteExpect{execErr: execErr}
	policy, known := nodecallback.Lookup(method)
	allowed := known && policy.NodeSafe() && proto.PluginNodeSafeMethod(method) &&
		(policy.LegacyKB() && proto.PluginNodeHubMethod(method) ||
			policy.RequiresOptIn() && storageOn && proto.PluginNodeStorageMethod(method))
	if !allowed {
		out.code = extension.CodeUnknownMethod
		out.needle = "unknown method " + method
		return out
	}
	deny := func(why string) rapidNCRouteExpect {
		out.code = extension.CodePermissionDenied
		out.needle = why
		return out
	}
	if spec.machineID == "" {
		return deny("not from a computer of this hub")
	}
	if spec.extensionID == "" || !spec.enabled || !spec.revisionActive {
		return deny("no such extension program")
	}
	if !spec.runsOnMachine {
		return deny("the extension is not switched on for this computer")
	}
	leaseUntil := spec.leaseUntil
	if spec.leaseMode == "past" {
		leaseUntil = leaseUntil.Add(-time.Hour)
	}
	if spec.leaseMode == "expired" || (spec.leaseMode != "none" && now.After(leaseUntil)) {
		return deny("lease expired")
	}
	if !policy.LegacyKB() && spec.leaseMode == "none" {
		return deny("no active host lease")
	}
	switch policy.Category() {
	case nodecallback.CategoryKB:
		if spec.scopeMode == "nil" || spec.scopeMode == "deny" {
			out.code = extension.CodePermissionDenied
			out.needle = "requires " + policy.Scope()
			data, _ := json.Marshal(map[string]string{"scope": policy.Scope()})
			out.wantData = string(data)
			return out
		}
	case nodecallback.CategoryStorage:
		if !spec.publicRuntime || !spec.hasStorageGrant {
			return deny("requires " + policy.Scope())
		}
		bound, err := nodecallback.MachineBoundRun(spec.machineID, spec.storageKey, spec.installedAt, spec.effectiveRevision, spec.processRun)
		if err != nil {
			return deny("host process run binding required")
		}
		out.wantBound = bound
	default:
		return deny("unsupported callback category")
	}
	normalized := params
	if len(normalized) == 0 {
		normalized = json.RawMessage(`{}`)
	}
	out.wantParams = string(normalized)
	if !guardOn {
		out.execCalled = true
		return out
	}
	invID := spec.invocationID
	validInv := invID == "" || rapidNCValidToken(string(invID), 128, "")
	if !rapidNCValidExt(spec.extensionID) || spec.generation == 0 || !validInv ||
		!rapidNCValidToken(policy.Method(), 128, "/") || !rapidNCValidToken(string(policy.Permission()), 128, "") {
		return deny("invalid host module context")
	}
	if !guardEnabled {
		return deny(hostmodule.ErrDisabled.Error())
	}
	ext := contract.ModuleExtensionID(spec.extensionID)
	switch {
	case ext != activeExt:
		return deny(hostmodule.ErrDisabled.Error())
	case spec.generation != activeGen:
		return deny(hostmodule.ErrStaleGeneration.Error())
	case policy.Permission() != activePerm:
		return deny(hostmodule.ErrPermissionDenied.Error())
	}
	out.execCalled = true
	return out
}

// TestRapidNodeCallbackRouterModel drives Router across storage toggle operations and generated
// bindings, checking admission order, scope-before-exec, normalized params, bound run derivation
// and the hostmodule guard fence against an independent reference.
func TestRapidNodeCallbackRouterModel(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	methods := append(append([]string(nil), nodecallback.NodeSafeMethods()...), nodecallback.HubOnlyMethods()...)
	methods = append(methods, "unknown.method")

	rapid.Check(t, func(rt *rapid.T) {
		method := rapid.SampledFrom(methods).Draw(rt, "method")
		guardOn := rapid.Bool().Draw(rt, "guardOn")
		guardEnabled := rapid.Bool().Draw(rt, "guardEnabled")
		guard := hostmodule.NewGuard(nil)
		var activeGen contract.Generation
		var activePerm contract.Permission
		activeExt := contract.ModuleExtensionID("ext")
		policy, known := nodecallback.Lookup(method)
		if guardOn {
			if guardEnabled {
				guard.SetEnabled(true)
				activePerm = contract.Permission("guard.perm")
				if known && policy.NodeSafe() {
					activePerm = policy.Permission()
				}
				gen, err := guard.Enable(activeExt, activePerm)
				if err != nil {
					rt.Fatalf("guard.Enable error = %v", err)
				}
				activeGen = gen
			}
		}
		router := nodecallback.NewRouter(nil, func() time.Time { return base })
		if guardOn {
			router.SetGuard(guard)
		}
		storageOn := rapid.Bool().Draw(rt, "initialStorageOn")
		router.SetStorageEnabled(storageOn)

		ops := rapid.IntRange(1, 4).Draw(rt, "ops")
		for i := range ops {
			if rapid.Bool().Draw(rt, fmt.Sprintf("toggle%d", i)) {
				storageOn = rapid.Bool().Draw(rt, fmt.Sprintf("storageOn%d", i))
				router.SetStorageEnabled(storageOn)
				if router.StorageEnabled() != storageOn {
					rt.Fatalf("StorageEnabled() = %v, want %v", router.StorageEnabled(), storageOn)
				}
				if !storageOn && router.CallbackMethods() != nil {
					rt.Fatalf("CallbackMethods() = %v while disabled, want nil", router.CallbackMethods())
				}
				if storageOn {
					want := nodecallback.OptInStorageMethods()
					if !slices.Equal(router.CallbackMethods(), want) {
						rt.Fatalf("CallbackMethods() = %v, want %v", router.CallbackMethods(), want)
					}
				}
				continue
			}
			spec := drawRapidNCBindingSpec(rt, base)
			params := rapid.SampledFrom([]json.RawMessage{
				nil,
				{},
				json.RawMessage(`{}`),
				json.RawMessage(`{"scope":"kb.read","n":1}`),
				json.RawMessage(`{"nested":{"ok":true}}`),
				json.RawMessage(`not-json`),
			}).Draw(rt, fmt.Sprintf("params%d", i))
			execErr := rapid.Bool().Draw(rt, fmt.Sprintf("execErr%d", i))
			called := false
			var got nodecallback.ResolvedCall
			exec := func(_ context.Context, call nodecallback.ResolvedCall) (any, error) {
				called = true
				got = call
				if execErr {
					return nil, rapidNCErrExec
				}
				return "exec-result", nil
			}
			out, err := router.Route(context.Background(), spec.binding(), method, params, exec)
			want := rapidNCExpect(method, storageOn, spec, params, execErr, guardOn, guardEnabled, base, activeExt, activeGen, activePerm)
			if called != want.execCalled {
				rt.Fatalf("op %d method=%q exec called=%v, want %v (err=%v)", i, method, called, want.execCalled, err)
			}
			if want.code != "" {
				re := rapidNCRPCError(rt, err)
				if re.Code != want.code {
					rt.Fatalf("op %d method=%q code = %q, want %q (message=%q)", i, method, re.Code, want.code, re.Message)
				}
				if !strings.Contains(re.Message, want.needle) {
					rt.Fatalf("op %d method=%q message = %q, want containment of %q", i, method, re.Message, want.needle)
				}
				if want.wantData != "" && string(re.Data) != want.wantData {
					rt.Fatalf("op %d method=%q data = %s, want %s", i, method, re.Data, want.wantData)
				}
				if called {
					rt.Fatalf("op %d method=%q executor ran on denied callback", i, method)
				}
				continue
			}
			if want.execErr {
				if !errors.Is(err, rapidNCErrExec) {
					rt.Fatalf("op %d method=%q error = %v, want executor error", i, method, err)
				}
				if out != nil {
					rt.Fatalf("op %d method=%q out = %v, want nil", i, method, out)
				}
			} else if err != nil || out != "exec-result" {
				rt.Fatalf("op %d method=%q Route() = (%v, %v), want (exec-result, nil)", i, method, out, err)
			}
			if got.Method() != method || got.Policy().Method() != method {
				rt.Fatalf("op %d resolved method = %q/%q, want %q", i, got.Method(), got.Policy().Method(), method)
			}
			if got.MachineID() != spec.machineID || got.ExtensionID() != spec.extensionID || got.StorageKey() != spec.storageKey {
				rt.Fatalf("op %d resolved binding = (%q, %q, %q), want (%q, %q, %q)",
					i, got.MachineID(), got.ExtensionID(), got.StorageKey(),
					spec.machineID, spec.extensionID, spec.storageKey)
			}
			if got.BoundRun() != want.wantBound {
				rt.Fatalf("op %d bound run = %q, want %q", i, got.BoundRun(), want.wantBound)
			}
			if string(got.Params()) != want.wantParams {
				rt.Fatalf("op %d params = %s, want %s", i, got.Params(), want.wantParams)
			}
		}
	})
}

// TestRapidNodeCallbackRouteRejectsMissingCall checks the nil context/executor guard.
func TestRapidNodeCallbackRouteRejectsMissingCall(t *testing.T) {
	router := nodecallback.NewRouter(nil, func() time.Time { return time.Unix(0, 0) })
	method := nodecallback.LegacyKBMethods()[0]
	now := time.Now().UTC()
	binding := nodecallback.NewBinding("box-1", "ext", "slot", now.Add(-time.Hour), 1, true).
		WithEnabled(true).
		WithRunsOnMachine(true).
		WithProcessRun("run").
		WithLease(now.Add(15*time.Minute)).
		WithStorageGrant(true, true).
		WithHubScopeChecker(func(string) bool { return true })
	for _, tc := range []struct {
		ctx  context.Context
		exec func(context.Context, nodecallback.ResolvedCall) (any, error)
	}{
		{nil, func(context.Context, nodecallback.ResolvedCall) (any, error) { return nil, nil }},
		{context.Background(), nil},
		{nil, nil},
	} {
		_, err := router.Route(tc.ctx, binding, method, nil, tc.exec)
		re := rapidNCRPCError(t, err)
		if re.Code != extension.CodePermissionDenied || !strings.Contains(re.Message, "invalid callback invocation") {
			t.Fatalf("Route missing call error = (%q, %q), want permission denied invalid callback invocation", re.Code, re.Message)
		}
	}
}

// TestRapidNodeCallbackMachineBoundRun checks the host-bound run token contract: validity of every
// input, determinism, sensitivity to every field, microsecond truncation and distinctness from
// guest-shaped inputs.
func TestRapidNodeCallbackMachineBoundRun(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 123456789, time.UTC)
	rapid.Check(t, func(rt *rapid.T) {
		machine := rapid.SampledFrom([]string{"", "box-1", "host", strings.Repeat("m", 64)}).Draw(rt, "machine")
		slot := rapid.SampledFrom([]string{"", "slot-1", "slot/2"}).Draw(rt, "slot")
		installedKind := rapid.SampledFrom([]string{"zero", "valid", "submicro"}).Draw(rt, "installedKind")
		installed := base.Truncate(time.Microsecond)
		switch installedKind {
		case "zero":
			installed = time.Time{}
		case "submicro":
			installed = base.Truncate(time.Microsecond).Add(789 * time.Nanosecond)
		}
		rev := rapid.SampledFrom([]int64{-1, 0, 1, 42}).Draw(rt, "revision")
		run := rapid.SampledFrom([]string{"", "proc-run", "run-2"}).Draw(rt, "run")

		token, err := nodecallback.MachineBoundRun(machine, slot, installed, rev, run)
		valid := machine != "" && slot != "" && !installed.IsZero() && rev > 0 && run != ""
		if valid {
			if err != nil || !strings.HasPrefix(token, "node:") || len(token) != len("node:")+40 {
				rt.Fatalf("MachineBoundRun(valid) = (%q, %v), want node: plus 40 hex chars", token, err)
			}
			if again, err2 := nodecallback.MachineBoundRun(machine, slot, installed, rev, run); err2 != nil || again != token {
				rt.Fatalf("MachineBoundRun not deterministic: %q vs %q (%v)", again, token, err2)
			}
			// Equivalent time in another location and with more sub-microsecond excess gives the same token.
			excess := time.Duration(999-installed.Nanosecond()%1000) * time.Nanosecond
			zoned := installed.In(time.FixedZone("test", 7*3600)).Add(excess)
			if same, err3 := nodecallback.MachineBoundRun(machine, slot, zoned, rev, run); err3 != nil || same != token {
				rt.Fatalf("MachineBoundRun(%v) = (%q, %v), want the truncated-zone invariant token %q", zoned, same, err3, token)
			}
			// Flipping any input changes the token.
			for name, other := range map[string]struct {
				m, s, r string
				t       time.Time
				rev     int64
			}{
				"machine":  {"box-1x", slot, run, installed, rev},
				"slot":     {machine, slot + "x", run, installed, rev},
				"run":      {machine, slot, run + "x", installed, rev},
				"time":     {machine, slot, run, installed.Add(time.Microsecond), rev},
				"revision": {machine, slot, run, installed, rev + 1},
			} {
				if other.m == machine && other.s == slot && other.r == run && other.t.Equal(installed) && other.rev == rev {
					continue
				}
				if changed, _ := nodecallback.MachineBoundRun(other.m, other.s, other.t, other.rev, other.r); changed == token {
					rt.Fatalf("MachineBoundRun did not change when %s changed", name)
				}
			}
		} else if !errors.Is(err, nodecallback.ErrBindingIncomplete) || token != "" {
			rt.Fatalf("MachineBoundRun(invalid) = (%q, %v), want (\"\", ErrBindingIncomplete)", token, err)
		}
		if !rapidNCValidExt("ext") {
			rt.Fatal("reference extension validator disagrees with \"ext\"")
		}
	})
}

// TestRapidNodeCallbackDenialBranches covers lease, storage scope and host-run binding denials
// with valid policy and lifecycle fields.
func TestRapidNodeCallbackDenialBranches(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	method := nodecallback.OptInStorageMethods()[0]
	installed := base.Add(-time.Hour).UTC().Truncate(time.Microsecond)
	for _, tc := range []string{"noLease", "noRuntime", "noGrant", "emptyProcessRun", "emptyStorageKey", "zeroInstalled", "nonPositiveRevision"} {
		rapid.Check(t, func(rt *rapid.T) {
			machine := rapid.SampledFrom([]string{"box-1", "box-2"}).Draw(rt, "machine")
			ext := rapid.SampledFrom([]string{"ext", "ext-2"}).Draw(rt, "extensionID")
			slot := rapid.SampledFrom([]string{"slot-1", "slot-2"}).Draw(rt, "storageKey")
			rev := int64(rapid.IntRange(1, 100).Draw(rt, "revision"))
			proc := rapid.SampledFrom([]string{"proc-1", "proc-2"}).Draw(rt, "processRun")
			leaseUntil := base.Add(time.Duration(rapid.IntRange(1, 30).Draw(rt, "leaseMinutes")) * time.Minute)
			inst := installed
			b := nodecallback.NewBinding(machine, ext, slot, inst, rev, true).
				WithEnabled(true).
				WithRunsOnMachine(true).
				WithProcessRun(proc).
				WithLease(leaseUntil).
				WithStorageGrant(true, true)
			want := "host process run binding required"
			switch tc {
			case "noLease":
				b = nodecallback.NewBinding(machine, ext, slot, inst, rev, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun(proc).WithStorageGrant(true, true)
				want = "no active host lease"
			case "noRuntime":
				b = b.WithStorageGrant(false, true)
				want = "requires storage"
			case "noGrant":
				b = b.WithStorageGrant(true, false)
				want = "requires storage"
			case "emptyProcessRun":
				b = b.WithProcessRun("")
			case "emptyStorageKey":
				b = nodecallback.NewBinding(machine, ext, "", inst, rev, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun(proc).WithLease(leaseUntil).WithStorageGrant(true, true)
			case "zeroInstalled":
				b = nodecallback.NewBinding(machine, ext, slot, time.Time{}, rev, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun(proc).WithLease(leaseUntil).WithStorageGrant(true, true)
			case "nonPositiveRevision":
				b = nodecallback.NewBinding(machine, ext, slot, inst, -int64(rapid.IntRange(0, 5).Draw(rt, "negative")), true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun(proc).WithLease(leaseUntil).WithStorageGrant(true, true)
			}
			router := nodecallback.NewRouter(nil, func() time.Time { return base })
			router.SetStorageEnabled(true)
			called := false
			exec := func(context.Context, nodecallback.ResolvedCall) (any, error) {
				called = true
				return nil, nil
			}
			_, err := router.Route(context.Background(), b, method, json.RawMessage(`{}`), exec)
			re := rapidNCRPCError(rt, err)
			if re.Code != extension.CodePermissionDenied || !strings.Contains(re.Message, want) {
				rt.Fatalf("case %s: Route error = (%q, %q), want permission denied containing %q", tc, re.Code, re.Message, want)
			}
			if called {
				rt.Fatalf("case %s ran the executor on a denied callback", tc)
			}
		})
	}
}

// TestRapidNodeCallbackGuardPaths covers guard admission failures, invalid invocation contexts,
// the default invocation ID and successful guarded execution.
func TestRapidNodeCallbackGuardPaths(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	method := nodecallback.LegacyKBMethods()[0]
	policy, ok := nodecallback.LookupNodeSafe(method)
	if !ok {
		t.Fatalf("LookupNodeSafe(%q) missing", method)
	}
	installed := base.Add(-time.Hour).UTC().Truncate(time.Microsecond)
	bindingFor := func(ext string, gen contract.Generation, inv contract.InvocationID) nodecallback.Binding {
		return nodecallback.NewBinding("box-1", ext, "slot-1", installed, 7, true).
			WithEnabled(true).
			WithRunsOnMachine(true).
			WithProcessRun("proc-1").
			WithLease(base.Add(15*time.Minute)).
			WithStorageGrant(true, true).
			WithHubScopeChecker(func(string) bool { return true }).
			WithGuard(gen, inv)
	}

	// Guard admission failures and invalid contexts.
	for _, tc := range []string{"guardDisabled", "staleGeneration", "permissionDenied", "inactiveExtension", "zeroGeneration", "invalidExtension", "invalidInvocation"} {
		rapid.Check(t, func(rt *rapid.T) {
			inv := contract.InvocationID("inv-" + rapid.SampledFrom([]string{"a", "b"}).Draw(rt, "inv"))
			ext := "ext"
			gen := contract.Generation(1)
			guard := hostmodule.NewGuard(nil)
			want := "invalid host module context"
			switch tc {
			case "guardDisabled":
				want = hostmodule.ErrDisabled.Error()
			case "staleGeneration":
				guard.SetEnabled(true)
				g, err := guard.Enable("ext", policy.Permission())
				if err != nil {
					rt.Fatalf("guard.Enable error = %v", err)
				}
				gen = g + 1
				want = hostmodule.ErrStaleGeneration.Error()
			case "permissionDenied":
				guard.SetEnabled(true)
				g, err := guard.Enable("ext", contract.Permission("other.perm"))
				if err != nil {
					rt.Fatalf("guard.Enable error = %v", err)
				}
				gen = g
				want = hostmodule.ErrPermissionDenied.Error()
			case "inactiveExtension":
				guard.SetEnabled(true)
				g, err := guard.Enable("ext", policy.Permission())
				if err != nil {
					rt.Fatalf("guard.Enable error = %v", err)
				}
				gen = g
				ext = "ext-2"
				want = hostmodule.ErrDisabled.Error()
			case "zeroGeneration":
				guard.SetEnabled(true)
				if _, err := guard.Enable("ext", policy.Permission()); err != nil {
					rt.Fatalf("guard.Enable error = %v", err)
				}
				gen = 0
			case "invalidExtension":
				guard.SetEnabled(true)
				if _, err := guard.Enable("ext", policy.Permission()); err != nil {
					rt.Fatalf("guard.Enable error = %v", err)
				}
				ext = "Bad Ext"
				gen = 1
			case "invalidInvocation":
				guard.SetEnabled(true)
				if _, err := guard.Enable("ext", policy.Permission()); err != nil {
					rt.Fatalf("guard.Enable error = %v", err)
				}
				gen = 1
				inv = "bad id"
			}
			router := nodecallback.NewRouter(guard, func() time.Time { return base })
			called := false
			exec := func(context.Context, nodecallback.ResolvedCall) (any, error) {
				called = true
				return "ok", nil
			}
			_, err := router.Route(context.Background(), bindingFor(ext, gen, inv), method, nil, exec)
			re := rapidNCRPCError(rt, err)
			if re.Code != extension.CodePermissionDenied || !strings.Contains(re.Message, want) {
				rt.Fatalf("case %s: Route error = (%q, %q), want permission denied containing %q", tc, re.Code, re.Message, want)
			}
			if called {
				rt.Fatalf("case %s ran the executor", tc)
			}
		})
	}

	// Successful guarded execution, including the default invocation ID and executor errors.
	rapid.Check(t, func(rt *rapid.T) {
		guard := hostmodule.NewGuard(nil)
		guard.SetEnabled(true)
		gen, err := guard.Enable("ext", policy.Permission())
		if err != nil {
			rt.Fatalf("guard.Enable error = %v", err)
		}
		inv := contract.InvocationID(rapid.SampledFrom([]string{"", "inv-1", "inv.abc:2"}).Draw(rt, "invocationID"))
		execErr := rapid.Bool().Draw(rt, "execErr")
		router := nodecallback.NewRouter(guard, func() time.Time { return base })
		invocationID := inv
		if invocationID != "" {
			invocationID = contract.InvocationID(fmt.Sprintf("%s-%d", invocationID, rapid.IntRange(0, 9).Draw(rt, "suffix")))
		}
		called := false
		exec := func(_ context.Context, call nodecallback.ResolvedCall) (any, error) {
			called = true
			if call.Method() != method {
				return nil, context.Canceled
			}
			if execErr {
				return nil, rapidNCErrExec
			}
			return "guarded-ok", nil
		}
		out, err := router.Route(context.Background(), bindingFor("ext", gen, invocationID), method, nil, exec)
		if !called {
			rt.Fatal("guarded callback did not run its executor")
		}
		if execErr {
			if !errors.Is(err, rapidNCErrExec) || out != nil {
				rt.Fatalf("guarded executor error = (%v, %v), want (nil, executor error)", out, err)
			}
		} else if err != nil || out != "guarded-ok" {
			rt.Fatalf("guarded Route = (%v, %v), want (guarded-ok, nil)", out, err)
		}
	})
}

// TestRapidNodeCallbackAdmissionOrderAndSuccess covers each denial in admission order and the
// guard-free success paths (including the nil-clock default) with resolved call verification.
func TestRapidNodeCallbackAdmissionOrderAndSuccess(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	kb := nodecallback.LegacyKBMethods()[0]
	kbPolicy, ok := nodecallback.LookupNodeSafe(kb)
	if !ok {
		t.Fatalf("LookupNodeSafe(%q) missing", kb)
	}
	installed := base.Add(-time.Hour).UTC().Truncate(time.Microsecond)
	baseBinding := func(rt *rapid.T) nodecallback.Binding {
		machine := rapid.SampledFrom([]string{"box-1", "box-2"}).Draw(rt, "machine")
		ext := rapid.SampledFrom([]string{"ext", "ext-2"}).Draw(rt, "extensionID")
		proc := rapid.SampledFrom([]string{"proc-1", "proc-2"}).Draw(rt, "processRun")
		rev := int64(rapid.IntRange(1, 50).Draw(rt, "revision"))
		return nodecallback.NewBinding(machine, ext, "slot-1", installed, rev, true).
			WithEnabled(true).
			WithRunsOnMachine(true).
			WithProcessRun(proc).
			WithLease(base.Add(15*time.Minute)).
			WithStorageGrant(true, true).
			WithHubScopeChecker(func(string) bool { return true })
	}
	for _, tc := range []string{"unknownMethod", "noMachine", "noExtensionID", "disabled", "revisionInactive", "notRunsOnMachine", "leaseExpired", "leasePast", "scopeNil", "scopeDeny"} {
		rapid.Check(t, func(rt *rapid.T) {
			method := kb
			b := baseBinding(rt)
			wantCode := extension.CodePermissionDenied
			want := ""
			switch tc {
			case "unknownMethod":
				method = "unknown." + rapid.SampledFrom([]string{"a", "b"}).Draw(rt, "method")
				wantCode = extension.CodeUnknownMethod
				want = "unknown method " + method
			case "noMachine":
				b = nodecallback.NewBinding("", string(contract.ModuleExtensionID("ext")), "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(base.Add(15*time.Minute)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				want = "not from a computer of this hub"
			case "noExtensionID":
				b = nodecallback.NewBinding("box-1", "", "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(base.Add(15*time.Minute)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				want = "no such extension program"
			case "disabled":
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, true).
					WithEnabled(false).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(base.Add(15*time.Minute)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				want = "no such extension program"
			case "revisionInactive":
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, false).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(base.Add(15*time.Minute)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				want = "no such extension program"
			case "notRunsOnMachine":
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(false).WithProcessRun("proc-1").WithLease(base.Add(15*time.Minute)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				want = "the extension is not switched on for this computer"
			case "leaseExpired":
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLeaseExpired().WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				want = "lease expired"
			case "leasePast":
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(base.Add(-time.Hour)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				want = "lease expired"
			case "scopeNil":
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(base.Add(15*time.Minute)).WithStorageGrant(true, true)
				want = "requires " + kbPolicy.Scope()
			case "scopeDeny":
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(base.Add(15*time.Minute)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return false })
				want = "requires " + kbPolicy.Scope()
			}
			router := nodecallback.NewRouter(nil, func() time.Time { return base })
			called := false
			exec := func(context.Context, nodecallback.ResolvedCall) (any, error) { called = true; return nil, nil }
			_, err := router.Route(context.Background(), b, method, nil, exec)
			re := rapidNCRPCError(rt, err)
			if re.Code != wantCode || !strings.Contains(re.Message, want) {
				rt.Fatalf("case %s: error = (%q, %q), want (%q, containing %q)", tc, re.Code, re.Message, wantCode, want)
			}
			if tc == "scopeNil" || tc == "scopeDeny" {
				data, _ := json.Marshal(map[string]string{"scope": kbPolicy.Scope()})
				if string(re.Data) != string(data) {
					rt.Fatalf("case %s: data = %s, want %s", tc, re.Data, data)
				}
			}
			if called {
				rt.Fatalf("case %s ran the executor", tc)
			}
		})
	}

	for _, tc := range []string{"kbSuccessNoGuard", "storageSuccessNoGuard", "nilClock"} {
		rapid.Check(t, func(rt *rapid.T) {
			method := kb
			b := baseBinding(rt)
			router := nodecallback.NewRouter(nil, func() time.Time { return base })
			if tc == "storageSuccessNoGuard" {
				method = nodecallback.OptInStorageMethods()[rapid.IntRange(0, len(nodecallback.OptInStorageMethods())-1).Draw(rt, "storageMethod")]
				router.SetStorageEnabled(true)
			}
			if tc == "nilClock" {
				b = nodecallback.NewBinding("box-1", "ext", "slot-1", installed, 1, true).
					WithEnabled(true).WithRunsOnMachine(true).WithProcessRun("proc-1").WithLease(time.Now().Add(time.Hour)).WithStorageGrant(true, true).WithHubScopeChecker(func(string) bool { return true })
				router = nodecallback.NewRouter(nil, nil)
			}
			params := json.RawMessage(rapid.SampledFrom([]string{"", "{}", `{"k":1}`}).Draw(rt, "params"))
			var got nodecallback.ResolvedCall
			called := false
			exec := func(_ context.Context, call nodecallback.ResolvedCall) (any, error) {
				called = true
				got = call
				return "ok", nil
			}
			out, err := router.Route(context.Background(), b, method, params, exec)
			if err != nil || out != "ok" || !called {
				rt.Fatalf("case %s: Route = (%v, %v), called=%v", tc, out, err, called)
			}
			if got.Method() != method {
				rt.Fatalf("case %s: method = %q, want %q", tc, got.Method(), method)
			}
			wantParams := string(params)
			if len(params) == 0 {
				wantParams = "{}"
			}
			if string(got.Params()) != wantParams {
				rt.Fatalf("case %s: params = %s, want %s", tc, got.Params(), wantParams)
			}
		})
	}
}
