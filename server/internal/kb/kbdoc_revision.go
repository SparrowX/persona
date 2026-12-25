package kb

// A recording's Revision numbers its content. A phone numbers its uploads by its clock and sends the recording again
// while the server says less than that; the minutes, the summary and the calendar match remember the revision they were
// made from. A KBDoc commit needs a number of another kind, one that moves with every save, so that a caller learns that
// somebody else saved meanwhile. The two were one until #40923: each save raised Revision, so finished minutes were
// older than their recording as soon as they were stored and were made again without end.
//
// Recordings stored before need no change: DocCommits is 0 there, and minutes behind their recording are made once more.

// kbdocToken is the number a KBDoc caller compares and swaps by: the content revision plus the saves that left the
// content alone (DocCommits). It moves with every save here and with every upload another writer stores.
func kbdocToken(r *Recording) int64 { return r.Revision + r.DocCommits }

// numberKBDocCommit numbers core, about to be stored over existing (nil: a new recording). Its writer says the content
// revision in the meta it sends, and it only goes up; a save that does not raise it counts in DocCommits. Text sent
// without a meta (unnumbered) is new content nobody numbered: the next revision.
func numberKBDocCommit(core, existing *Recording, unnumbered bool) {
	if existing == nil {
		core.Revision, core.DocCommits = max(core.Revision, 1), 0
		return
	}
	revision, saves := existing.Revision, existing.DocCommits // core may be existing itself
	switch {
	case unnumbered:
		core.Revision, core.DocCommits = revision+1, saves
	case core.Revision > revision:
		core.DocCommits = saves
	default:
		core.Revision, core.DocCommits = revision, saves+1
	}
}
