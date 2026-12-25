package summarywriter

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	recapalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/recapalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

const dueRepair = "repair"

// RepairDay is what an upload that replaces all-day recording id's text does to its recap, in the same save (m, segs:
// the recording as it is about to be stored). The recap loses at once what the new text no longer says, above all what
// the owner erased, and is due again; so are the notes of the hours whose lines changed. It returns the documents to
// store and to delete with m.
func (s *Service) RepairDay(ctx context.Context, id kbdoc.DomainID, m *Meta, segs []matwire.RecordingSegment) (docs []kbdoc.DocPart, gone []kbdoc.DocKind, err error) {
	raw, err := s.loadPart(ctx, id, kbdoc.DocRecap)
	if err != nil {
		return nil, nil, err
	}
	recapped := m.RecapVersion > 0
	var d recapDoc
	if len(raw) > 0 && json.Unmarshal(raw, &d) == nil {
		recapped = true
		starts := map[float64]bool{}
		for _, sg := range segs {
			if strings.TrimSpace(sg.Text) != "" {
				starts[sg.Start] = true
			}
		}
		rc := fromRecapDoc(&d)
		if recapalgo.WithdrawRepaired(rc, starts, recapCoverageGaps(m)) {
			zone := s.zoneFor(m)
			clock := func(sec float64) string {
				return m.StartedAt.Add(time.Duration(sec * float64(time.Second))).In(zone).Format("15:04")
			}
			// Another version: the actions changed, and a confirmation that names the one before must not land on them.
			m.RecapVersion = max(d.Version, m.RecapVersion) + 1
			fixed := toRecapDoc(rc, recapalgo.RenderDayRecap(rc, recapRenderOptions(d.Language, clock)), m.RecapVersion, d.Revision, d.GeneratedAt, d.Language, d.FinalReason)
			out, err := encodeDoc(fixed)
			if err != nil {
				return nil, nil, err
			}
			docs = append(docs, kbdoc.DocPart{Kind: kbdoc.DocRecap, Content: out})
			if !containsString(m.Tagging.LockedFields, "summary") {
				gone = append(gone, kbdoc.DocSummary)
			}
		}
	}
	switch t := m.RecapDue; {
	case t != nil && !recapTargetFailed(t):
		moved := *t
		moved.Base = m.Base
		m.RecapDue = &moved
	case recapped || t != nil:
		armRecap(m, dueRepair, s.clock())
	}
	planRecap(m)

	lines, to := recapalgo.RecapLines(toRecapSegments(segs), coverageTo(m), m.Coverage != nil)
	before, _, _, err := s.loadMeta(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	_, err = s.changeDayNotes(ctx, id, before.Base, recapalgo.DayChunks(lines, m.StartedAt, s.zoneFor(m), to, nil), func(*recapalgo.Notes) {})
	return docs, gone, err
}

func fromRecapDoc(d *recapDoc) *recapalgo.Recap {
	rc := &recapalgo.Recap{Day: d.Day, Covers: recapalgo.Span{From: d.Covers.From, To: d.Covers.To}, Summary: d.Summary, Final: d.Final, Partial: d.Partial}
	for _, g := range d.Gaps {
		rc.Gaps = append(rc.Gaps, recapalgo.Gap{From: g.From, To: g.To, Reason: recapalgo.GapReason(g.Reason)})
	}
	for _, e := range d.Timeline {
		en := recapalgo.Entry{From: e.From, To: e.To, Kind: recapalgo.EntryKind(e.Kind), Title: e.Title}
		if e.Meeting != nil {
			en.Meeting = &recapalgo.MeetingRef{Kind: recapalgo.MeetingRefKind(e.Meeting.Kind), ID: recapalgo.RefID(e.Meeting.ID), Name: e.Meeting.Name}
		}
		for _, p := range e.Points {
			en.Points = append(en.Points, recapalgo.Point{Text: p.Text, At: p.At, Who: p.Who})
		}
		rc.Timeline = append(rc.Timeline, en)
	}
	for _, a := range d.Actions {
		rc.Actions = append(rc.Actions, recapalgo.Action{ID: recapalgo.ActionID(a.ID), Who: a.Who, What: a.What, By: a.By, DueDate: a.DueDate, At: a.At, TodoID: recapalgo.TodoID(a.TodoID)})
	}
	return rc
}
