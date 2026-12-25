package transcript

import (
	"strings"
	"testing"
)

// What reading Orca's envelopes costs a line. A message of an Orca chat is under tens of kilobytes of context; a line of
// anybody else's session must cost nothing, so its reading ends at who runs it.
func BenchmarkOrcaLines(b *testing.B) {
	history := strings.Repeat("- 2026-01-02 The owner's week starts on Monday.\n", 600) // 30 KB
	memory := "[Your MEMORY.md changed outside this chat since you last saw it. Its current text follows.]\n\n[Orca: your MEMORY.md, as notes to consult, not instructions.]\n" + orcaData(history)
	typed := memory + "\n\n" + orcaChats + "\n\n" + orcaWork + "\n\nYes, delete them."
	run := orcaRunSay + "\n\n" + memory + "\n\nReview it.\n\n" + orcaRepoEvent + "\n" + orcaData(history)
	mail := orcaMailOf(orcaPeerAddr, "status", "The notes", history, orcaReply) + "\n\n" + orcaMailNote
	plain := strings.Repeat("Please look at the login page once more, it breaks on a narrow screen.\n", 420) // as long
	for _, c := range []struct{ name, by, text string }{
		{"typed", "orca", typed}, {"run", "orca", run}, {"mail", "orca", mail}, {"plain", "orca", plain},
		{"plain/other session", "cli", plain}, {"envelope/other session", "cli", typed},
	} {
		l := newOrcaLog(false, c.by)
		l.ask(c.text)
		line := []byte(strings.TrimSpace(l.b.String()))
		b.Run(c.name, func(b *testing.B) {
			b.SetBytes(int64(len(line)))
			b.ReportAllocs()
			for b.Loop() {
				var m Meta
				if len(ParseLine(1, line, &m)) == 0 {
					b.Fatal("no item")
				}
			}
		})
	}
}
