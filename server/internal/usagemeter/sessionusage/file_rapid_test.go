package sessionusage

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
	"pgregory.net/rapid"
)

// Reparse complete lines from byte zero with a fresh parser, independent of
// File.Read's cache identity, append decision, and scanner offset.
func TestSessionUsageFileResume(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	rapid.Check(t, func(rt *rapid.T) {
		var cache File
		var data, pending string
		if err := os.WriteFile(path, nil, 0600); err != nil {
			rt.Fatal(err)
		}
		steps := rapid.IntRange(1, 24).Draw(rt, "steps")
		for step := range steps {
			id := rapid.SampledFrom([]string{"a", "b"}).Draw(rt, "id")
			tokens := rapid.IntRange(1, 9).Draw(rt, "tokens")
			reply := usageReply(id, "model", fmt.Sprintf(`{"input_tokens":%d}`, tokens)) + "\n"
			op := rapid.SampledFrom([]string{"append", "partial", "finish", "rewrite", "replace", "truncate", "middle"}).Draw(rt, "op")
			oldSize := len(data)
			switch op {
			case "append":
				data += pending + reply
				pending = ""
			case "partial":
				cut := rapid.IntRange(1, len(reply)-1).Draw(rt, "cut")
				data += pending + reply[:cut]
				pending = reply[cut:]
			case "finish":
				data += pending
				pending = ""
			case "rewrite", "replace":
				data, pending = reply, ""
			case "truncate":
				data, pending = "", ""
			case "middle":
				pad := strings.Repeat(" ", 256) + "\n"
				data, pending = pad+reply+pad+strings.Repeat("\n", step), ""
			}
			switch op {
			case "append", "partial", "finish":
				appendRecord(t, path, data[oldSize:])
			case "replace":
				if err := os.WriteFile(path+".new", []byte(data), 0600); err != nil {
					rt.Fatal(err)
				}
				if err := os.Rename(path+".new", path); err != nil {
					rt.Fatal(err)
				}
			default:
				if err := os.WriteFile(path, []byte(data), 0600); err != nil {
					rt.Fatal(err)
				}
			}
			stamp := time.Unix(int64(step+1), 0)
			if err := os.Chtimes(path, stamp, stamp); err != nil {
				rt.Fatal(err)
			}
			got, err := cache.Read(t.Context(), path, usageparse.ClaudeParser)
			if err != nil {
				rt.Fatal(err)
			}
			end := strings.LastIndexByte(data, '\n') + 1
			full := File{parser: usageparse.ClaudeParser()}
			for line := range bytes.Lines([]byte(data[:end])) {
				full.line(bytes.TrimSpace(line))
			}
			if cache.off != int64(end) || !slices.Equal(got, full.rows) {
				rt.Fatalf("%s: offset %d want %d, rows %+v want %+v", op, cache.off, end, got, full.rows)
			}
		}
	})
}

// rapid.seed=12939: both sampled ends and the inode survived a rewrite and growth.
func TestSessionUsageRewriteBetweenUnchangedBoundaries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	var cache File
	pad := strings.Repeat(" ", 256) + "\n"
	for i, usage := range []string{`{"input_tokens":1}`, `{"input_tokens":2}`} {
		data := pad + usageReply("a", "model", usage) + "\n" + pad + strings.Repeat("\n", i)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		rows, err := cache.Read(t.Context(), path, usageparse.ClaudeParser)
		if err != nil || len(rows) != 1 || rows[0].Input != int64(i+1) || cache.off != int64(len(data)) {
			t.Fatalf("step %d: offset %d, rows %+v, err %v", i, cache.off, rows, err)
		}
	}
}

type countingParser struct {
	tokenuse.Parser
	lines int
}

func (p *countingParser) Line(line []byte) (tokenuse.Record, bool) {
	p.lines++
	return p.Parser.Line(line)
}

func TestSessionUsageAppendParsesOnlyNewLines(t *testing.T) {
	var cache File
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeUsageLines(t, path, usageReply("a", "model", `{"input_tokens":1}`))
	p := &countingParser{Parser: usageparse.ClaudeParser()}
	builds := 0
	read := func(want int) {
		t.Helper()
		_, err := cache.Read(t.Context(), path, func() tokenuse.Parser {
			builds++
			return p
		})
		if err != nil || builds != 1 || p.lines != want {
			t.Fatalf("parser builds %d, parsed %d lines, want %d, err %v", builds, p.lines, want, err)
		}
	}
	read(1)
	read(1)
	appendRecord(t, path, usageReply("b", "model", `{"input_tokens":2}`))
	read(1)
	appendRecord(t, path, "\n")
	read(2)
}
