package signals

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// TestScreenSigRepeatSnowballGuard pins the SigRepeat snowball fix: a single first
// error that only mentions a known object must not re-fire the repeat signal
// (the snowball). Repetition (>=2 errors) recovers it, and a single error that
// matches an established contract fingerprint still expands once.
func TestScreenSigRepeatSnowballGuard(t *testing.T) {
	// Bare known object: an anchor exists but no durable fix/contract.
	bare := newState()
	bare.Entries["bare-1"] = &entry.Entry{ID: "bare-1", Facet: entry.Tools, Object: "host-c", Status: entry.Stable}

	single := items(0,
		[2]string{kToolUse, "ssh host-c"},
		[2]string{kToolResult, "ERR connection refused"})
	single[0].Tool = "ssh-host-c"
	if got := signalsOf(screenOf(bare, single, true)); len(got) != 0 {
		t.Fatalf("single weak object error must stay silent, got %v", got)
	}

	// Two consecutive errors on the same known object recover SigRepeat.
	two := items(0,
		[2]string{kToolUse, "ssh host-c"},
		[2]string{kToolResult, "ERR connection refused"},
		[2]string{kToolUse, "ssh host-c retry"},
		[2]string{kToolResult, "ERR connection refused"})
	two[0].Tool = "ssh-host-c"
	two[2].Tool = "ssh-host-c"
	if got := signalsOf(screenOf(bare, two, true)); len(got) != 1 || got[0] != entry.SigRepeat {
		t.Fatalf("two repeated errors should emit SigRepeat, got %v", got)
	}

	// A single error hitting an established contract fingerprint expands once.
	contract := newState()
	contract.Entries["contract-1"] = &entry.Entry{
		ID: "contract-1", Facet: entry.Tools, Object: "host-d",
		Pitfall: "non-login shell drops PATH", Fix: "run through the login shell",
		Status: entry.Stable,
	}
	oneContract := items(0,
		[2]string{kToolUse, "ssh host-d"},
		[2]string{kToolResult, "ERR command not found"})
	oneContract[0].Tool = "ssh-host-d"
	if got := signalsOf(screenOf(contract, oneContract, true)); len(got) != 1 || got[0] != entry.SigRepeat {
		t.Fatalf("single contract-fingerprint error should emit SigRepeat, got %v", got)
	}
}
