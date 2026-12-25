package termhost

import (
	"context"
	"hash/crc32"
	"os"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/screen"
)

// RewindPrompt is the transcript's last prompt facts needed to verify a terminal rewind. Its fields are unexported
// so the package adds no exported-record shape.
type RewindPrompt struct {
	uuid   string
	text   string
	before string
	first  bool
}

// NewRewindPrompt constructs a RewindPrompt from transcript.File.LastPrompt values.
func NewRewindPrompt(uuid, text, before string, first bool) RewindPrompt {
	return RewindPrompt{uuid: uuid, text: text, before: before, first: first}
}

// RewindScreenKey fingerprints plain plus the transcript file size (when stat succeeds) so a resting screen over
// an unchanged transcript is only read with colors once.
func RewindScreenKey(plain, transcriptPath string) string {
	key := strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(plain))), 16)
	if transcriptPath != "" {
		if st, err := os.Stat(transcriptPath); err == nil {
			key += "/" + strconv.FormatInt(st.Size(), 10)
		}
	}
	return key
}

// RewindDeps supplies the live node/pane seams for DetectTerminalRewind.
type RewindDeps interface {
	PlainScreen(pane string) bool
	TranscriptPath(id string) string
	// MarkLooked records key for the pane and reports whether key was already seen.
	MarkLooked(key string) bool
	ReadPaneANSI(ctx context.Context, pane string, lines int) (string, error)
	ReadPaneRecent(ctx context.Context, pane string, lines int) (string, error)
	LastPrompt(id string) (RewindPrompt, bool)
	ApplyRewind(id, promptUUID string)
}

// DetectTerminalRewind checks a resting Claude pane's plain screen for a terminal-side rewind (/rewind or Esc Esc)
// that left the rewound prompt in the input box without writing to the transcript (#5396).
func DetectTerminalRewind(d RewindDeps, id, pane, plain string) {
	if id == "" || d.PlainScreen(pane) {
		return // no colors, no telling a draft from Claude's suggestion
	}
	if in := screen.ClaudeInput(plain); !in.Box || in.Text == "" {
		return
	}
	key := RewindScreenKey(plain, d.TranscriptPath(id))
	if d.MarkLooked(key) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ansi, err := d.ReadPaneANSI(ctx, pane, screen.DialogLines)
	if err != nil {
		return
	}
	in := screen.ClaudeInput(ansi)
	if !in.Draft || in.Text == "" {
		return
	}
	last, ok := d.LastPrompt(id)
	if !ok || !screen.RewindDraftIs(in.Text, last.text) {
		return
	}
	recent, err := d.ReadPaneRecent(ctx, pane, 200)
	if err != nil || !screen.TerminalRewound(ansi, recent, last.text, last.before, last.first) {
		return
	}
	d.ApplyRewind(id, last.uuid)
}
