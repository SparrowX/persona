//go:build !node_shard || node_agy

package node

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyPaneRefreshesWhenFullExportArrives(t *testing.T) {
	n, f, home := herdrNode(t)
	t.Setenv("ANTIGRAVITY_CLI_CONFIG_DIR", "")
	seedAgents(t, n, f, agyTestAgent(agyTestPane, home, agyTestID))

	middle := strings.Repeat("écho ", 1400)
	reply := "Start\n" + middle + "\nEnd"
	preview := fmt.Sprintf("Start\n<truncated %d bytes>\nEnd", len(middle)+2)
	thought := strings.Repeat("Reasoning. ", 6000)
	thinking := "Before\n" + thought + "\nAfter"
	thinkingPreview := fmt.Sprintf("Before\n<truncated %d bytes>\nAfter", len(thought)+2)
	const record = `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:00Z","content":%q,"thinking":%q%s}`
	compact := fmt.Sprintf(record, preview, thinkingPreview, `,"truncated_fields":["content","thinking"]`) + "\n"
	file := agyTestFile(t, n.agyDataRoot(), agyTestID, compact)
	past := time.Now().Add(-time.Minute)
	if err := os.Chtimes(file, past, past); err != nil {
		t.Fatal(err)
	}

	initial, page := agyTestItems(t, n, agyTestRow, nil)
	if len(initial) != 2 || initial[1].Text != preview || initial[0].Text != thinkingPreview {
		t.Fatal("the compact export must remain readable before the full export arrives")
	}
	hub := withHub(t, n)
	agyTestCall(t, n, "session.watch", agyTestRow, map[string]any{"since_seq": page["to_seq"]})
	t.Cleanup(func() { n.unwatch(agyTestRow) })

	fullPath := filepath.Join(n.agyDataRoot(), "brain", agyTestID, agyFullTranscriptPath)
	agyTestWrite(t, fullPath, fmt.Sprintf(record, reply, thinking, ""))
	if items, current := agyTestItems(t, n, agyTestRow, nil); len(items) != 2 || items[1].Text != preview || current["history"] != page["history"] {
		t.Fatal("an incomplete full record became visible")
	}
	agyTestAppend(t, fullPath, "\n")
	waitFor(t, "complete text in the watch", func() bool { return len(hub.spans()) > 0 })

	items, refreshed := agyTestItems(t, n, agyTestRow, nil)
	if len(items) != 2 || items[1].Text != reply || items[0].FullSize != len(thinking) ||
		items[0].ID != initial[0].ID || items[1].ID != initial[1].ID {
		t.Fatal("history must restore the full export before applying page limits and keep item IDs")
	}
	if batch := hub.spans()[0]; batch.n != 0 || batch.fromSeq != 1 || batch.toSeq != 1 ||
		batch.history == page["history"] || batch.history != refreshed["history"] {
		t.Fatalf("the watcher did not refresh the same settled reply: %+v", batch)
	}
	full := agyTestCall(t, n, "session.item", agyTestRow, map[string]any{"item_id": initial[0].ID}).(proto.Item)
	if full.Text != thinking {
		t.Fatal("the single-item read must return the complete field")
	}
}
