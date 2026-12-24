package sessionusage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"hash"
	"io"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/transcript"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// File caches complete records for one transcript path. Concurrent readers see
// independent snapshots and never share parser state with other files.
type File struct {
	mu       sync.Mutex
	info     os.FileInfo
	boundary [sha256.Size]byte
	off      int64
	parser   tokenuse.Parser
	rows     []proto.SessionUsageRow
}

// Read resumes a growing plain file or rereads a replacement or compressed archive.
func (entry *File) Read(ctx context.Context, path string, parser func() tokenuse.Parser) ([]proto.SessionUsageRow, error) {
	entry.mu.Lock()
	defer entry.mu.Unlock()
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	if entry.info != nil && os.SameFile(st, entry.info) && st.Size() == entry.info.Size() && st.ModTime().Equal(entry.info.ModTime()) {
		return slices.Clone(entry.rows), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !os.SameFile(st, opened) {
		return nil, os.ErrInvalid
	}
	st = opened
	compressed := usagezst.IsZst(path)
	resume := entry.info != nil && !compressed && os.SameFile(st, entry.info) && st.Size() > entry.info.Size()
	prefix := prefixHash{ctx: ctx, h: sha256.New()}
	if resume {
		// A growing file can have been rewritten anywhere before the offset.
		// Validate the complete prefix without decoding any of its JSON again.
		if _, err := io.CopyN(&prefix, f, entry.off); err != nil {
			return nil, err
		}
		resume = prefix.complete == entry.boundary
	}
	if !resume {
		prefix.h.Reset()
		prefix.complete = [sha256.Size]byte{}
		entry.parser, entry.rows, entry.off = parser(), nil, 0
	}
	var reader io.Reader = io.NewSectionReader(f, entry.off, st.Size()-entry.off)
	var limited *io.LimitedReader
	if compressed {
		var closeReader func()
		reader, closeReader, err = usagezst.OpenFile(f)
		if err != nil {
			return nil, err
		}
		defer closeReader()
		limited = usagezst.LimitReader(reader, st.Size())
		reader = limited
	} else {
		reader = io.TeeReader(reader, &prefix)
	}
	consumed, err := usagemeterlocal.ScanLinesWithError(reader, func(line []byte, _, _ int64) bool {
		if ctx.Err() != nil {
			return false
		}
		entry.line(line)
		return true
	})
	if err == nil && limited != nil && limited.N == 0 {
		err = usagezst.ErrLimitExceeded
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		entry.info = nil
		return nil, err
	}
	entry.off += consumed
	entry.boundary = prefix.complete
	entry.info = st
	return slices.Clone(entry.rows), nil
}

// Keep the digest at the scanner's last complete line. An unfinished tail
// participates once it is completed, even when it spans multiple reads.
type prefixHash struct {
	ctx      context.Context
	h        hash.Hash
	complete [sha256.Size]byte
}

func (p *prefixHash) Write(data []byte) (int, error) {
	if err := p.ctx.Err(); err != nil {
		return 0, err
	}
	end := bytes.LastIndexByte(data, '\n') + 1
	if end > 0 {
		p.h.Write(data[:end])
		p.h.Sum(p.complete[:0])
	}
	p.h.Write(data[end:])
	return len(data), nil
}

func (f *File) line(line []byte) {
	r, ok := f.parser.Line(line)
	if !ok {
		return
	}
	if r.More {
		prev := &f.rows[len(f.rows)-1]
		prev.Input += r.Input
		prev.Output += r.Output
		prev.CacheRead += r.CacheRead
		prev.CacheWrite += r.CacheWrite
		prev.CacheWrite1h += r.CacheWrite1h
		prev.Fast = prev.Fast || r.Fast
		return
	}
	row := proto.SessionUsageRow{TokenUsage: transcript.ItemUsage(r.Model, r.Fast, r.Tokens)}
	if r.Key != "" {
		digest := sha256.Sum256([]byte(r.Key))
		row.ID = base64.RawURLEncoding.EncodeToString(digest[:16])
	}
	if r.TimeNanos != 0 {
		row.Day = time.Unix(0, r.TimeNanos).UTC().Format("2006-01-02")
	}
	f.rows = append(f.rows, row)
}
