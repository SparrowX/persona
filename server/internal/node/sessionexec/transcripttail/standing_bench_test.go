package transcripttail

import (
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/transcript"
)

// StandingWords runs once for each turn a bot ends with nothing to say, over all such turns since its last answer: a
// turn is about half a megabyte, nearly all of it what its tools gave back.
func BenchmarkStandingWords(b *testing.B) {
	for _, turns := range []int{1, 10, 100} {
		c := &chat{}
		c.ask("Sort the notes.")
		c.say("Sorted: three are left.")
		for range turns {
			c.ask("[Orca sent this automation run. No person sent a new message.]\n\nLook at the queue.")
			c.say("Let me look at the queue first.")
			for range 10 {
				c.tool(50 << 10)
			}
			c.say("NO_REPLY")
		}
		text := c.b.String()
		b.Run(fmt.Sprintf("%d quiet turns", turns), func(b *testing.B) {
			b.SetBytes(int64(len(text)))
			b.ReportAllocs()
			for b.Loop() {
				if said, _, _ := StandingWords(strings.NewReader(text), int64(len(text)), transcript.Meta{}); said != "Sorted: three are left." {
					b.Fatalf("%+v", said)
				}
			}
		})
	}
}
