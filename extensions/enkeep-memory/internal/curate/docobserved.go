package curate

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Documents and meetings reach the knowledge base some time after they were written, so the hub lists them for a day
// by when it took them in (kb.recent by_observed) as well as by their own time. Such an entry (its own time is before
// the day began: a pickup) must be read once, not again every day the hub fetches its body anew, and the daily Done key
// (it holds the day) cannot tell. The State.Cursors entry "docobs/<ref>" is what the last committed daily pass read of
// a document or meeting: "<entry fingerprint>|<content hash>|<day>".
const (
	docObsPrefix = "docobs/"
	// docObsKeepDays and docObsMaxEntries bound the records kept: a pickup older than that is read once more.
	docObsKeepDays   = 60
	docObsMaxEntries = 3000
	// docObsPickupCap is the most pickups with no record that one day reads. A hub that fetched many old bodies at
	// once (a first run after this record existed, a re-import) cannot flood the day: the rest were never read before.
	docObsPickupCap = 60
	// docObsPickupReads bounds the reads of such pickups, the ones that gave no unit included.
	docObsPickupReads = 3 * docObsPickupCap
)

type docObsRecord struct{ fp, hash, day string }

func docObsKey(ref string) string { return docObsPrefix + ref }

// docObsOf reads the record of ref, nil when there is none.
func (c *Curator) docObsOf(ref string) *docObsRecord {
	if c == nil || c.St == nil || c.St.S == nil {
		return nil
	}
	parts := strings.Split(c.St.S.Cursors[docObsKey(ref)], "|")
	if len(parts) != 3 {
		return nil
	}
	return &docObsRecord{fp: parts[0], hash: parts[1], day: parts[2]}
}

// isDocPickup says whether a document or meeting entry is listed for the day only because the hub took it in then:
// its own time is before the day began.
func isDocPickup(kind string, e wire.KBEntry, start time.Time) bool {
	return slices.Contains(kbsrc.ObservedKinds, kind) && !e.Updated.IsZero() && e.Updated.Before(start)
}

// isMentionsOnlyDoc says whether a document's signals carry only "mentions" (a link seen in a synced chat message,
// without authored, viewed, comment_mentions or any other signal). Sources without signals (empty slice) return false
// so their existing behavior is unchanged.
func isMentionsOnlyDoc(signals []string) bool {
	seenMentions := false
	for _, s := range signals {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "":
			continue
		case "mentions":
			seenMentions = true
		default:
			return false
		}
	}
	return seenMentions
}

// entryFingerprint is what tells that an entry changed since it was last read: its own time and revision, whether and
// how much body it has. It leaves out when the hub fetched the body, which moves without the document moving.
func entryFingerprint(e wire.KBEntry) string {
	return hash("docobs-fp", e.Kind, e.ID, e.Updated.UTC().Format(time.RFC3339), fmt.Sprint(e.Revision), fmt.Sprint(e.MinutesVersion),
		strings.ToLower(e.BodyState), fmt.Sprint(e.BodyBytes), e.BodySourceUpdatedAt.UTC().Format(time.RFC3339))[:16]
}

// docContentHash is a hash of what a document or meeting shows of itself, independent of the day. Its signals are not
// in it: they move with views and edits of others, not with the text.
func docContentHash(d wire.KBDetail, m kbsrc.Meta) string {
	return hash("docobs-content", d.Kind, d.ID, d.Summary, d.Recent, m.Title, m.Name, m.At.UTC().Format(time.RFC3339), m.Where, m.URL,
		strings.Join(m.Projects, ","), m.Note, m.Content)[:16]
}

// docObs is what a daily pass read of one document or meeting unit.
type docObs struct{ ref, fp, hash string }

// docObservations is what the pass read of its document and meeting units. It is taken from the units before the pass
// lets them go (the pass frees them once digested) and kept until the commit.
func docObservations(units []Unit) []docObs {
	var out []docObs
	for i := range units {
		if u := &units[i]; u.ObsFP != "" && u.ObsHash != "" {
			out = append(out, docObs{u.Ref, u.ObsFP, u.ObsHash})
		}
	}
	return out
}

// commitDocObserved records, at the commit of day's daily pass, what it read of its document and meeting units, and
// drops the oldest records past the bounds.
func (c *Curator) commitDocObserved(day string, obs []docObs) {
	if c == nil || c.St == nil || c.St.S == nil {
		return
	}
	s := c.St.S
	for _, o := range obs {
		if s.Cursors == nil {
			s.Cursors = map[string]string{}
		}
		s.Cursors[docObsKey(o.ref)] = o.fp + "|" + o.hash + "|" + day
	}
	type rec struct{ key, day string }
	var all []rec
	for k, v := range s.Cursors {
		if !strings.HasPrefix(k, docObsPrefix) {
			continue
		}
		parts := strings.Split(v, "|")
		d := ""
		if len(parts) == 3 {
			d = parts[2]
		}
		all = append(all, rec{k, d})
	}
	cut := addDays(day, -docObsKeepDays)
	kept := all[:0]
	for _, r := range all {
		if r.day == "" || r.day < cut {
			delete(s.Cursors, r.key)
			continue
		}
		kept = append(kept, r)
	}
	if len(kept) > docObsMaxEntries {
		sort.Slice(kept, func(i, j int) bool {
			if kept[i].day != kept[j].day {
				return kept[i].day < kept[j].day
			}
			return kept[i].key < kept[j].key
		})
		for _, r := range kept[:len(kept)-docObsMaxEntries] {
			delete(s.Cursors, r.key)
		}
	}
}
