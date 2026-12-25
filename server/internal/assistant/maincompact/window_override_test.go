package maincompact

import (
	"fmt"
	"testing"
	"time"
)

func intPtr(v int) *int { return &v }

func TestValidAndGlobalWindow(t *testing.T) {
	for _, valid := range []int{0, MinWindow, DefaultWindow, 600_000, MaxWindow} {
		if !ValidWindow(valid) {
			t.Fatalf("ValidWindow(%d) = false, want true", valid)
		}
	}
	for _, invalid := range []int{-1, 1, MinWindow - 1, MaxWindow + 1} {
		if ValidWindow(invalid) {
			t.Fatalf("ValidWindow(%d) = true, want false", invalid)
		}
	}
	if got := GlobalWindow(nil); got != DefaultWindow {
		t.Fatalf("GlobalWindow(nil) = %d, want %d", got, DefaultWindow)
	}
	if got := GlobalWindow(intPtr(0)); got != 0 {
		t.Fatalf("GlobalWindow(0) = %d, want 0", got)
	}
	if got := GlobalWindow(intPtr(250_000)); got != 250_000 {
		t.Fatalf("GlobalWindow(250k) = %d, want 250000", got)
	}
	if got := GlobalWindow(intPtr(5)); got != DefaultWindow {
		t.Fatalf("GlobalWindow(5) = %d, want %d", got, DefaultWindow)
	}
}

func TestModelKeyCanonicalization(t *testing.T) {
	cases := []struct {
		launcher, model, want string
	}{
		{"gw", "claude-opus-4-6", "gw:claude-opus-4-6"},
		{" gw ", " claude-opus-4-6 ", "gw:claude-opus-4-6"},
		{"gw", "", "gw:"},
		{"", "claude-opus-4-6", ":claude-opus-4-6"},
		{"", "", ""},
		{"   ", "   ", ""},
	}
	for _, tc := range cases {
		if got := ModelKey(tc.launcher, tc.model); got != tc.want {
			t.Fatalf("ModelKey(%q, %q) = %q, want %q", tc.launcher, tc.model, got, tc.want)
		}
	}
}

func TestResolveAndApplyWindow(t *testing.T) {
	cases := []struct {
		name     string
		override *int
		global   int
		tracked  bool
		isMain   bool
		wantSend bool
		wantVal  int
	}{
		{"absent tracked inherits global", nil, 400_000, true, false, true, 400_000},
		{"absent tracked inherits global 0", nil, 0, true, false, true, 0},
		{"absent is_main inherits global", nil, 300_000, false, true, true, 300_000},
		{"absent ordinary sends none", nil, 400_000, false, false, false, 0},
		{"explicit 0 tracked opts out of global", intPtr(0), 400_000, true, false, true, 0},
		{"explicit 0 ordinary sends 0", intPtr(0), 400_000, false, false, true, 0},
		{"explicit cap tracked overrides global", intPtr(600_000), 400_000, true, false, true, 600_000},
		{"explicit cap ordinary sends cap", intPtr(250_000), 400_000, false, false, true, 250_000},
		{"invalid stored override falls back to tracked global", intPtr(42), 400_000, true, false, true, 400_000},
		{"invalid stored override falls back to ordinary none", intPtr(42), 400_000, false, false, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := map[string]any{"main_compact_window": 12345} // caller-supplied value must never survive
			if tc.isMain {
				p["is_main"] = true
			}
			ApplyWindow(p, tc.override, tc.global, tc.tracked)
			got, ok := p["main_compact_window"]
			if ok != tc.wantSend {
				t.Fatalf("present = %v (%v), want %v", ok, got, tc.wantSend)
			}
			if tc.wantSend && got != tc.wantVal {
				t.Fatalf("main_compact_window = %v, want %d", got, tc.wantVal)
			}
		})
	}
}

