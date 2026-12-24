package sessionusage

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
)

func BenchmarkSessionUsageFile(b *testing.B) {
	for _, mode := range []string{"unchanged", "append"} {
		b.Run(mode, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "session.jsonl")
			data := strings.Repeat(strings.Repeat(" ", 1023)+"\n", 1024) + usageReply("a", "model", `{"input_tokens":1}`) + "\n"
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				b.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0600)
			if err != nil {
				b.Fatal(err)
			}
			defer f.Close()
			var entry File
			read := func() {
				if rows, err := entry.Read(b.Context(), path, usageparse.ClaudeParser); err != nil || len(rows) != 1 {
					b.Fatalf("rows %v, err %v", rows, err)
				}
			}
			read()
			b.ReportAllocs()
			for b.Loop() {
				if mode == "append" {
					if _, err := f.WriteString("{}\n"); err != nil {
						b.Fatal(err)
					}
				}
				read()
			}
		})
	}
}
