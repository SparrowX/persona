package curate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stub"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/triage"
	"github.com/nwverse/persona/sdk/go/wire"
)

var (
	obsDay1 = time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)
	obsDay2 = obsDay1.AddDate(0, 0, 1)
	obsOld  = obsDay1.AddDate(0, 0, -6)
)

func obsCurator(t *testing.T, kb *syntheticKB) *Curator {
	t.Helper()
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cfg := Defaults()
	cfg.AdmitAllBelowTokens = 0
	now := obsDay2.AddDate(0, 0, 2).Add(4 * time.Hour)
	return &Curator{Src: kb, St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }}
}

// docSpec is one synthetic document: its own time, when the hub first stored it, when it fetched the body, its body.
type docSpec struct {
	id       string
	updated  time.Time
	seen     time.Time
	fetched  time.Time
	revision int64
	signals  []string
	content  string
	summary  string
	// bodyState is the entry's body state, "full" when empty.
	bodyState string
}

func (d docSpec) state() string {
	if d.bodyState != "" {
		return d.bodyState
	}
	return "full"
}

func (d docSpec) entry() wire.KBEntry {
	return wire.KBEntry{Kind: "docs", ID: d.id, Name: d.id, Updated: d.updated, Seen: d.seen, BodyFetchedAt: d.fetched, Revision: d.revision, BodyState: d.state(), BodyBytes: len(d.content)}
}

func docKB(specs ...docSpec) *syntheticKB {
	kb := &syntheticKB{details: map[string]wire.KBDetail{}}
	for _, d := range specs {
		kb.recent = append(kb.recent, d.entry())
		kb.details["docs/"+d.id] = wire.KBDetail{Kind: "docs", ID: d.id, Summary: d.summary, Meta: mustJSON(map[string]any{
			"id": d.id, "title": "Title of " + d.id, "signals": d.signals, "content": d.content, "body_state": d.state(),
		})}
	}
	return kb
}

func unitRefs(us []Unit) map[string]Unit {
	m := map[string]Unit{}
	for _, u := range us {
		m[u.Ref] = u
	}
	return m
}

// A document written days ago and stored on the day is read on that day, not on a day before it was stored
// (a later day reads it when it comes to it).
func TestPickupBelongsToTheDayTheHubStoredIt(t *testing.T) {
	kb := docKB(
		docSpec{id: "stored-today", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), content: "Compost notes."},
		docSpec{id: "stored-tomorrow", updated: obsOld, seen: obsDay2.Add(9 * time.Hour), content: "Trellis notes."},
		docSpec{id: "written-today", updated: obsDay1.Add(3 * time.Hour), content: "Mulch notes."},
	)
	c := obsCurator(t, kb)
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	got := unitRefs(us)
	if _, ok := got["docs/stored-today"]; !ok {
		t.Errorf("a document stored on the day was not read: %v", got)
	}
	if _, ok := got["docs/written-today"]; !ok {
		t.Errorf("a document written on the day was not read: %v", got)
	}
	if _, ok := got["docs/stored-tomorrow"]; ok {
		t.Errorf("a document stored on a later day was read on this one")
	}
}

