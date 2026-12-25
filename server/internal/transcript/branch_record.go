package transcript

import (
	"os"
	"sort"

	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// The history token (Span.History) names the branches gone back over and the latest withdrawn message of the whole
// file, and a big file opened by its end knows only those of its window. A File that had parsed back past an older
// rewind answered one token and the next cold open of the same file another, so a reader resuming by token took an
// unchanged file for a rewritten one, read all of it again and met the first token on the way, without end.
//
// So the branch records of a big file that has any are kept on disk once they are known for the whole file, and a
// cold open puts those of the lines before its window into its tree. The token, and what the window shows of a turn
// gone back over, are then those of a whole read. A record serves the file it was read from, as it was or appended
// to; any other change drops it, and the file is opened as one never read before.

const (
	branchRecordKind    = "branches"
	branchRecordVersion = 2 // 2: an Orca chat's lines read without what Orca puts around them
)

// branchRecord is the branch tree's records of lines 1..lines, which end at offset end; check samples the bytes
// before it (checksumAt).
type branchRecord struct {
	lines int
	end   int64
	check uint32
	recs  []treeRec
}

// hotRecs are the tree's records of the lines the File parsed itself: with treeWhole the tree also has those of the
// lines before them. Callers hold f.mu.
func (f *File) hotRecs() []treeRec {
	if f.tree == nil {
		return nil
	}
	return f.tree.recs[recsThrough(f.tree.recs, f.base):]
}

// recsThrough is how many of recs (in file order) are of lines 1..line.
func recsThrough(recs []treeRec, line int) int {
	return sort.Search(len(recs), func(i int) bool { return recs[i].seq > line })
}

// saveBranches keeps the branch records of a big file whose tree is whole and has a branch or a withdrawn message:
// the first time, and again once the file grew by half a window, so that the next cold open's window starts at a line
// they reach. fh is the file, stat'ed as st. Callers hold f.mu.
func (f *File) saveBranches(fh *os.File, st os.FileInfo) {
	end := f.offset - int64(len(f.partial))
	if f.Path == "" || f.tree == nil || f.meta.Codex || f.meta.Sidechain || !f.treeWhole && f.base > 0 ||
		end <= 2*windowBytes || len(f.tree.roots) == 0 && len(f.tree.withdrawn) == 0 ||
		f.branchesEnd > 0 && end-f.branchesEnd < windowBytes/2 || st.Size() < end || f.ino != inode(st) {
		return
	}
	store := diskStore()
	if store == nil {
		return
	}
	sample, ok := diskindex.Sample(fh, st.Size())
	if !ok {
		return
	}
	check, ok := checksumAt(fh, end)
	if !ok {
		return
	}
	meta := diskindex.NewMeta(f.ino, st.Size(), st.ModTime(), diskindex.FileChangeTime(st), sample, []byte{branchRecordVersion})
	rec := branchRecord{lines: f.lines, end: end, check: check, recs: f.tree.recs}
	if store.PutRecord(branchRecordKind, f.Path, meta, encodeBranchRecord(rec)) == nil {
		f.branchesEnd = end
	}
}

// saveBranchesNow is saveBranches for a caller without the file open. Callers hold f.mu.
func (f *File) saveBranchesNow() {
	fh, err := openTranscript(f.Path)
	if err != nil {
		return
	}
	defer fh.Close()
	if st, err := statOpenedTranscript(fh); err == nil {
		f.saveBranches(fh, st)
	}
}

// loadBranches is the record kept of the file (stat'ed as st, its lines starting at starts and the last complete one
// ending at lastNL) when it still fits; exact also wants the file unchanged since. One that does not fit is dropped.
// Callers hold f.mu.
func (f *File) loadBranches(fh *os.File, st os.FileInfo, starts []int64, lastNL int64, exact bool) (branchRecord, bool) {
	store := diskStore()
	if store == nil || f.Path == "" {
		return branchRecord{}, false
	}
	payload, meta, ok := store.GetRecord(branchRecordKind, f.Path)
	if !ok {
		return branchRecord{}, false
	}
	same := meta.Size() == st.Size() && meta.ModTime().Equal(st.ModTime())
	if ct := diskindex.FileChangeTime(st); !meta.ChangeTime().IsZero() && !ct.IsZero() && !meta.ChangeTime().Equal(ct) {
		same = false
	}
	if exact && !same {
		return branchRecord{}, false
	}
	fits := func(rec branchRecord) bool {
		if len(meta.Tag()) != 1 || meta.Tag()[0] != branchRecordVersion || meta.Inode() != inode(st) ||
			st.Size() < meta.Size() || st.Size() == meta.Size() && !same {
			return false
		}
		if rec.lines < 1 || rec.lines > len(starts) || rec.lines < len(starts) && starts[rec.lines] != rec.end ||
			rec.lines == len(starts) && lastNL != rec.end {
			return false
		}
		sample, ok := diskindex.Sample(fh, meta.Size())
		if !ok || sample != meta.Sample() {
			return false
		}
		check, ok := checksumAt(fh, rec.end)
		return ok && check == rec.check
	}
	rec, ok := decodeBranchRecord(payload)
	if !ok || !fits(rec) {
		store.DeleteRecord(branchRecordKind, f.Path)
		return branchRecord{}, false
	}
	return rec, true
}

// restoreBranches adds the kept records of lines 1..f.base to the tree of a window just opened, as parsing back to
// the first line would, and says whether they hide items of the window. Callers hold f.mu.
func (f *File) restoreBranches(rec branchRecord) (hid bool) {
	if rec.lines < f.base || f.tree == nil {
		return false
	}
	f.tree.prepend(rec.recs[:recsThrough(rec.recs, f.base)])
	f.tree.flips = nil
	f.treeWhole, f.branchesEnd = true, rec.end
	n := len(f.items)
	f.items = withoutLines(f.items, f.tree.hidden)
	f.tree.syncWithdrawn(f.items)
	if len(f.items) != n {
		f.itemIdx().dirty = true
	}
	return len(f.items) != n
}

func encodeBranchRecord(rec branchRecord) []byte {
	var e diskEnc
	e.u8(branchRecordVersion)
	e.i64(int64(rec.lines))
	e.i64(rec.end)
	e.u32(rec.check)
	e.u32(uint32(len(rec.recs)))
	for _, r := range rec.recs {
		e.treeRec(r)
	}
	return e.b
}

func decodeBranchRecord(b []byte) (branchRecord, bool) {
	d := diskDec{b: b}
	if d.u8() != branchRecordVersion || d.err {
		return branchRecord{}, false
	}
	rec := branchRecord{lines: int(d.i64()), end: d.i64(), check: d.u32()}
	n := int(d.u32())
	if d.err || n < 0 || n > len(b) {
		return branchRecord{}, false
	}
	rec.recs = make([]treeRec, 0, n)
	for range n {
		r := d.treeRec()
		if d.err || len(rec.recs) > 0 && r.seq < rec.recs[len(rec.recs)-1].seq {
			return branchRecord{}, false
		}
		rec.recs = append(rec.recs, r)
	}
	return rec, d.at == len(b)
}
