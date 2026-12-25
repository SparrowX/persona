package assistantwire

import (
	"strings"
	"testing"
)

// BenchmarkCutOff: CutOff on an agent's ordinary last words, as the manager asks it of every session of a list round.
func BenchmarkCutOff(b *testing.B) {
	text := strings.Repeat("the last words of the turn ", 8)
	b.ReportAllocs()
	for b.Loop() {
		if CutOff(text) {
			b.Fatal("ordinary words read as a cut-off turn")
		}
	}
}
