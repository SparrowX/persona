//go:build !node_shard || node_agy

package node

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
)

const agyScreenQuota = "Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 90h39m31s."

func agyErrorScreen(conversation string, index int, warning ...string) string {
	if len(warning) == 0 {
		warning = []string{"⚠ " + agyScreenQuota}
	}
	rows := []string{"● The report is in place.", "", "> what is next?", ""}
	rows = append(rows, warning...)
	rows = append(rows, "Error ID: "+conversation+"-"+strconv.Itoa(index), "",
		"╭──────────────────────────╮", "│ >                        │", "╰──────────────────────────╯", "  gemini · ~/work")
	return strings.Join(rows, "\n")
}

func agySilentTurn(inputAt time.Time) agyTurnEvidence {
	created := inputAt.UTC().Format(time.RFC3339Nano)
	zero, one, two := 0, 1, 2
	return agytranscript.SummarizeTurn([]agyStep{
		*newAgyStep().SetIndex(&zero).SetSeq(1).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("hello").SetCreatedAt(created),
		*newAgyStep().SetIndex(&one).SetSeq(2).SetType("PLANNER_RESPONSE").SetStatus("DONE").SetContent("Hi.").SetCreatedAt(created),
		*newAgyStep().SetIndex(&two).SetSeq(3).SetType("USER_INPUT").SetSource("USER_EXPLICIT").SetContent("what is next?").SetCreatedAt(created),
	})
}

func agyAPIErrorItems(items []proto.Item) int {
	count := 0
	for _, it := range items {
		if it.Role == "assistant" && strings.HasPrefix(it.Text, "API Error: ") {
			count++
		}
	}
	return count
}

// Pure screen-error eligibility, retry, retention-version, gap, rewind, and
// PaneFiles tests live in server/internal/node/agentexec/agy/screenerror_test.go.
// Keep the Node.agyRead snapshot/merge integration test here.

// The history shows the error at the index the export skipped, with one item ID on every read; a step the transcript
// writes there later wins, and a later turn keeps the error between its inputs.
func TestAgyReadShowsScreenError(t *testing.T) {
	dir := t.TempDir()
	const at = "2026-12-09T05:49:22Z"
	body := agyParseLine(0, "USER_INPUT", "DONE", at, "hello") + agyParseLine(1, "PLANNER_RESPONSE", "DONE", at, "Hi.") +
		agyParseLine(2, "USER_INPUT", "DONE", at, "what is next?")
	file := writeAgyTranscript(t, dir, agyTestID, agyTranscriptPath, body)
	n := &Node{}
	before := agyReadNow(t, n, dir)
	if before.Seq() != 3 || agyAPIErrorItems(before.Items()) != 0 {
		t.Fatalf("before: seq %d, %d error items", before.Seq(), agyAPIErrorItems(before.Items()))
	}

	inputAt, _ := time.Parse(time.RFC3339, at)
	if !agy.ReadScreenError("wJ:p1", agyTestID, proto.StatusIdle, agySilentTurn(inputAt), true, inputAt.Add(time.Minute),
		&n.agyScreenErrs, func() bool { return true },
		func(context.Context, string, int) (string, error) { return agyErrorScreen(agyTestID, 3), nil }, nil) {
		t.Fatal("the screen error was not kept")
	}
	first, second := agyReadNow(t, n, dir), agyReadNow(t, n, dir)
	item := first.Items()[len(first.Items())-1]
	if first.Seq() != 4 || item.Seq != 4 || item.Role != "assistant" || item.Kind != proto.KindText ||
		item.Text != "API Error: "+agyScreenQuota || !item.TS.Equal(inputAt) {
		t.Fatalf("after: seq %d, last item %+v", first.Seq(), item)
	}
	if again := second.Items()[len(second.Items())-1]; again.ID != item.ID || first.Token() != second.Token() {
		t.Fatalf("the error item changed between reads: %q %q, tokens %q %q", item.ID, again.ID, first.Token(), second.Token())
	}
	if first.Token() != before.Token() {
		t.Fatalf("the error rewrote the history: %q -> %q", before.Token(), first.Token())
	}

	// agy goes on at the index after the one it skipped: the error stays in its turn
	agyTestAppend(t, file, agyParseLine(4, "USER_INPUT", "DONE", at, "try again"))
	later := agyReadNow(t, n, dir)
	var seqs []int
	for _, it := range later.Items() {
		seqs = append(seqs, it.Seq)
	}
	if later.Seq() != 5 || agyAPIErrorItems(later.Items()) != 1 || later.Items()[len(later.Items())-2].ID != item.ID {
		t.Fatalf("later: seq %d, item seqs %v", later.Seq(), seqs)
	}

	// a step the transcript holds at the error's index wins over it
	if err := os.WriteFile(file, []byte(body+agyParseLine(3, "PLANNER_RESPONSE", "DONE", at, "Done.")), 0o600); err != nil {
		t.Fatal(err)
	}
	n.agyForgetSnapshot(filepath.Join(dir, agyTestID))
	if real := agyReadNow(t, n, dir); agyAPIErrorItems(real.Items()) != 0 || real.Seq() != 4 {
		t.Fatalf("a real step at the error's index: seq %d, %d error items", real.Seq(), agyAPIErrorItems(real.Items()))
	}
}
