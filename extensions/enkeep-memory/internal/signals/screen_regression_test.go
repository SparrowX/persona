package signals

import (
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

// An unknown object with >=2 errors must stay SigRetry and must not be
// upgraded to SigRepeat; an mcp:persona anchor is never a contract.
func TestScreenUnknownObjectRepeatedErrorsStaysRetry(t *testing.T) {
	st := newState()
	// Known tool anchor but no substantive Fix/User/Pinned -> not a contract.
	st.Entries["plain-1"] = &entry.Entry{ID: "plain-1", Facet: entry.Tools, Object: "host-z", Status: entry.Stable}

	rows := items(0,
		[2]string{kToolUse, "run something unknown"},
		[2]string{kToolResult, "ERR first failure"},
		[2]string{kToolUse, "run something unknown again"},
		[2]string{kToolResult, "ERR second failure"},
	)
	for i := range rows {
		rows[i].Tool = "some-unknown-tool"
	}
	got := signalsOf(screenOf(st, rows, true))
	for _, sig := range got {
		if sig == entry.SigRepeat {
			t.Fatalf("unknown-object repeated errors must not emit SigRepeat, got %v", got)
		}
	}
	var hasRetry bool
	for _, sig := range got {
		if sig == entry.SigRetry {
			hasRetry = true
		}
	}
	if !hasRetry {
		t.Fatalf("expected SigRetry for repeated unknown-object failures, got %v", got)
	}
}

// An mcp:persona anchor with a fix is excluded from contracts.
func TestKnownContractObjectsExcludesPersonaMCP(t *testing.T) {
	st := newState()
	st.Entries["p1"] = &entry.Entry{
		ID: "p1", Facet: entry.Tools, Object: "mcp:persona:persona_tool_call",
		Fix: "schema fix", Status: entry.Stable,
	}
	contracts := knownContractObjects(st)
	for _, c := range contracts {
		if containsFold(c, "mcp:persona") || containsFold(c, "persona_tool") {
			t.Fatalf("persona MCP anchor must not be a contract: %v", contracts)
		}
	}
}

func containsFold(s, sub string) bool {
	return len(s) >= len(sub) && indexFoldSimple(s, sub) >= 0
}

func indexFoldSimple(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