// A pickup read and committed is not read again while it is as it was, however often the hub fetches its body; a
// change (a new revision with other text) reads it once more; the day that read it may be read again.
func TestPickupIsReadOnceUntilItChanges(t *testing.T) {
	ctx := context.Background()
	fetched := func(day time.Time) docSpec {
		return docSpec{id: "late-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), fetched: day.Add(8 * time.Hour), revision: 1, content: "Seed catalog notes for the cold frame."}
	}
	c := obsCurator(t, docKB(fetched(obsDay1)))
	us, err := c.units(ctx, "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("first read: %d units, err %v", len(us), err)
	}
	if us[0].ObsFP == "" || us[0].ObsHash == "" {
		t.Fatalf("a document unit carries no fingerprint or content hash: %+v", us[0])
	}
	c.commitDocObserved("2026-03-10", docObservations(us))
	if _, ok := c.St.S.Cursors[docObsKey("docs/late-doc")]; !ok {
		t.Fatalf("nothing recorded: %v", c.St.S.Cursors)
	}

	// Next day: the hub fetched the same body again (BodyFetchedAt moved), nothing else did.
	c.Src = docKB(fetched(obsDay2))
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("an unchanged pickup was read again: %d units, err %v", len(us), err)
	}
	// The day that read it, read again (a rerun), reads it.
	c.Src = docKB(fetched(obsDay1))
	if us, err = c.units(ctx, "2026-03-10"); err != nil || len(us) != 1 {
		t.Errorf("a rerun of the same day lost the document: %d units, err %v", len(us), err)
	}
	// A new revision, other text: read again on the day it comes in.
	changed := fetched(obsDay2)
	changed.revision, changed.content = 2, "Seed catalog notes, rewritten for the cold frame and the shade house."
	c.Src = docKB(changed)
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 1 {
		t.Errorf("a changed pickup was not read: %d units, err %v", len(us), err)
	}
	// A new revision with the very same text: the entry moved, the text did not.
	same := fetched(obsDay2)
	same.revision = 3
	c.Src = docKB(same)
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("a pickup with the same text was read again: %d units, err %v", len(us), err)
	}
}

// What a normal day read is recorded too, so a later pickup of the same document is not read twice.
func TestDocumentReadOnItsOwnDayIsNotReadAgainAsAPickup(t *testing.T) {
	ctx := context.Background()
	spec := docSpec{id: "plain-doc", updated: obsDay1.Add(5 * time.Hour), revision: 1, content: "Bed rotation plan for the new year."}
	c := obsCurator(t, docKB(spec))
	us, err := c.units(ctx, "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("units: %d, %v", len(us), err)
	}
	c.commitDocObserved("2026-03-10", docObservations(us))
	spec.fetched = obsDay2.Add(7 * time.Hour) // the hub fetched the body again the next day
	c.Src = docKB(spec)
	if us, err = c.units(ctx, "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("a document read the day it was written came back as a pickup: %d units, err %v", len(us), err)
	}
}

// A day reads no more than docObsPickupCap pickups it has no record of, so a hub that fetched many old bodies at
// once cannot flood it; the documents written that day are not counted.
func TestPickupsWithoutRecordAreBoundedPerDay(t *testing.T) {
	var specs []docSpec
	for i := 0; i < docObsPickupCap+25; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("old-%03d", i), updated: obsOld, seen: obsDay1.Add(time.Hour), content: fmt.Sprintf("Note number %d about the orchard.", i)})
	}
	specs = append(specs, docSpec{id: "written-today", updated: obsDay1.Add(2 * time.Hour), content: "Today's note."})
	c := obsCurator(t, docKB(specs...))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	if want := docObsPickupCap + 1; len(us) != want {
		t.Errorf("read %d units, want %d (the cap plus the document written that day)", len(us), want)
	}
}

// The records are bounded: those past the keeping days or the count go, the newest stay.
func TestDocObservedRecordsAreBounded(t *testing.T) {
	c := obsCurator(t, docKB())
	day := "2026-06-01"
	c.St.S.Cursors = map[string]string{
		docObsKey("docs/ancient"):  "fp|hash|" + addDays(day, -docObsKeepDays-1),
		docObsKey("docs/garbled"):  "not a record",
		"S11/recording-1":          "rev-1",
		docObsKey("docs/recent-a"): "fp|hash|" + addDays(day, -3),
	}
	c.commitDocObserved(day, nil)
	if _, ok := c.St.S.Cursors[docObsKey("docs/ancient")]; ok {
		t.Error("a record past the keeping days stayed")
	}
	if _, ok := c.St.S.Cursors[docObsKey("docs/garbled")]; ok {
		t.Error("a record that cannot be read stayed")
	}
	if c.St.S.Cursors["S11/recording-1"] != "rev-1" || c.St.S.Cursors[docObsKey("docs/recent-a")] == "" {
		t.Errorf("a record that should stay was dropped: %v", c.St.S.Cursors)
	}
	c.St.S.Cursors = map[string]string{}
	for i := 0; i < docObsMaxEntries+10; i++ {
		c.St.S.Cursors[docObsKey(fmt.Sprintf("docs/n-%05d", i))] = "fp|hash|" + addDays(day, -(i%20))
	}
	c.commitDocObserved(day, nil)
	n := 0
	for k := range c.St.S.Cursors {
		if strings.HasPrefix(k, docObsPrefix) {
			n++
		}
	}
	if n != docObsMaxEntries {
		t.Errorf("%d records kept, want the bound %d", n, docObsMaxEntries)
	}
}

