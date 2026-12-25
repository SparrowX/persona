// Package httpstatus recognizes HTTP error codes in unstructured provider messages.
// It is independent of modelretry policy so wire contracts can use the same scanner.
//
//persona:layer contract
package httpstatus

import (
	"iter"
	"slices"
	"strings"
)

// Has reports whether any of codes appears as an HTTP error status.
func Has(text string, codes ...string) bool {
	for _, code := range Codes(text) {
		if slices.Contains(codes, code) {
			return true
		}
	}
	return false
}

// ClientError reports a 4xx other than throttling (429).
func ClientError(text string) bool {
	for _, code := range Codes(text) {
		if code[0] == '4' && code != "429" {
			return true
		}
	}
	return false
}

// ServerError reports any 5xx.
func ServerError(text string) bool {
	for _, code := range Codes(text) {
		if code[0] == '5' {
			return true
		}
	}
	return false
}

// Codes yields the byte offset and value of each 4xx or 5xx token. Keep the
// boundaries narrow to exclude paths, ports, timestamps and IDs. Skip only
// the stream number: the same message can also contain a real status.
func Codes(text string) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		for i := 0; i+3 <= len(text); i++ {
			if (text[i] != '4' && text[i] != '5') || !digit(text[i+1]) || !digit(text[i+2]) {
				continue
			}
			if !bounded(text[:i], text[i+3:]) {
				continue
			}
			if !streamID(text[:i]) && !yield(i, text[i:i+3]) {
				return
			}
		}
	}
}

func digit(b byte) bool { return b >= '0' && b <= '9' }

// streamID recognizes stream ID 403, stream_id=403, stream-id: 403 and JSON keys.
func streamID(prefix string) bool {
	p := strings.TrimRight(prefix, space+":=\"'([")
	if len(p) < 2 || !strings.EqualFold(p[len(p)-2:], "id") {
		return false
	}
	p = strings.TrimRight(p[:len(p)-2], space+"_-")
	return len(p) >= 6 && strings.EqualFold(p[len(p)-6:], "stream")
}

const space = " \t\r\n"

func bounded(before, after string) bool {
	// JSON status fields can contain a quoted decimal value.
	if strings.HasSuffix(before, `"`) && strings.HasPrefix(after, `"`) {
		before = strings.TrimRight(before[:len(before)-1], space)
		if !strings.HasSuffix(before, `":`) {
			return false
		}
		after = after[1:]
	}
	if n := len(before); n > 0 && !strings.ContainsRune(space+"([=", rune(before[n-1])) {
		if before[n-1] != ':' || !statusLabel(before[:n-1]) {
			return false
		}
	}
	if len(after) == 0 || strings.ContainsRune(space+")],;}", rune(after[0])) {
		return true
	}
	return (after[0] == ':' || after[0] == '.') && (len(after) == 1 || strings.ContainsRune(space, rune(after[1])))
}

// A colon alone is ambiguous (host:port, file:line, timestamps).
func statusLabel(s string) bool {
	if strings.HasSuffix(s, `"`) {
		return true
	}
	for _, label := range []string{"http", "status", "code", "error", "upstream"} {
		i := len(s) - len(label)
		if i >= 0 && (i == 0 || strings.ContainsRune(space+"([", rune(s[i-1]))) && strings.EqualFold(s[i:], label) {
			return true
		}
	}
	return false
}
