package nodekit

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// A child of the shell that keeps the output open does not hide the version the shell printed.
func TestClaudeProbeResultReadsPastAChildHoldingTheOutput(t *testing.T) {
	missing := func([]string, bool) string { t.Error("asked whether claude is missing"); return "" }
	if v, gone := ClaudeProbeResult([]byte("2.1.322 (Claude Code)\n"), exec.ErrWaitDelay, false, missing); v != "2.1.322" || gone {
		t.Errorf("(%q, %v), want 2.1.322 and not missing", v, gone)
	}
}

func TestClearContentTaintExact(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"exact true", `{"session_id":"s","clear_content_taint":true}`, true},
		{"exact false", `{"session_id":"s","clear_content_taint":false}`, false},
		{"uppercase spoof", `{"session_id":"s","CLEAR_CONTENT_TAINT":true}`, false},
		{"mixed case spoof", `{"session_id":"s","Clear_Content_Taint":true}`, false},
		{"duplicate key spoof", `{"clear_content_taint":true,"CLEAR_CONTENT_TAINT":true}`, false},
		{"duplicate exact key", `{"clear_content_taint":true,"clear_content_taint":true}`, false},
		{"nested does not count", `{"nested":{"clear_content_taint":true}}`, false},
		{"empty", ``, false},
		{"malformed", `{`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ClearContentTaintExact(json.RawMessage(tc.raw)); got != tc.want {
				t.Fatalf("ClearContentTaintExact(%s) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPendingTaintBookReconcileAndBound(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	taint := proto.NewContentTaint(proto.TaintSourceInbox, "inbox:1", "lin-1", 2, true, now)

	// Pre-load pending taint merges onto loaded clean session and requests persist override.
	var b PendingTaintBook
	b.Record("s-taint", taint, false)
	if got := b.Get("s-taint"); !got.Active() || got.Hops != 2 {
		t.Fatalf("Get pending taint = %+v, want active hop 2", got)
	}
	var loadedCT *proto.ContentTaint
	loadedCleared := false
	if changed := b.Reconcile("s-taint", &loadedCT, &loadedCleared); !changed || !loadedCT.Active() || loadedCleared {
		t.Fatalf("Reconcile pending taint = (changed=%v, ct=%+v, cleared=%v)", changed, loadedCT, loadedCleared)
	}

	// Pre-load owner clear overrides loaded tainted session and prevents resurrection.
	b.Record("s-clear", nil, true)
	loadedTainted := taint.Clone()
	loadedCleared = false
	if changed := b.Reconcile("s-clear", &loadedTainted, &loadedCleared); !changed || loadedTainted.Active() || !loadedCleared {
		t.Fatalf("Reconcile pending clear = (changed=%v, ct=%+v, cleared=%v)", changed, loadedTainted, loadedCleared)
	}

	// Map sizes stay bounded under unknown session floods.
	for i := range maxPendingTaintEntries + 100 {
		b.Record(fmt.Sprintf("flood-t-%d", i), taint, false)
		b.Record(fmt.Sprintf("flood-c-%d", i), nil, true)
	}
	if len(b.taints) > maxPendingTaintEntries || len(b.cleared) > maxPendingTaintEntries {
		t.Fatalf("PendingTaintBook exceeded cap: taints=%d cleared=%d cap=%d", len(b.taints), len(b.cleared), maxPendingTaintEntries)
	}
}
