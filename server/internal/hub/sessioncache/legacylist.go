package sessioncache

import (
	"encoding/json"
	"io"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// legacyFlushAt is how many bytes of rows a LegacyList gathers before it writes them.
const legacyFlushAt = 32 << 10

// LegacyList writes GET /api/v1/sessions' whole-list answer, {"sessions":[...]} and a newline, as its machines'
// lists are added: bounded rows (proto.Session.CutLegacyList) stamped with their manager, streamed without cloning
// the kept lists. Each row is written by proto.AppendSession straight into the buffer, as the pushed lists' rows are
// (rowWriter), or by encoding/json for a session it leaves to it: the json.Encoder that wrote them before checked and
// copied every row's bytes again, about a third of what the answer cost. The bytes are that encoder's.
type LegacyList struct {
	w       io.Writer
	lang    i18n.Lang
	buf     []byte
	scratch proto.Session
	rows    int
	gone    bool // a write failed: the client is gone, nothing more is written
}

// NewLegacyList is the answer to write to w, its notices in lang.
func NewLegacyList(w io.Writer, lang i18n.Lang) *LegacyList {
	return &LegacyList{w: w, lang: lang, buf: append(make([]byte, 0, legacyFlushAt+8<<10), `{"sessions":[`...)}
}

// Add writes a machine's list as kept, stamped with the manager its sessions go out with. A session that does not
// encode is left out.
func (l *LegacyList) Add(list []proto.Session, manager string) {
	for i := range list {
		if l.gone {
			return
		}
		l.scratch = list[i] // a plain struct copy: the slices point into the kept list, only nilled here
		l.scratch.Manager = manager
		l.scratch.AttentionReason = AttentionReason(l.lang, l.scratch.AttentionReason)
		l.scratch.CutLegacyList()
		mark := len(l.buf)
		if l.rows > 0 {
			l.buf = append(l.buf, ',')
		}
		row, ok := proto.AppendSession(l.buf, &l.scratch)
		if !ok {
			raw, err := json.Marshal(&l.scratch) // escapes HTML, as the encoder did
			if err != nil {
				l.buf = l.buf[:mark]
				continue
			}
			row = append(l.buf, raw...)
		}
		l.buf = row
		l.rows++
		if len(l.buf) >= legacyFlushAt {
			_, err := l.w.Write(l.buf)
			l.gone = err != nil
			l.buf = l.buf[:0]
		}
	}
}

// Close ends the answer.
func (l *LegacyList) Close() {
	if !l.gone {
		_, _ = l.w.Write(append(l.buf, "]}\n"...))
	}
}
