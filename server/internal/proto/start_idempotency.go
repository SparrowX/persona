package proto

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// StartIdempotencyKey identifies one new-Agent start on one computer. Its
// embedded issue time lets a computer reject old keys after pruning receipts.
type StartIdempotencyKey string

// ResumeIdempotencyKey identifies one promptless wake of an existing session.
type ResumeIdempotencyKey string

// ResumeRetrySafe recognizes guarded resume refusals where the node has not
// attempted to wake the session and the precondition may change.
func ResumeRetrySafe(code string, data json.RawMessage) bool {
	var refusal struct {
		Delivered string `json:"delivered"`
		Retryable bool   `json:"retryable"`
	}
	if json.Unmarshal(data, &refusal) != nil || refusal.Delivered != "none" {
		return false
	}
	return code == CodeStaleRoute || code == MachineUnhealthy || code == "resume_not_allowed" && refusal.Retryable
}

const (
	StartIdempotencyKeep        = 48 * time.Hour
	CodeStartIdempotencyExpired = "start_idempotency_expired"
	CodeStartOutcomeUnknown     = "start_outcome_unknown"
)

func NewStartIdempotencyKey(now time.Time) StartIdempotencyKey {
	return StartIdempotencyKey(fmt.Sprintf("%x-%s", now.Unix(), rand.Text()))
}

func (k StartIdempotencyKey) IssuedAt() (time.Time, error) {
	stamp, nonce, ok := strings.Cut(string(k), "-")
	if !ok || len(nonce) != 26 || strings.IndexFunc(nonce, func(r rune) bool {
		return !(r >= 'A' && r <= 'Z' || r >= '2' && r <= '7')
	}) != -1 {
		return time.Time{}, errors.New("invalid start idempotency key")
	}
	unix, err := strconv.ParseInt(stamp, 16, 64)
	if err != nil || unix <= 0 || strconv.FormatInt(unix, 16) != stamp {
		return time.Time{}, errors.New("invalid start idempotency key timestamp")
	}
	return time.Unix(unix, 0), nil
}

// KeyOfStart reads either spelling of a durable start identity sent to a node.
func KeyOfStart(params any) StartIdempotencyKey {
	var p struct {
		IdempotencyKey StartIdempotencyKey `json:"idempotency_key"`
		OpID           StartIdempotencyKey `json:"op_id"`
	}
	raw, _ := json.Marshal(params)
	_ = json.Unmarshal(raw, &p)
	if p.IdempotencyKey != "" {
		return p.IdempotencyKey
	}
	if _, err := p.OpID.IssuedAt(); err == nil {
		return p.OpID
	}
	return ""
}

// VisitorCodexRequest identifies the built-in launcher at the final connection check,
// including after a reconnect to a different node version.
func VisitorCodexRequest(params any) bool {
	if !ParamsHasVisitor(params) {
		return false
	}
	if m, ok := params.(map[string]any); ok {
		return m["launcher"] == "codex"
	}
	raw, _ := json.Marshal(params)
	var p struct {
		Launcher string `json:"launcher"`
	}
	return json.Unmarshal(raw, &p) == nil && p.Launcher == "codex"
}

// ParamsHasVisitor reports whether a node RPC params payload carries the manager-vouched visitor mark.
func ParamsHasVisitor(params any) bool {
	visitor, _, _ := visitorParams(params)
	return visitor
}

func visitorParams(params any) (visitor bool, bind, runtime string) {
	if m, ok := params.(map[string]any); ok {
		visitor, _ = m["visitor"].(bool)
		bind, _ = m["visitor_bind"].(string)
		runtime, _ = m["visitor_runtime"].(string)
		return visitor, bind, runtime
	}
	var fields struct {
		Visitor bool   `json:"visitor"`
		Bind    string `json:"visitor_bind"`
		Runtime string `json:"visitor_runtime"`
	}
	raw, err := json.Marshal(params)
	if err != nil || json.Unmarshal(raw, &fields) != nil {
		return false, "", ""
	}
	return fields.Visitor, fields.Bind, fields.Runtime
}

// MissingVisitorCapability checks the peer that will actually receive a
// request, including a replay after reconnect. Empty means it can proceed.
func MissingVisitorCapability(info NodeInfo, params any) string {
	has := func(capability string) bool {
		return info.Protocol > 0 && slices.Contains(info.Capabilities, capability)
	}
	isolation, binding, given := has(nodeproto.VisitorIsolation), has(nodeproto.VisitorBinding), has(nodeproto.VisitorGivenID)
	if isolation && binding && given {
		return ""
	}
	visitor, start, runtime := visitorParams(params)
	if !isolation && visitor {
		return nodeproto.VisitorIsolation
	}
	if !binding && start != "" {
		return nodeproto.VisitorBinding
	}
	if !given && runtime != "" {
		return nodeproto.VisitorGivenID
	}
	return ""
}