// End to end: a daily pass for each of two days. The document stored on the first is read there; the second day
// finds the same document with its body fetched again and does not read it.
func TestDailyDoesNotReadAPickupTwice(t *testing.T) {
	ctx := context.Background()
	spec := docSpec{id: "late-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), fetched: obsDay1.Add(9 * time.Hour), revision: 1,
		content: "Notes on the greenhouse vents and the cold frame schedule."}
	c := obsCurator(t, docKB(spec))
	c.Model = &stub.Model{}
	c.Cfg.Mode = "shadow"
	if _, err := c.RunDaily(ctx, "2026-03-10", false); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Funnel["2026-03-10"].Chats[triage.DDoc+funnelSep+triage.Include]; got != 1 {
		t.Fatalf("day one read %d documents, want 1 (funnel %v)", got, c.St.S.Funnel["2026-03-10"].Chats)
	}
	if c.St.S.Cursors[docObsKey("docs/late-doc")] == "" {
		t.Fatalf("the pass recorded nothing: %v", c.St.S.Cursors)
	}
	spec.fetched = obsDay2.Add(8 * time.Hour)
	c.Src = docKB(spec)
	if _, err := c.RunDaily(ctx, "2026-03-11", false); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Funnel["2026-03-11"].Chats[triage.DDoc+funnelSep+triage.Include]; got != 0 {
		t.Errorf("day two read the same document again (funnel %v)", c.St.S.Funnel["2026-03-11"].Chats)
	}
}

// funnelSep joins a rule and an action in the funnel's keys (an arrow).
const funnelSep = "\u2192"

// A read of a day for a past date is not crowded by what the hub took in after it: the day's reads ask for what the
// hub took in only up to the day's end (kbsrc.WithObservedUntil), on both ways of listing.
type boundRecordingKB struct {
	*syntheticKB
	bounds []time.Time
}

func (b *boundRecordingKB) note(ctx context.Context) {
	u, _ := kbsrc.ObservedUntil(ctx)
	b.bounds = append(b.bounds, u)
}

func (b *boundRecordingKB) Recent(ctx context.Context, since, until time.Time) ([]wire.KBEntry, error) {
	b.note(ctx)
	return b.syntheticKB.Recent(ctx, since, until)
}

func (b *boundRecordingKB) RecentForKinds(ctx context.Context, since, until time.Time, _ []string) ([]wire.KBEntry, error) {
	b.note(ctx)
	return b.syntheticKB.Recent(ctx, since, until)
}

func TestDayReadBoundsWhatTheHubTookInToTheDaysEnd(t *testing.T) {
	kb := &boundRecordingKB{syntheticKB: docKB(docSpec{id: "d1", updated: obsDay1.Add(time.Hour), content: "Note about the orchard."})}
	c := obsCurator(t, kb.syntheticKB)
	c.Src = kb
	ctx := context.Background()
	if _, err := c.units(ctx, "2026-03-10"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.unitsWhereForKindsWithStats(ctx, "2026-03-10", []string{"docs"}, nil); err != nil {
		t.Fatal(err)
	}
	if len(kb.bounds) != 2 {
		t.Fatalf("%d listings, want 2", len(kb.bounds))
	}
	for i, got := range kb.bounds {
		if !got.Equal(obsDay2) {
			t.Errorf("listing %d bounded to %v, want the day's end %v", i, got, obsDay2)
		}
	}
}

// A pickup the read found empty or refused (metadata only, no body synced yet) does not use up the day's quota of
// pickups taken; but reads of pickups are bounded all the same.
func TestShellPickupsDoNotUseTheDaysQuota(t *testing.T) {
	var specs []docSpec
	for i := 0; i < docObsPickupCap+10; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("a-shell-%03d", i), updated: obsOld, seen: obsDay1.Add(time.Hour), bodyState: "pending_sync"})
	}
	for i := 0; i < 10; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("b-real-%03d", i), updated: obsOld, seen: obsDay1.Add(2 * time.Hour), content: fmt.Sprintf("Real note %d about the orchard.", i)})
	}
	c := obsCurator(t, docKB(specs...))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	if len(us) != 10 {
		t.Errorf("read %d units, want the 10 real ones although %d shells came first", len(us), docObsPickupCap+10)
	}
}

