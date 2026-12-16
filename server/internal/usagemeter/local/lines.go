package local

import (
	"bytes"
	"errors"
	"io"
	"sync"
)

// WithLineAt calls fn with the line of size bytes at off in r (one ScanLines gave).
func WithLineAt(r io.ReaderAt, off, size int64, fn func([]byte)) {
	buf := make([]byte, size)
	if n, err := r.ReadAt(buf, off); int64(n) == size || err == nil {
		fn(bytes.TrimSpace(buf[:n]))
	}
}

// backChunk is how much EachLineBack reads at a time (more for a line that does not fit).
const backChunk = 64 << 10

// backBufs are EachLineBack's buffers; one grown past backBufKeep for a long line is not kept.
var backBufs = sync.Pool{New: func() any { b := make([]byte, 0, 2*backChunk); return &b }}

const backBufKeep = 1 << 20

// EachLineBack calls fn for the complete lines of [lo, hi) in r, the last one first, until fn returns false, and
// returns where the complete lines end: just past the last newline (lo when there is none). What follows it is a line
// still being written, as ScanLines leaves it. lo must be where a line starts. Lines of maxLine bytes or more (with
// their newline) are skipped, as ScanLines skips them. A read error ends it early.
func EachLineBack(r io.ReaderAt, lo, hi int64, maxLine int, fn func([]byte) bool) int64 {
	return EachLineBackAt(r, lo, hi, maxLine, func(line []byte, _ int64) bool { return fn(line) })
}

// EachLineBackAt also gives the byte offset where the complete line starts.
func EachLineBackAt(r io.ReaderAt, lo, hi int64, maxLine int, fn func([]byte, int64) bool) int64 {
	bp := backBufs.Get().(*[]byte)
	buf := (*bp)[:0]
	defer func() {
		if cap(buf) <= backBufKeep {
			*bp = buf[:0]
			backBufs.Put(bp)
		}
	}()
	end := int64(-1)  // found with the last newline
	pos := hi         // [lo, pos) is not read yet; buf holds [pos, pos+len(buf)): the end of a line starting earlier
	skipping := false // that line is too long: its bytes are dropped until its start is found
	for pos > lo {
		n := min(max(int64(backChunk), int64(len(buf))), pos-lo) // at least double what is held
		carry := len(buf)
		if need := int(n) + carry; cap(buf) < need {
			grown := make([]byte, need)
			copy(grown[n:], buf)
			buf = grown
		} else {
			buf = buf[:need]
			copy(buf[n:], buf[:carry])
		}
		got, err := r.ReadAt(buf[:n], pos-n)
		if err != nil && !errors.Is(err, io.EOF) {
			return max(end, lo)
		}
		if got < int(n) {
			if carry > 0 || end >= 0 || skipping {
				return max(end, lo)
			}
			buf = buf[:got]
		}
		pos -= n
		data := buf
		for {
			k := bytes.LastIndexByte(data, '\n')
			if k < 0 {
				break
			}
			line := data[k+1:]
			switch {
			case end < 0:
				end = pos + int64(k) + 1 // what follows is a line still being written
			case skipping || len(line)+1 > maxLine:
			case !fn(bytes.TrimSpace(line), pos+int64(k)+1):
				return end
			}
			skipping = false
			data = data[:k]
		}
		buf = data
		if len(buf)+1 > maxLine {
			skipping, buf = true, buf[:0]
		}
	}
	if end < 0 {
		return lo
	}
	if !skipping { // the range's first line
		fn(bytes.TrimSpace(buf), lo)
	}
	return end
}
