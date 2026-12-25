package kb

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/prompts"
)

const (
	// tagItemBodyPreviewRunes is the complete normalized preview budget, including an ellipsis.
	tagItemBodyPreviewRunes = 500
	// tagItemBodyScanBytes bounds the raw JSON examined for one preview.
	tagItemBodyScanBytes = 64 << 10
)

// tagPreviewBuilder folds whitespace like strings.Fields followed by strings.Join, but retains at most 501 runes.
type tagPreviewBuilder struct {
	runes        []rune
	pendingSpace bool
}

func (b *tagPreviewBuilder) add(r rune) bool {
	if unicode.IsSpace(r) {
		if len(b.runes) > 0 {
			b.pendingSpace = true
		}
		return false
	}
	if b.pendingSpace {
		b.runes = append(b.runes, ' ')
		b.pendingSpace = false
		if len(b.runes) > tagItemBodyPreviewRunes {
			return true
		}
	}
	b.runes = append(b.runes, r)
	return len(b.runes) > tagItemBodyPreviewRunes
}

func (b *tagPreviewBuilder) result(scanTruncated bool) string {
	if len(b.runes) > tagItemBodyPreviewRunes {
		return string(b.runes[:tagItemBodyPreviewRunes-1]) + "…"
	}
	if scanTruncated && len(b.runes) > 0 {
		if len(b.runes) >= tagItemBodyPreviewRunes {
			return string(b.runes[:tagItemBodyPreviewRunes-1]) + "…"
		}
		return string(b.runes) + "…"
	}
	return string(b.runes)
}

func tagPreviewFromText(s string) string {
	var b tagPreviewBuilder
	for _, r := range s {
		if b.add(r) {
			break
		}
	}
	return b.result(false)
}

// tagPromptItem builds the model's view of one item. Only a row known to have body evidence opens the item file, and
// that read is bounded; the metadata-only row used for change detection remains untouched.
func (e *Engine) tagPromptItem(it *Item, key string, at time.Time, where string) prompts.KBItem {
	view := prompts.KBItem{
		Pinned:    it.Pinned,
		Key:       key,
		Kind:      it.Kind,
		Title:     it.Title,
		At:        at,
		Where:     where,
		Signals:   slices.Clone(it.Signals),
		BodyBytes: it.BodyBytes,
	}
	switch {
	case !it.contentOmitted:
		view.BodyPreview = tagPreviewFromText(it.Content)
	case e.Store != nil && (it.contentNonBlank || it.BodyBytes > 0):
		view.BodyPreview = e.Store.tagBodyPreview(it.Kind, it.ID)
	}
	return view
}

func (s *Store) tagBodyPreview(kind, id string) string {
	f, err := os.Open(filepath.Join(s.Dir, kind, SafeID(id)+".json"))
	if err != nil {
		return ""
	}
	defer f.Close()
	return tagPreviewFromJSON(f)
}

// tagPreviewFromJSON scans a stored item's top-level content string without decoding the whole JSON value.
func tagPreviewFromJSON(r io.Reader) string {
	limited := &io.LimitedReader{R: r, N: tagItemBodyScanBytes}
	br := bufio.NewReaderSize(limited, 4096)
	b, truncated := scanTagPreviewObject(br)
	return b.result(truncated)
}

func scanTagPreviewObject(r *bufio.Reader) (tagPreviewBuilder, bool) {
	var b tagPreviewBuilder
	if err := skipTagJSONSpace(r); err != nil {
		return b, false
	}
	if opening, err := r.ReadByte(); err != nil || opening != '{' {
		return b, false
	}
	for {
		if err := skipTagJSONSpace(r); err != nil {
			return b, false
		}
		key, err := readTagJSONKey(r)
		if err != nil {
			return b, false
		}
		if err := skipTagJSONSpace(r); err != nil {
			return b, false
		}
		if colon, err := r.ReadByte(); err != nil || colon != ':' {
			return b, false
		}
		if err := skipTagJSONSpace(r); err != nil {
			return b, false
		}
		if key == "content" {
			quote, err := r.ReadByte()
			if err != nil || quote != '"' {
				return b, true
			}
			truncated, err := scanTagPreviewString(r, &b)
			return b, truncated || err != nil
		}
		if err := skipTagJSONValue(r); err != nil {
			return b, false
		}
		if err := skipTagJSONSpace(r); err != nil {
			return b, false
		}
		separator, err := r.ReadByte()
		if err != nil || separator == '}' {
			return b, false
		}
		if separator != ',' {
			return b, false
		}
	}
}