func TestPickupReadsAreBoundedEvenWhenAllAreShells(t *testing.T) {
	var specs []docSpec
	for i := 0; i < docObsPickupReads; i++ {
		specs = append(specs, docSpec{id: fmt.Sprintf("a-shell-%03d", i), updated: obsOld, seen: obsDay1.Add(time.Hour), bodyState: "pending_sync"})
	}
	specs = append(specs, docSpec{id: "b-real", updated: obsOld, seen: obsDay1.Add(2 * time.Hour), content: "A real note past the bound."})
	c := obsCurator(t, docKB(specs...))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	if len(us) != 0 {
		t.Errorf("read %d units past the bound on pickup reads", len(us))
	}
}

// A document stored on the day, its body fetched after the day ended: the day still reads it (the hub's own listing
// by observed_since knows it by the time it was first stored), and the later day does not read it again.
func TestPickupWhoseBodyArrivedAfterTheDayBelongsToTheDayItWasStored(t *testing.T) {
	spec := docSpec{id: "late-body", updated: obsOld, seen: obsDay1.Add(14 * time.Hour), fetched: obsDay2.Add(time.Hour), revision: 1, content: "Greenhouse notes written long before."}
	c := obsCurator(t, docKB(spec))
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil || len(us) != 1 {
		t.Fatalf("the day it was stored did not read it: %d units, err %v", len(us), err)
	}
	c.commitDocObserved("2026-03-10", docObservations(us))
	if us, err = c.units(context.Background(), "2026-03-11"); err != nil || len(us) != 0 {
		t.Errorf("the next day read it again: %d units, err %v", len(us), err)
	}
}

// Stopping after Stage 1 writes the frozen S1 snapshot without committing docobs; resuming from the frozen snapshot
// skips the KB read, preserves ObsFP/ObsHash on admitted document units, commits docobs at S5, and prevents the next
// day from re-reading the unchanged pickup.
func TestFrozenSnapshotResumeCommitsDocObserved(t *testing.T) {
	spec := docSpec{id: "late-resume-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), fetched: obsDay1.Add(9 * time.Hour), revision: 1,
		content: "Notes on the greenhouse vents and the cold frame schedule."}
	c := obsCurator(t, docKB(spec))
	c.Model = &stub.Model{}
	c.Cfg.Mode = "shadow"

	ctx1, cancel1 := context.WithCancel(context.Background())
	c.DailyStageHook = func(stage string) {
		if stage == DailyStageS1 {
			cancel1()
		}
	}
	if _, err := c.RunDaily(ctx1, "2026-03-10", false); !errors.Is(err, context.Canceled) {
		t.Fatalf("first run err = %v, want context.Canceled", err)
	}
	if got := c.St.S.Cursors[docObsKey("docs/late-resume-doc")]; got != "" {
		t.Fatalf("uncommitted pass wrote docobs cursor %q", got)
	}

	// Resume on the same store and checkpoint: S1 must come from the frozen snapshot (0 Recent/Get/Day/Owner calls)
	// and still commit docobs.
	counter := &countingDailySource{Source: c.Src}
	c.Src = counter
	c.DailyStageHook = nil
	if _, err := c.RunDaily(context.Background(), "2026-03-10", false); err != nil {
		t.Fatalf("resumed run: %v", err)
	}
	for _, method := range []string{"Recent", "RecentForKinds", "Get", "Day", "Owner"} {
		if n := counter.counts()[method]; n != 0 {
			t.Errorf("resumed run called KB %s %d time(s), want 0", method, n)
		}
	}
	if got := c.St.S.Cursors[docObsKey("docs/late-resume-doc")]; got == "" {
		t.Fatalf("resumed pass did not commit docobs cursor: %v", c.St.S.Cursors)
	}

	// The next day must see the committed docobs cursor and skip the unchanged pickup.
	spec.fetched = obsDay2.Add(8 * time.Hour)
	c.Src = docKB(spec)
	if _, err := c.RunDaily(context.Background(), "2026-03-11", false); err != nil {
		t.Fatalf("next day run: %v", err)
	}
	if got := c.St.S.Funnel["2026-03-11"].Chats[triage.DDoc+funnelSep+triage.Include]; got != 0 {
		t.Errorf("day two read the resumed pickup again (funnel %v)", c.St.S.Funnel["2026-03-11"].Chats)
	}
}

