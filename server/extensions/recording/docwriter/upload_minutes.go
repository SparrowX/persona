package docwriter

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// What minutes_state says, mirroring recordingwire's.
const (
	minutesPending MinutesState = "pending"
	minutesReady   MinutesState = "ready"
	minutesFailed  MinutesState = "failed"
)

// minutesOfUpload settles what a new upload m of recording did does to the minutes made before it (cur, segs: the
// record until now and the upload's text). The same text once more (the phone renamed it, added a mark) keeps finished
// minutes finished: they would be made from the same lines. After new text the revision they were made from is behind,
// which has them made again, also when the last ones had failed: the failures were the old text's.
func (s *Service) minutesOfUpload(ctx context.Context, did kbdoc.DomainID, cur, m *Meta, segs []Segment) error {
	if cur.MinutesRev > 0 && cur.MinutesRev >= cur.Revision && cur.Complete && m.Complete && cur.MinutesState == minutesReady {
		before, err := s.loadSegments(ctx, did)
		if err != nil {
			return err
		}
		if slices.Equal(before, segs) {
			m.MinutesRev = m.Revision
			return nil
		}
	}
	m.MinutesQuiet = 0 // the minutes of new text are told, also when a photo had asked for them without a notice
	if m.MinutesState == minutesFailed {
		m.MinutesState = ""
		if m.Complete && m.Chars > 0 {
			m.MinutesState = minutesPending
		}
		m.MinutesFails, m.MinutesFailRev, m.MinutesFailReason, m.MinutesTimeouts = 0, 0, "", 0
		m.MinutesRetryAt = time.Time{}
	}
	return nil
}
