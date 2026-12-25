package orcahost

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

// A chat of two long exchanges, each of 50 commands and 10 edits with their changes, as one is read while its agent works:
// its newest page when it is opened, and what one finished command brings after that. The runtime answers over its socket
// as Orca does, without Orca's own time (25 to 130 ms for a page on a real one).

func benchJournal() *orcarttest.Journal {
	j := orcarttest.NewJournal("ep-1")
	output := strings.Repeat("ok  \tinternal/parser\t0.4s\n", 40)
	for i := range 2 {
		j.Write(fmt.Sprintf("q%d", i), said("user", "Move the port and run the tests"))
		for k := range 50 {
			id := fmt.Sprintf("c%d-%d", i, k)
			j.Write("tool:"+id, called(id, "shell", `{"command":"bash -lc 'go test ./internal/parser'","cwd":"/w/app"}`, "running"))
			j.Write("tool:"+id, called(id, "shell", `{"command":"bash -lc 'go test ./internal/parser'","cwd":"/w/app"}`, "completed", ended(output, 0)))
			if k%5 == 0 {
				j.Write("tool:e"+id, called("e"+id, "edit_file", `{"file_path":"/w/app/main.go","old_string":"80","new_string":"8080"}`, "completed"))
				j.Write(changeID("e"+id, "/w/app/main.go"), changed("/w/app/main.go", acpDiff))
			}
		}
		j.Write(fmt.Sprintf("a%d", i), said("assistant", "The port is 8080 now."))
	}
	return j
}

func benchBridge(b *testing.B, j *orcarttest.Journal) *Bridge {
	fake := orcarttest.New(b)
	fake.Handle("agentSession.history", func(p orcarttest.Params) any { return j.History(p) })
	return NewBridge(&Runtime{MetaPath: fake.MetaPath}, nil, nil, b.Logf)
}

func BenchmarkNewestPage(b *testing.B) {
	bridge := benchBridge(b, benchJournal())
	b.ReportAllocs()
	for b.Loop() {
		if _, err := bridge.items(b.Context(), pagedID, orcaItemsParams{Turns: 2}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCatchUp(b *testing.B) {
	j := benchJournal()
	j.Write("tool:last", called("last", "shell", `{"command":"make"}`, "running"))
	at := j.Write("more", said("reasoning", "It takes a while."))
	j.Write("tool:last", called("last", "shell", `{"command":"make"}`, "completed", ended("built", 0)))
	bridge := benchBridge(b, j)
	b.ReportAllocs()
	for b.Loop() {
		if _, err := bridge.items(b.Context(), pagedID, orcaItemsParams{AfterSeq: &at}); err != nil {
			b.Fatal(err)
		}
	}
}
