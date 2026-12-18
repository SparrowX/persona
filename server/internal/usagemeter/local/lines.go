package local

import (
	"bytes"
	"io"
)

// WithLineAt calls fn with the line of size bytes at off in r (one ScanLines gave).
func WithLineAt(r io.ReaderAt, off, size int64, fn func([]byte)) {
	buf := make([]byte, size)
	if n, err := r.ReadAt(buf, off); int64(n) == size || err == nil {
		fn(bytes.TrimSpace(buf[:n]))
	}
}
