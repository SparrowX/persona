package assistant

import (
	"encoding/json"
	"strings"
)

// IsSyntheticSegmentMsgID reports whether id was synthesized by the logical
// conversation queue solely to track segment delivery and reconciliation; it
// must never be forwarded to runtimes or tagged onto transcript lines as an
// owner-authored client_msg_id.
func IsSyntheticSegmentMsgID(id string) bool {
	return strings.HasPrefix(id, "segment-once:") || strings.HasPrefix(id, "segment-input:")
}

// SegmentEpochParam reads an optional epoch parameter; anything but a positive
// whole number is none.
func SegmentEpochParam(v any) int64 {
	switch n := v.(type) {
	case float64:
		if n > 0 && n == float64(int64(n)) {
			return int64(n)
		}
	case json.Number:
		if i, err := n.Int64(); err == nil && i > 0 {
			return i
		}
	}
	return 0
}
