package supervisequeue

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
)

const undelivered = "undelivered|"

// DecisionHandoffKey is stable across restarts and language changes. The
// task and signal kind are supplied by the containing outbox slot.
func DecisionHandoffKey(askedAt time.Time) string {
	return undelivered + askedAt.UTC().Format(time.RFC3339Nano)
}

// IsDecisionHandoff distinguishes an original owner answer from ordinary
// idle stretches and other handoffs for the same task.
func IsDecisionHandoff(kind, key string, handoff bool) bool {
	return kind == "idle" && handoff && strings.HasPrefix(key, undelivered)
}

// HandoffFingerprint preserves the original digest receipt format, independent
// of the worker's transcript or rendered entry. The same key acknowledges an
// earlier delivery even after a restart before the answer's final write.
func HandoffFingerprint(todo, kind, key string) (string, string) {
	raw, _ := json.Marshal([]string{todo, kind, "handoff", key})
	sum := sha256.Sum256(raw)
	return string(raw), hex.EncodeToString(sum[:])
}
