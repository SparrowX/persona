package agy_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

const parseTestID = "11111111-2222-4333-8444-555555555555"

func parseLine(index int, typ, status, created, content string) string {
	return fmt.Sprintf(`{"step_index":%d,"type":%q,"status":%q,"created_at":%q,"content":%q}`+"\n", index, typ, status, created, content)
}

func writeParseTranscript(t *testing.T, dir, rel, content string) string {
	t.Helper()
	path := filepath.Join(dir, "brain", parseTestID, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func appendParseFile(t *testing.T, path, content string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func readExportIncremental(t *testing.T, dir string, last *agytranscript.Parsed, oldRev agytranscript.AgyRevision) (*agytranscript.Parsed, agytranscript.AgyHistory, []byte) {
	t.Helper()
	root, err := agytranscript.Brain(dir, parseTestID)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	info, err := root.Stat(agytranscript.TranscriptPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _, _, err := agytranscript.ReadExport(root, agytranscript.TranscriptPath, info, parseTestID, last, oldRev, time.Now(), true)
	if err != nil {
		t.Fatal(err)
	}
	steps := agytranscript.OwnSteps(parsed.Fold().Steps())
	rev := parsed.Fold().Revision(parsed.Length(), parsed.DigestSum())
	if fullInfo, ferr := root.Lstat(agytranscript.FullTranscriptPath); ferr == nil && fullInfo.Mode().IsRegular() {
		full, _, _, err := agytranscript.ReadExport(root, agytranscript.FullTranscriptPath, fullInfo, parseTestID, nil, *agytranscript.NewAgyRevision(), time.Now(), true)
		if err != nil {
			t.Fatal(err)
		}
		agytranscript.RestoreFullText(steps, full.Fold().Steps(), rev.Steps())
	}
	h := agytranscript.MapHistory(steps, info.ModTime(), nil)
	raw, err := os.ReadFile(filepath.Join(dir, "brain", parseTestID, agytranscript.TranscriptPath))
	if err != nil {
		t.Fatal(err)
	}
	raw = raw[:bytes.LastIndexByte(raw, '\n')+1]
	return parsed, h, raw
}

// Going on from the last parse gives what a whole parse gives, whatever happened to the file in between (#13470): the
// same steps and revision, and the same projected history as a whole parse each time.
func TestAgyParseIncrementalMatchesFull(t *testing.T) {
	dir := t.TempDir()
	file := writeParseTranscript(t, dir, agytranscript.TranscriptPath, "")
	writeRaw := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	user := parseLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "Hello")
	planner := parseLine(1, "PLANNER_RESPONSE", "RUNNING", "2026-01-01T00:00:01Z", "")
	plannerDone := parseLine(1, "PLANNER_RESPONSE", "DONE", "2026-01-01T00:00:01Z", "Working on it")
	tool := parseLine(3, "GENERIC", "DONE", "2026-01-01T00:00:03Z", "output three")
	late := parseLine(2, "GENERIC", "ERROR", "2026-01-01T00:00:02Z", "failed at once")
	rewind := parseLine(1, "PLANNER_RESPONSE", "DONE", "2026-01-01T00:00:09Z", "Another way")
	steps := []struct {
		name   string
		change func()
	}{
		{"first lines", func() { writeRaw(user + planner) }},
		{"an append", func() { appendParseFile(t, file, plannerDone) }},
		{"a partial line", func() { appendParseFile(t, file, tool[:20]) }},
		{"the line completed", func() { appendParseFile(t, file, tool[20:]) }},
		{"a late arrival", func() { appendParseFile(t, file, late) }},
		{"a rewind", func() { appendParseFile(t, file, rewind) }},
		{"nothing new", func() {}},
		{"an earlier line rewritten in place", func() {
			writeRaw(strings.Replace(user+planner+plannerDone+tool+late+rewind, "Hello", "Howdy", 1))
		}},
		{"a truncation", func() { writeRaw(user) }},
		{"a replaced file", func() {
			next := file + ".new"
			if err := os.WriteFile(next, []byte(user+plannerDone), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(next, file); err != nil {
				t.Fatal(err)
			}
		}},
		{"an append after the replacement", func() { appendParseFile(t, file, tool) }},
	}
	var last *agytranscript.Parsed
	var lastRev agytranscript.AgyRevision
	for _, s := range steps {
		s.change()
		var h agytranscript.AgyHistory
		var raw []byte
		last, h, raw = readExportIncremental(t, dir, last, lastRev)
		got := agytranscript.OwnSteps(last.Fold().Steps())
		gotRev := last.Fold().Revision(last.Length(), last.DigestSum())
		lastRev = gotRev
		want, wantRev := agytranscript.ParseSteps(raw, parseTestID)
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotRev, wantRev) {
			t.Fatalf("%s: incremental parse differs from a whole one\n got %+v\nwant %+v", s.name, gotRev, wantRev)
		}
		_, wholeHist, _ := readExportIncremental(t, dir, nil, *agytranscript.NewAgyRevision())
		if !reflect.DeepEqual(h.Items(), wholeHist.Items()) {
			t.Fatalf("%s: history %+v, a whole parse %+v", s.name, h.Items(), wholeHist.Items())
		}
	}
}

// ReadExport does not parse the bytes it parsed before again on an append; a rewrite of them it does.
func TestAgyParseGoesOnFromTheLastFold(t *testing.T) {
	dir := t.TempDir()
	file := writeParseTranscript(t, dir, agytranscript.TranscriptPath, parseLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "Hello"))
	last, _, _ := readExportIncremental(t, dir, nil, *agytranscript.NewAgyRevision())
	// Mark the kept fold: a read that went on from it keeps the mark, one that parsed the file again does not.
	last.Fold().Steps()[0].SetContent("marked")

	appendParseFile(t, file, parseLine(1, "PLANNER_RESPONSE", "DONE", "2026-01-01T00:00:01Z", "Hi"))
	last, h, _ := readExportIncremental(t, dir, last, last.Fold().Revision(last.Length(), last.DigestSum()))
	if len(h.Items()) != 2 || h.Items()[0].Text != "marked" || h.Items()[1].Text != "Hi" {
		t.Fatalf("append: %+v, want the kept fold and the new line only", h.Items())
	}
	raw, _ := os.ReadFile(file)
	if err := os.WriteFile(file, bytes.Replace(raw, []byte("Hello"), []byte("Howdy"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	_, h, _ = readExportIncremental(t, dir, last, last.Fold().Revision(last.Length(), last.DigestSum()))
	if len(h.Items()) != 2 || h.Items()[0].Text != "Howdy" {
		t.Fatalf("rewrite: %+v, want a whole parse", h.Items())
	}
}

// OwnSteps hands out steps of the caller's own (#13470): restoring a truncated reply from the full export
// changes its copy, not the fold the next read goes on from, and the next read replacing a step in place leaves the
// steps an earlier read was given as they were.
func TestAgyParseHandsOutItsOwnSteps(t *testing.T) {
	dir := t.TempDir()
	middle := strings.Repeat("words ", 40)
	reply := "Start\n" + middle + "\nEnd"
	preview := fmt.Sprintf("Start\n<truncated %d bytes>\nEnd", len(middle)+2)
	const record = `{"step_index":1,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:01Z","content":%q%s}` + "\n"
	user := parseLine(0, "USER_INPUT", "DONE", "2026-01-01T00:00:00Z", "Hello")
	file := writeParseTranscript(t, dir, agytranscript.TranscriptPath, user+fmt.Sprintf(record, preview, `,"truncated_fields":["content"]`))
	writeParseTranscript(t, dir, agytranscript.FullTranscriptPath, user+fmt.Sprintf(record, reply, ""))

	last, h, _ := readExportIncremental(t, dir, nil, *agytranscript.NewAgyRevision())
	if len(h.Items()) != 2 || h.Items()[1].Text != reply {
		t.Fatalf("history %+v, want the reply restored from the full export", h.Items())
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := agytranscript.ParseSteps(raw, parseTestID)
	if !reflect.DeepEqual(last.Fold().Steps(), want) {
		t.Fatal("restoring the reply changed the parse kept to go on from")
	}

	// A tool call still running when a later step is logged, then its finished record: the next parse replaces it in
	// place in the fold.
	appendParseFile(t, file, parseLine(2, "GENERIC", "RUNNING", "2026-01-01T00:00:02Z", "")+
		parseLine(3, "PLANNER_RESPONSE", "DONE", "2026-01-01T00:00:03Z", "Meanwhile"))
	last, _, _ = readExportIncremental(t, dir, last, last.Fold().Revision(last.Length(), last.DigestSum()))
	first := agytranscript.OwnSteps(last.Fold().Steps())
	appendParseFile(t, file, parseLine(2, "GENERIC", "DONE", "2026-01-01T00:00:02Z", "finished"))
	last, _, _ = readExportIncremental(t, dir, last, last.Fold().Revision(last.Length(), last.DigestSum()))
	second := agytranscript.OwnSteps(last.Fold().Steps())
	if len(first) != 4 || len(second) != 4 {
		t.Fatalf("parsed %d steps, then %d, want 4", len(first), len(second))
	}
	if first[2].Status() != "RUNNING" || second[2].Status() != "DONE" {
		t.Fatalf("the first parse's steps changed under it: %q, then %q", first[2].Status(), second[2].Status())
	}
}
