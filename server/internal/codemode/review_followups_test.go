package codemode

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// hostCalls counts everything a script made the host do.
type hostCalls struct{ reads, writes, plans atomic.Int64 }

func (h *hostCalls) total() int64 { return h.reads.Load() + h.writes.Load() + h.plans.Load() }

func (h *hostCalls) executor(opts ...Option) *Executor {
	catalog := append(testCatalog(), NewToolSpec("message_send", AccessWrite, "Send a message"))
	base := []Option{
		WithWriteHook(WriteHookFunc(func(_ context.Context, req WriteRequest) (WriteResult, error) {
			h.writes.Add(1)
			return WriteExecuted(json.RawMessage(`{"tool":"` + req.Tool() + `"}`)), nil
		})),
		WithPlanHook(PlanHookFunc(func(_ context.Context, req PlanRequest) (PlanResult, error) {
			h.plans.Add(1)
			return PlanPrepared(json.RawMessage(`{"tool":"` + req.Items()[0].Tool() + `"}`)), nil
		})),
	}
	return NewExecutor(CallerFunc(func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
		h.reads.Add(1)
		return json.RawMessage(`{}`), nil
	}), catalog, append(base, opts...)...)
}

func run(t *testing.T, exec *Executor, req Request) Outcome {
	t.Helper()
	out, err := exec.Execute(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestOversizedCallArgumentsNeverReachATool(t *testing.T) {
	values := map[string]string{
		"array":  `Array.from({length: 2001}, (_, i) => i)`,
		"object": `Object.fromEntries(Array.from({length: 2001}, (_, i) => ["k" + i, i]))`,
		"set":    `new Set(Array.from({length: 2001}, (_, i) => i))`,
		"map":    `new Map(Array.from({length: 2001}, (_, i) => [i, i]))`,
	}
	calls := map[string]string{
		"direct":       `return tools.kb_search(%s);`,
		"call":         `return tools.call("kb_search", %s);`,
		"async":        `return await tools.async.kb_search(%s);`,
		"parallel":     `return tools.parallel([{tool: "kb_search", args: %s}]);`,
		"requestWrite": `return await requestWrite("task_update", %s, "x");`,
		"plan":         `plan.add("task_update", %s, "x"); return await plan.prepare("x");`,
	}
	for callName, call := range calls {
		for valueName, value := range values {
			for shape, arg := range map[string]string{"top": value, "nested": `{ids: ` + value + `}`} {
				t.Run(callName+"/"+valueName+"/"+shape, func(t *testing.T) {
					var host hostCalls
					out := run(t, host.executor(), NewRequest(fmt.Sprintf(call, arg)))
					if host.total() != 0 {
						t.Fatalf("host was called with altered arguments: reads=%d writes=%d plans=%d",
							host.reads.Load(), host.writes.Load(), host.plans.Load())
					}
					if out.OK() || !strings.Contains(out.Error(), "2001") || !strings.Contains(out.Error(), "2000") {
						t.Fatalf("want an error naming the size and the limit, got %s", out.JSON())
					}
				})
			}
		}
	}

	var host hostCalls
	if out := run(t, host.executor(), NewRequest(`return tools.kb_search({ids: Array.from({length: 2000}, (_, i) => i)});`)); !out.OK() || host.reads.Load() != 1 {
		t.Fatalf("arguments at the limit must still pass: %s", out.JSON())
	}
}

func TestPlanTargetsAreSeparateFromSingleWrites(t *testing.T) {
	targets := []Option{WithWriteTargets("message_send", "task_update"), WithPlanTargets("task_update")}

	for name, code := range map[string]string{
		"static":  `tools.kb_search({}); plan.add("message_send", {}, "x"); return await plan.prepare("x");`,
		"runtime": `const name = "message_send"; plan.add(name, {}, "x"); return await plan.prepare("x");`,
	} {
		t.Run(name, func(t *testing.T) {
			var host hostCalls
			out := run(t, host.executor(targets...), NewRequest(code))
			if out.OK() || host.total() != 0 || !strings.Contains(out.Error(), "message_send") ||
				!strings.Contains(out.Error(), "requestWrite") || !strings.Contains(out.Error(), "task_update") {
				t.Fatalf("plan.add must refuse at once and name the way out: host=%d %s", host.total(), out.JSON())
			}
		})
	}

	var host hostCalls
	if out := run(t, host.executor(targets...), NewRequest(`return await requestWrite("message_send", {}, "x");`)); !out.OK() || host.writes.Load() != 1 {
		t.Fatalf("the single write must keep working: %s", out.JSON())
	}
	if out := run(t, host.executor(targets...), NewRequest(`plan.add("task_update", {}, "x"); return await plan.prepare("x");`)); !out.OK() || host.plans.Load() != 1 {
		t.Fatalf("a supported plan must keep working: %s", out.JSON())
	}
}

func TestWriteTargetsAlwaysAnswers(t *testing.T) {
	type answer struct {
		RequestWrite []string `json:"request_write"`
		PlanAdd      []string `json:"plan_add"`
		Note         string   `json:"note"`
	}
	ask := func(t *testing.T, exec *Executor) answer {
		t.Helper()
		out := run(t, exec, NewRequest(`return tools.writeTargets();`))
		var env struct {
			Result answer `json:"result"`
		}
		if err := json.Unmarshal(out.JSON(), &env); err != nil || !out.OK() {
			t.Fatalf("writeTargets failed: %s err=%v", out.JSON(), err)
		}
		return env.Result
	}
	var host hostCalls

	known := ask(t, host.executor(WithWriteTargets("task_update", "message_send"), WithPlanTargets("task_update")))
	if !slices.Equal(known.RequestWrite, []string{"message_send", "task_update"}) || !slices.Equal(known.PlanAdd, []string{"task_update"}) || known.Note != "" {
		t.Fatalf("announced targets = %+v", known)
	}
	// A manager without either list: null says unknown, an empty list would say "none".
	if got := ask(t, host.executor()); got.RequestWrite != nil || got.PlanAdd != nil || !strings.Contains(got.Note, "unknown") {
		t.Fatalf("unannounced targets = %+v", got)
	}
	// A manager that announces single writes only.
	if got := ask(t, host.executor(WithWriteTargets("task_update"))); !slices.Equal(got.RequestWrite, []string{"task_update"}) || got.PlanAdd != nil || !strings.Contains(got.Note, "unknown") {
		t.Fatalf("partly announced targets = %+v", got)
	}
	// A read-only session knows the answer: none.
	if got := ask(t, NewExecutor(nil, testCatalog())); got.RequestWrite == nil || got.PlanAdd == nil || len(got.RequestWrite)+len(got.PlanAdd) != 0 || !strings.Contains(got.Note, "not enabled") {
		t.Fatalf("read-only targets = %+v", got)
	}
}

func TestTruncatedCountsMatchAtEveryDepth(t *testing.T) {
	const big = `const list = Array.from({length: 2365}, (_, i) => i);
		const byID = Object.fromEntries(list.map(i => ["k" + String(i).padStart(4, "0"), i]));`
	for name, code := range map[string]string{
		"top object":     big + `return byID;`,
		"nested array":   big + `return {rows: list};`,
		"nested object":  big + `return {rows: byID};`,
		"deep array":     big + `return {a: {b: {c: {rows: list}}}};`,
		"past the depth": big + `return {a: {b: {c: {d: {rows: list}}}}};`,
		"inside array":   big + `return {all: [{rows: list}, {rows: 1}]};`,
		"dropped keys":   big + `const out = {a: {rows: list}}; for (let i = 0; i < 400; i++) out["z" + i] = "v".repeat(100); return out;`,
	} {
		t.Run(name, func(t *testing.T) {
			var host hostCalls
			out := run(t, host.executor(), NewRequest(code))
			var env struct {
				Result any `json:"result"`
			}
			if err := json.Unmarshal(out.JSON(), &env); err != nil || !out.OK() || !out.Truncated() {
				t.Fatalf("want a truncated result: %s err=%v", out.JSON(), err)
			}
			found := 0
			var walk func(any)
			walk = func(v any) {
				switch x := v.(type) {
				case []any:
					for _, child := range x {
						walk(child)
					}
				case map[string]any:
					if x["_truncated"] == true {
						found++
						items, _ := x["items"].([]any)
						object, _ := x["object"].(map[string]any)
						if x["total"] != float64(2365) || x["returned"] != float64(len(items)+len(object)) {
							t.Errorf("total=%v returned=%v, payload holds %d", x["total"], x["returned"], len(items)+len(object))
						}
					}
					for _, child := range x {
						walk(child)
					}
				}
			}
			walk(env.Result)
			if found != 1 {
				t.Fatalf("want one truncation marker in the output, found %d: %.400s", found, out.JSON())
			}
		})
	}
}

func TestTrimLeavesLookalikeDataAlone(t *testing.T) {
	in := map[string]any{"_truncated": true, "items": []any{"a", "b"}}
	out := trimValue(in, 10, 1, 0).(map[string]any)
	if _, added := out["returned"]; added {
		t.Fatalf("a tool's own field layout gained a count: %v", out)
	}
}

func TestLongUnknownNameIsRefusedQuickly(t *testing.T) {
	catalog := testCatalog()
	for i := range 1000 {
		catalog = append(catalog, NewToolSpec(fmt.Sprintf("synthetic_tool_with_a_rather_long_name_%04d", i), AccessRead, "Synthetic"))
	}
	exec := NewExecutor(nil, catalog)
	start := time.Now()
	out := run(t, exec, NewRequest(`return tools.call("a".repeat(200000), {});`).WithTimeoutMS(2000))
	// The name costs milliseconds now; comparing it with every tool took many seconds.
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("an unknown name held the CPU for %v", elapsed)
	}
	if out.OK() || !strings.Contains(string(out.JSON()), "tools.list()") || len(out.JSON()) > 2048 {
		t.Fatalf("want a short unknown-tool error: %.400s", out.JSON())
	}

	names := []string{"kb_search", "todo_list"}
	for name, want := range map[string]string{
		"todo_lst": "todo_list", "kb_searches": "kb_search", "todo_list_all": "", strings.Repeat("a", 65): "",
	} {
		if got := closestToolName(name, names); got != want {
			t.Errorf("closestToolName(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestPreflightTrimsNamesLikeTheRuntime(t *testing.T) {
	var host hostCalls
	exec := host.executor(WithWriteTargets("task_update"), WithPlanTargets("task_update"))
	if out := run(t, exec, NewRequest(`return await requestWrite(" task_update\n", {}, "x");`)); !out.OK() || host.writes.Load() != 1 {
		t.Fatalf("padded requestWrite name: %s", out.JSON())
	}
	if out := run(t, exec, NewRequest(`plan.add(" task_update ", {}, "x"); return await plan.prepare("x");`)); !out.OK() || host.plans.Load() != 1 {
		t.Fatalf("padded plan.add name: %s", out.JSON())
	}
	before := host.total()
	if out := run(t, exec, NewRequest(`tools.kb_search({}); await requestWrite(" message_send ", {}, "x");`)); out.OK() || host.total() != before {
		t.Fatalf("a padded unsupported name must still stop before any call: %s", out.JSON())
	}
}
