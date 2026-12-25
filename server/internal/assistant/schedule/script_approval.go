package schedule

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/proto"
)

// scriptScope comes from the manager's validated schedule and consumer
// registration. A client cannot supply a grant or choose a consumer by URL.
type scriptScope struct {
	Manager     string
	TaskID      string
	Definition  string
	Generation  uint64
	Owner       string
	Consumer    string
	AllowManual bool
	// Omit the zero value so existing reviewed bytes and grants remain valid.
	EventSource string `json:",omitempty"`
	Program     proto.ScheduledScript
}

func (s scriptScope) valid() bool {
	for _, id := range []string{s.Manager, s.TaskID, s.Definition, s.Owner, s.Consumer} {
		if !utf8.ValidString(id) || len(id) > 512 || strings.ContainsRune(id, 0) || strings.TrimSpace(id) != id {
			return false
		}
	}
	if s.Manager == "" || s.TaskID == "" || s.Definition == "" || s.Generation == 0 || !s.Program.Valid() {
		return false
	}
	if s.EventSource != "" && (s.Program.Output != proto.ScriptJSON || !proto.ValidScriptEventSource(s.EventSource)) {
		return false
	}
	if s.Program.Output == proto.ScriptExitOnly {
		return s.Consumer == "" && s.Owner == ""
	}
	return s.Owner != "" && s.Consumer != ""
}

// A challenge retains the exact bytes shown for this one pending interaction.
// Only the manager's own resolution path may call approve with a card response.
type scriptChallenge struct {
	card    string
	expires time.Time
	review  []byte
}

func prepareScriptReview(scope scriptScope, card string, expires time.Time) (scriptChallenge, bool) {
	if !scope.valid() || card == "" || expires.IsZero() {
		return scriptChallenge{}, false
	}
	review, err := json.Marshal(scope)
	if err != nil {
		return scriptChallenge{}, false
	}
	return scriptChallenge{card: card, expires: expires, review: review}, true
}

type scriptGrant struct{ approved [sha256.Size]byte }

func (g scriptGrant) hex() string {
	return hex.EncodeToString(g.approved[:])
}

func parseScriptGrant(digest string) (scriptGrant, bool) {
	raw, err := hex.DecodeString(strings.TrimSpace(digest))
	if err != nil || len(raw) != sha256.Size || strings.ToLower(strings.TrimSpace(digest)) != digest {
		return scriptGrant{}, false
	}
	var g scriptGrant
	copy(g.approved[:], raw)
	return g, true
}

func (c scriptChallenge) approve(card string, answer proto.Resolution, now time.Time) (scriptGrant, bool) {
	if c.card == "" || card != c.card || now.IsZero() || !now.Before(c.expires) || len(c.review) == 0 ||
		!answer.UserAllowed() || answer.Pending || answer.Remembered || answer.Always || answer.AlwaysAllow != nil ||
		answer.EditedText != "" || answer.EditedFrom != "" || answer.ApprovalID != "" {
		return scriptGrant{}, false
	}
	return scriptGrant{approved: sha256.Sum256(c.review)}, true
}

// Authorize an isolated copy so a caller cannot change argv after approval.
// The caller still checks the current owner and generation at dispatch.
func (g scriptGrant) program(scope scriptScope, machine string, capable, manual bool) (proto.ScheduledScript, bool) {
	if !capable || machine == "" || string(scope.Program.MachineID) != machine || manual && !scope.AllowManual {
		return proto.ScheduledScript{}, false
	}
	scope.Program.Args = slices.Clone(scope.Program.Args)
	if !g.matches(scope) {
		return proto.ScheduledScript{}, false
	}
	return scope.Program, true
}

// matches recomputes the canonical scope digest and compares it with the
// approved grant. It never exposes the digest to callers.
func (g scriptGrant) matches(scope scriptScope) bool {
	if !scope.valid() {
		return false
	}
	current, err := json.Marshal(scope)
	return err == nil && sha256.Sum256(current) == g.approved
}

var errInvalidScriptResult = errors.New("invalid scheduled script result")

// scriptArtifact validates only the transport envelope. The registered
// consumer validates the payload's schema and returns the durable receipt.
func scriptArtifact(output string, result proto.ScheduledScriptResult) (json.RawMessage, error) {
	if !result.Completed || result.ExitCode == nil || *result.ExitCode != 0 || result.Overflow || len(result.Stdout) > proto.ScriptOutputLimit {
		return nil, errInvalidScriptResult
	}
	if output == proto.ScriptExitOnly && len(result.Stdout) == 0 {
		return nil, nil
	}
	if output != proto.ScriptJSON || !utf8.Valid(result.Stdout) {
		return nil, errInvalidScriptResult
	}
	var envelope struct {
		Version int            `json:"version"`
		Payload jsontext.Value `json:"payload"`
	}
	if err := jsonv2.Unmarshal(result.Stdout, &envelope, jsonv2.RejectUnknownMembers(true)); err != nil || envelope.Version != 1 || envelope.Payload.Kind() != '{' {
		return nil, errInvalidScriptResult
	}
	// Validate nested values too. Decode numbers as float64 to reject overflows
	// while retaining the original bytes for the consumer's typed decoder.
	var obj map[string]any
	if err := jsonv2.Unmarshal(envelope.Payload, &obj); err != nil || len(obj) == 0 {
		return nil, errInvalidScriptResult
	}
	return json.RawMessage(bytes.Clone(envelope.Payload)), nil
}
