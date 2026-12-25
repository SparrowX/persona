package sessioncache

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyListByEncoder is the whole-list answer as json.Encoder wrote it before LegacyList: what its bytes must stay.
func legacyListByEncoder(w io.Writer, lists [][]proto.Session, managers []string, lang i18n.Lang) {
	var buf bytes.Buffer
	buf.Grow(legacyFlushAt + 8<<10)
	buf.WriteString(`{"sessions":[`)
	enc := json.NewEncoder(&buf)
	var scratch proto.Session
	n := 0
	for li, list := range lists {
		for i := range list {
			scratch = list[i]
			scratch.Manager = managers[li]
			scratch.AttentionReason = AttentionReason(lang, scratch.AttentionReason)
			scratch.CutLegacyList()
			mark := buf.Len()
			if n > 0 {
				buf.WriteByte(',')
			}
			if enc.Encode(&scratch) != nil {
				buf.Truncate(mark)
				continue
			}
			buf.Truncate(buf.Len() - 1)
			n++
			if buf.Len() >= legacyFlushAt {
				if _, err := w.Write(buf.Bytes()); err != nil {
					return
				}
				buf.Reset()
			}
		}
	}
	buf.WriteString("]}\n")
	_, _ = w.Write(buf.Bytes())
}

func legacySession(t *rapid.T, i int) proto.Session {
	text := rapid.SampledFrom([]string{"", "Run the tests", "a <b> & \"c\"", "line\nbreak\ttab", "\u2028 sep", "漢字のタイトル",
		strings.Repeat("long words of a turn ", 40), strings.Repeat("長", 400), "back\\slash", "\x00\x1f control"})
	s := proto.Session{MachineID: "box", SessionID: fmt.Sprintf("s%03d", i), Title: text.Draw(t, "title"), Cwd: "/code/app",
		Status: rapid.SampledFrom([]string{proto.StatusIdle, proto.StatusWorking, proto.StatusDone}).Draw(t, "status"),
		Agent:  "claude", LastText: text.Draw(t, "last"), Activity: text.Draw(t, "activity"), TurnError: text.Draw(t, "error"),
		Suggestion: text.Draw(t, "suggestion"), AttentionReason: text.Draw(t, "attention"), Manager: rapid.SampledFrom([]string{"", "other"}).Draw(t, "manager"),
		PendingInteractions: rapid.IntRange(0, 3).Draw(t, "pending"), Archived: rapid.Bool().Draw(t, "archived")}
	if rapid.Bool().Draw(t, "timed") {
		at := time.Unix(rapid.Int64Range(-1, 4_000_000_000).Draw(t, "at"), 0).UTC()
		s.UpdatedAt, s.ActivityAt = at, &at
	}
	if rapid.Bool().Draw(t, "far") { // a year AppendSession leaves to encoding/json, which refuses it: the row is left out
		s.UpdatedAt = time.Date(rapid.SampledFrom([]int{10000, 12000}).Draw(t, "year"), 1, 1, 0, 0, 0, 0, time.UTC)
	}
	if rapid.Bool().Draw(t, "work") {
		s.Work = &proto.WorkState{Line: text.Draw(t, "line"), Wait: text.Draw(t, "wait")}
	}
	return s
}

// Whatever the machines list, the answer's bytes are the ones json.Encoder wrote: rows cut and stamped alike, texts
// encoding/json escapes, a row that does not encode left out (with its comma), and the kept lists untouched.
func TestLegacyListWritesWhatTheEncoderWrote(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		lists := make([][]proto.Session, rapid.IntRange(0, 3).Draw(t, "machines"))
		managers := make([]string, len(lists))
		n := 0
		for li := range lists {
			managers[li] = rapid.SampledFrom([]string{"assistant", "work", ""}).Draw(t, "owner")
			lists[li] = make([]proto.Session, rapid.IntRange(0, 5).Draw(t, "sessions"))
			for i := range lists[li] {
				lists[li][i] = legacySession(t, n)
				n++
			}
		}
		lang := rapid.SampledFrom([]i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}).Draw(t, "lang")
		before := legacySnapshot(t, lists)
		var want, got bytes.Buffer
		legacyListByEncoder(&want, lists, managers, lang)
		out := NewLegacyList(&got, lang)
		for li := range lists {
			out.Add(lists[li], managers[li])
		}
		out.Close()
		if !bytes.Equal(got.Bytes(), want.Bytes()) {
			t.Fatalf("LegacyList wrote\n%s\nthe encoder wrote\n%s", got.Bytes(), want.Bytes())
		}
		if after := legacySnapshot(t, lists); before != after {
			t.Fatal("writing the answer changed a kept list")
		}
	})
}

// legacySnapshot is every kept row's content, a year encoding/json refuses included: the row's time apart, then
// the rest of it encoded.
func legacySnapshot(t *rapid.T, lists [][]proto.Session) string {
	var b strings.Builder
	for _, list := range lists {
		for _, s := range list {
			b.WriteString(s.UpdatedAt.String())
			s.UpdatedAt = time.Time{}
			raw, err := json.Marshal(s)
			if err != nil {
				t.Fatalf("a kept row does not encode without its time: %v", err)
			}
			b.Write(raw)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

type failAfter struct{ writes, left int }

func (f *failAfter) Write(b []byte) (int, error) {
	f.writes++
	if f.left--; f.left < 0 {
		return 0, errors.New("the client is gone")
	}
	return len(b), nil
}

// A list longer than one flush is written in parts with the same bytes, and nothing follows a failed write.
func TestLegacyListFlushesAndStopsAtAFailedWrite(t *testing.T) {
	list := legacyBenchList(400)
	var want, got bytes.Buffer
	legacyListByEncoder(&want, [][]proto.Session{list, list}, []string{"assistant", "work"}, i18n.En)
	out := NewLegacyList(&got, i18n.En)
	out.Add(list, "assistant")
	out.Add(list, "work")
	out.Close()
	if !bytes.Equal(got.Bytes(), want.Bytes()) || got.Len() < 4*legacyFlushAt {
		t.Fatalf("a flushed answer of %d bytes differs from the encoder's %d", got.Len(), want.Len())
	}
	gone := &failAfter{left: 1}
	out = NewLegacyList(gone, i18n.En)
	out.Add(list, "assistant")
	out.Add(list, "work")
	out.Close()
	if gone.writes != 2 {
		t.Fatalf("%d writes to a client gone at the second, want 2", gone.writes)
	}
}

func legacyBenchList(n int) []proto.Session {
	list := make([]proto.Session, n)
	for i := range list {
		at := time.Unix(1700000000+int64(i), 0)
		list[i] = proto.Session{MachineID: "box", SessionID: fmt.Sprintf("s%04d", i), Title: "Run the tests", Cwd: "/code/app",
			Status: proto.StatusIdle, State: proto.StateIdle, Agent: "claude", Model: "claude-test", SpaceKind: "herdr", SpaceID: "w1",
			UpdatedAt: at, ActivityAt: &at, LastText: strings.Repeat("the last words of the turn ", 20), StartedByPersona: i%2 == 0}
	}
	return list
}