func readTagJSONKey(r *bufio.Reader) (string, error) {
	opening, err := r.ReadByte()
	if err != nil || opening != '"' {
		return "", io.EOF
	}
	var raw [64]byte
	n := 0
	for {
		c, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		if c == '"' {
			return string(raw[:n]), nil
		}
		if c == '\\' {
			escaped, err := r.ReadByte()
			if err != nil {
				return "", err
			}
			if escaped == 'u' {
				var hex [4]byte
				if _, err := io.ReadFull(r, hex[:]); err != nil {
					return "", err
				}
			}
			c = '?'
		}
		if n < len(raw) {
			raw[n] = c
			n++
		}
	}
}

func skipTagJSONSpace(r *bufio.Reader) error {
	for {
		c, err := r.ReadByte()
		if err != nil {
			return err
		}
		switch c {
		case ' ', '\t', '\n', '\r':
			continue
		default:
			return r.UnreadByte()
		}
	}
}

// skipTagJSONValue skips one value before content. Stored items have a small prefix there, and the byte limit bounds
// even an unexpectedly large nested value.
func skipTagJSONValue(r *bufio.Reader) error {
	depth := 0
	inString, escaped := false, false
	for {
		c, err := r.ReadByte()
		if err != nil {
			return err
		}
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
				if depth == 0 {
					return nil
				}
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				_ = r.UnreadByte()
				return nil
			}
			depth--
			if depth == 0 {
				return nil
			}
		case ',':
			if depth == 0 {
				_ = r.UnreadByte()
				return nil
			}
		}
	}
}

func scanTagPreviewString(r *bufio.Reader, b *tagPreviewBuilder) (bool, error) {
	for {
		c, err := readTagJSONContentRune(r)
		if err == errTagPreviewStringEnd {
			return false, nil
		}
		if err != nil {
			return true, err
		}
		if b.add(c) {
			return true, nil
		}
	}
}

var errTagPreviewStringEnd = errors.New("end of JSON content string")

func readTagJSONContentRune(r *bufio.Reader) (rune, error) {
	c, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	if c == '"' {
		return 0, errTagPreviewStringEnd
	}
	if c != '\\' {
		if c < utf8.RuneSelf {
			return rune(c), nil
		}
		if err := r.UnreadByte(); err != nil {
			return 0, err
		}
		peek, peekErr := r.Peek(utf8.UTFMax)
		if peekErr != nil && len(peek) > 0 && !utf8.FullRune(peek) {
			return 0, io.EOF
		}
		decoded, _, err := r.ReadRune()
		return decoded, err
	}
	escaped, err := r.ReadByte()
	if err != nil {
		return 0, err
	}
	switch escaped {
	case '"', '\\', '/':
		return rune(escaped), nil
	case 'b':
		return '\b', nil
	case 'f':
		return '\f', nil
	case 'n':
		return '\n', nil
	case 'r':
		return '\r', nil
	case 't':
		return '\t', nil
	case 'u':
		var hex [4]byte
		if _, err := io.ReadFull(r, hex[:]); err != nil {
			return 0, err
		}
		first, ok := hex4(hex[:])
		if !ok {
			return utf8.RuneError, nil
		}
		if utf16.IsSurrogate(first) {
			if first >= 0xD800 && first <= 0xDBFF {
				pair, peekErr := r.Peek(6)
				if peekErr == nil && pair[0] == '\\' && pair[1] == 'u' {
					if second, ok := hex4(pair[2:]); ok && second >= 0xDC00 && second <= 0xDFFF {
						_, _ = r.Discard(6)
						return utf16.DecodeRune(first, second), nil
					}
				}
			}
			return utf8.RuneError, nil
		}
		return first, nil
	default:
		return utf8.RuneError, nil
	}
}