func TestOverrideBookModelSwitchClearAndEviction(t *testing.T) {
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	book := map[string]ConversationOverrides{}

	// Invalid window rejected.
	if _, _, err := SetOverride(book, "c1", "m1", "gw", "opus", intPtr(99_999), now, "main"); err == nil {
		t.Fatal("expected error for window below MinWindow")
	}
	if _, _, err := SetOverride(book, "c1", "m1", "", "", intPtr(200_000), now, "main"); err == nil {
		t.Fatal("expected error for missing launcher/model key")
	}

	// Set two models plus launcher-default empty model on same conversation.
	var changed bool
	var err error
	book, changed, err = SetOverride(book, "c1", "m1", "gw", "opus", intPtr(200_000), now, "main")
	if err != nil || !changed {
		t.Fatalf("set opus: changed=%v err=%v", changed, err)
	}
	book, changed, err = SetOverride(book, "c1", "m1", "gw", "sonnet", intPtr(600_000), now.Add(time.Second), "main")
	if err != nil || !changed {
		t.Fatalf("set sonnet: changed=%v err=%v", changed, err)
	}
	book, changed, err = SetOverride(book, "c1", "m1", "gw", "", intPtr(0), now.Add(2*time.Second), "main")
	if err != nil || !changed {
		t.Fatalf("set empty model: changed=%v err=%v", changed, err)
	}

	// Switching models preserves each model's override independently.
	if got := LookupOverride(book, "c1", "gw", "opus"); got == nil || *got != 200_000 {
		t.Fatalf("opus override = %v, want 200000", got)
	}
	if got := LookupOverride(book, "c1", "gw", "sonnet"); got == nil || *got != 600_000 {
		t.Fatalf("sonnet override = %v, want 600000", got)
	}
	if got := LookupOverride(book, "c1", "gw", ""); got == nil || *got != 0 {
		t.Fatalf("empty model override = %v, want 0", got)
	}
	if got := LookupOverride(book, "c1", "gw", "haiku"); got != nil {
		t.Fatalf("unset model override = %v, want nil", *got)
	}

	// Clearing one model keeps the others; clearing all removes the conversation entry.
	book, changed, err = SetOverride(book, "c1", "m1", "gw", "opus", nil, now.Add(3*time.Second), "main")
	if err != nil || !changed {
		t.Fatalf("clear opus: changed=%v err=%v", changed, err)
	}
	if got := LookupOverride(book, "c1", "gw", "opus"); got != nil {
		t.Fatalf("cleared opus = %v, want nil", *got)
	}
	if got := LookupOverride(book, "c1", "gw", "sonnet"); got == nil || *got != 600_000 {
		t.Fatalf("sonnet after clearing opus = %v, want 600000", got)
	}
	book, _, _ = SetOverride(book, "c1", "m1", "gw", "sonnet", nil, now.Add(4*time.Second), "main")
	book, _, _ = SetOverride(book, "c1", "m1", "gw", "", nil, now.Add(5*time.Second), "main")
	if _, exists := book["c1"]; exists {
		t.Fatalf("empty conversation entry should be pruned: %+v", book["c1"])
	}

	// Bounded eviction keeps main protected and drops oldest conversations first.
	book, _, _ = SetOverride(book, "main", "m1", "gw", "opus", intPtr(200_000), now, "main")
	for i := range MaxConversationOverrides + 5 {
		id := fmt.Sprintf("conv-%04d", i)
		book, _, err = SetOverride(book, id, "m1", "gw", "opus", intPtr(400_000), now.Add(time.Duration(i+1)*time.Second), "main")
		if err != nil {
			t.Fatalf("set %s: %v", id, err)
		}
	}
	if len(book) != MaxConversationOverrides {
		t.Fatalf("len(book) = %d, want %d", len(book), MaxConversationOverrides)
	}
	if got := LookupOverride(book, "main", "gw", "opus"); got == nil || *got != 200_000 {
		t.Fatalf("protected main entry evicted: %v", got)
	}
	if _, exists := book["conv-0000"]; exists {
		t.Fatal("oldest conversation conv-0000 should have been evicted")
	}
}

func TestInheritOverridesCopiesWithoutClobbering(t *testing.T) {
	now := time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC)
	book := map[string]ConversationOverrides{}
	book, _, _ = SetOverride(book, "old-main", "m1", "gw", "opus", intPtr(600_000), now, "old-main")
	book, _, _ = SetOverride(book, "old-main", "m1", "codex1m", "gpt-5.4", intPtr(0), now, "old-main")
	book, _, _ = SetOverride(book, "new-main", "m1", "gw", "opus", intPtr(200_000), now, "new-main")

	next, changed := InheritOverrides(book, "old-main", "new-main", "m1", now.Add(time.Minute), "new-main")
	if !changed {
		t.Fatal("expected InheritOverrides to copy codex1m override")
	}
	// Existing override on destination is preserved.
	if got := LookupOverride(next, "new-main", "gw", "opus"); got == nil || *got != 200_000 {
		t.Fatalf("new-main opus = %v, want preserved 200000", got)
	}
	// Missing override from source is inherited.
	if got := LookupOverride(next, "new-main", "codex1m", "gpt-5.4"); got == nil || *got != 0 {
		t.Fatalf("new-main codex1m = %v, want inherited 0", got)
	}
	// Source remains unchanged.
	if got := LookupOverride(next, "old-main", "gw", "opus"); got == nil || *got != 600_000 {
		t.Fatalf("old-main opus mutated: %v", got)
	}
}
