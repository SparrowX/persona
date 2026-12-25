package transcript_test

// Migrated from server/internal/node/agyfulltext_test.go (#41307, W13-4E).

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

func TestAgyPaneRestoresMatchingFullToolCalls(t *testing.T) {
	const record = `{"step_index":0,"type":"PLANNER_RESPONSE","status":"DONE","created_at":"2026-01-01T00:00:00Z","tool_calls":[{"name":"write_to_file","args":{"TargetFile":%q,"CodeContent":%q}}]%s}`
	const path = "/example/file.go"
	const content = "line1\nline2\nline3\n"
	const prefix = `"line1\nline2\nli`
	omitted := len(fmt.Sprintf("%q", content)) - len(prefix)
	preview := fmt.Sprintf("%s\n<truncated %d bytes>", prefix, omitted)
	compact := fmt.Sprintf(record, fmt.Sprintf("%q", path), preview, `,"truncated_fields":["tool_calls"]`) + "\n"
	for _, tc := range []struct {
		name, fullPath, fullContent string
		restored                    bool
	}{
		{"matching full call", path, content, true},
		{"mismatched argument", "/example/other.go", content, false},
		{"mismatched prefix", path, "wrong\nline2\nline3\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			migTrWriteFile(t, root, migTrTestID, compact)
			fullPath := filepath.Join(root, "brain", migTrTestID, agytranscript.FullTranscriptPath)
			fullRaw := fmt.Sprintf(record, tc.fullPath, tc.fullContent, "") + "\n"
			if err := os.WriteFile(fullPath, []byte(fullRaw), 0o600); err != nil {
				t.Fatal(err)
			}
			brain, err := agytranscript.Brain(root, migTrTestID)
			if err != nil {
				t.Fatal(err)
			}
			defer brain.Close()
			info, err := brain.Stat(agytranscript.TranscriptPath)
			if err != nil {
				t.Fatal(err)
			}
			fullInfo, err := brain.Lstat(agytranscript.FullTranscriptPath)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			primary, _, _, err := agytranscript.ReadExport(brain, agytranscript.TranscriptPath, info, migTrTestID, nil, agytranscript.AgyRevision{}, now, true)
			if err != nil {
				t.Fatal(err)
			}
			steps := agytranscript.OwnSteps(primary.Fold().Steps())
			rev := primary.Fold().Revision(primary.Length(), primary.DigestSum())
			if slices.ContainsFunc(steps, agytranscript.NeedsFullText) {
				fullParsed, _, _, err := agytranscript.ReadExport(brain, agytranscript.FullTranscriptPath, fullInfo, migTrTestID, nil, agytranscript.AgyRevision{}, now, true)
				if err != nil {
					t.Fatal(err)
				}
				agytranscript.RestoreFullText(steps, fullParsed.Fold().Steps(), rev.Steps())
			}
			history := agytranscript.MapHistory(agytranscript.PrepareInputs(steps, nil, nil), info.ModTime(), nil)
			wantContent := content
			if !tc.restored {
				const head = "line1\nline2\nli"
				wantContent = head + transcript.ApproximateClipNote(len(head)+omitted)
			}
			want := fmt.Sprintf(`{"content":%q,"file_path":%q}`, wantContent, path)
			if len(history.Items()) != 1 || history.Items()[0].Kind != proto.KindToolUse ||
				history.Items()[0].ToolName != "Write" || string(history.Items()[0].ToolInput) != want {
				t.Fatalf("history items = %+v, want one Write with input %s", history.Items(), want)
			}
		})
	}
}