// On the pickup path (a document written before the day and stored on the day), a document whose only signal is
// "mentions" (merely linked in chat) is skipped and logged, while authored, viewed, comment_mentions, mixed signals
// and signal-free sources are kept; a same-day document with only "mentions" stays on the normal path.
func TestPickupSkipsMentionsOnlyDocsAndKeepsOthers(t *testing.T) {
	kb := docKB(
		docSpec{id: "old-mentions-only", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"mentions"}, content: "Old doc only linked in chat."},
		docSpec{id: "old-viewed", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"viewed"}, content: "Old doc the user viewed."},
		docSpec{id: "old-authored", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"authored"}, content: "Old doc the user wrote."},
		docSpec{id: "old-comment-mention", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"comment_mentions"}, content: "Old doc with a comment mention."},
		docSpec{id: "old-mentions-and-viewed", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: []string{"mentions", "viewed"}, content: "Old doc linked and viewed."},
		docSpec{id: "old-no-signals", updated: obsOld, seen: obsDay1.Add(time.Hour), signals: nil, content: "Old doc from a source without signals."},
		docSpec{id: "today-mentions-only", updated: obsDay1.Add(2 * time.Hour), signals: []string{"mentions"}, content: "Document updated today and linked in chat."},
	)
	var logs []string
	c := obsCurator(t, kb)
	c.Logf = func(format string, args ...any) { logs = append(logs, fmt.Sprintf(format, args...)) }
	us, err := c.units(context.Background(), "2026-03-10")
	if err != nil {
		t.Fatal(err)
	}
	got := unitRefs(us)
	if _, ok := got["docs/old-mentions-only"]; ok {
		t.Errorf("mentions-only old pickup was not skipped")
	}
	for _, want := range []string{
		"docs/old-viewed",
		"docs/old-authored",
		"docs/old-comment-mention",
		"docs/old-mentions-and-viewed",
		"docs/old-no-signals",
		"docs/today-mentions-only",
	} {
		if _, ok := got[want]; !ok {
			t.Errorf("expected %s to be kept, got %v", want, got)
		}
	}
	if !strings.Contains(strings.Join(logs, "\n"), "mentions_only=1") {
		t.Errorf("skip log missing mentions_only=1: %v", logs)
	}
}

// When no model is available and nothing is digested, the daily pass does not commit docobs records so a later run
// with a model still reads the pickup.
func TestDailyWithoutModelDoesNotCommitDocObserved(t *testing.T) {
	ctx := context.Background()
	spec := docSpec{id: "late-nomodel-doc", updated: obsOld, seen: obsDay1.Add(9 * time.Hour), revision: 1,
		content: "Notes on the greenhouse vents and the cold frame schedule."}
	c := obsCurator(t, docKB(spec))
	c.Model = nil
	c.Cfg.Mode = "shadow"
	if _, err := c.RunDaily(ctx, "2026-03-10", false); err != nil {
		t.Fatal(err)
	}
	if got := c.St.S.Cursors[docObsKey("docs/late-nomodel-doc")]; got != "" {
		t.Fatalf("no-model pass committed docobs cursor %q", got)
	}
}
