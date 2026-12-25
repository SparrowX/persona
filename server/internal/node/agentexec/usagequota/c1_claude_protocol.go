package usagequota

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// Claude private-usage probe framing (#12412): the stream-json control protocol
// and the interactive login-shell script that launches the built-in `claude`
// launcher with the PERSONA usage markers. These are pure protocol/build pieces:
// they perform no process, filesystem or clock effect. The effectful process
// drivers live in the orchestrator leaf.

// claudeUsageBeginMarker brackets the probe's own output in the login shell.
const claudeUsageBeginMarker = "__PERSONA_CLAUDE_USAGE_BEGIN__"

// ClaudeUsageEndMarker closes the probe's framed output.
const ClaudeUsageEndMarker = "__PERSONA_CLAUDE_USAGE_END__"

// ErrClaudeControlUnsupported marks a control request the running CLI rejects as
// unsupported or unknown; the caller then falls back to `claude -p /usage`.
var ErrClaudeControlUnsupported = errors.New("claude control get_usage unsupported")

// claudeControlUnsupportedError carries the CLI's own rejection message while
// remaining detectable through ErrClaudeControlUnsupported.
type claudeControlUnsupportedError struct {
	message string
}

func (e *claudeControlUnsupportedError) Error() string {
	return ErrClaudeControlUnsupported.Error() + ": " + e.message
}

// Unwrap exposes ErrClaudeControlUnsupported for errors.Is.
func (e *claudeControlUnsupportedError) Unwrap() error { return ErrClaudeControlUnsupported }

// ClaudeControlRequest is one stream-json control request body. SkipBehaviors
// is only sent for get_usage, matching the wire payload of the control probe.
type ClaudeControlRequest struct {
	subtype       string
	skipBehaviors bool
}

// NewClaudeControlRequest builds a typed control request.
func NewClaudeControlRequest(subtype string, skipBehaviors bool) ClaudeControlRequest {
	return ClaudeControlRequest{subtype: subtype, skipBehaviors: skipBehaviors}
}

// Subtype is the control_request subtype.
func (r ClaudeControlRequest) Subtype() string { return r.subtype }

// SkipBehaviors reports whether the skip_behaviors flag is sent.
func (r ClaudeControlRequest) SkipBehaviors() bool { return r.skipBehaviors }

// claudeControlRequestPayload is the typed request object on the wire.
type claudeControlRequestPayload struct {
	Subtype       string `json:"subtype"`
	SkipBehaviors bool   `json:"skip_behaviors,omitempty"`
}

// claudeControlEnvelope is the typed control_request envelope.
type claudeControlEnvelope struct {
	Type      string                      `json:"type"`
	RequestID string                      `json:"request_id"`
	Request   claudeControlRequestPayload `json:"request"`
}

// SendClaudeControl writes one control_request and reads control_response lines
// until the response with reqID arrives. A CLI rejection that names the request
// unsupported/unknown/not supported wraps ErrClaudeControlUnsupported.
func SendClaudeControl(in io.Writer, reader *bufio.Reader, reqID string, req ClaudeControlRequest) (json.RawMessage, error) {
	request := claudeControlRequestPayload{Subtype: req.Subtype()}
	if req.SkipBehaviors() {
		request.SkipBehaviors = true
	}
	payload, err := json.Marshal(claudeControlEnvelope{
		Type:      "control_request",
		RequestID: reqID,
		Request:   request,
	})
	if err != nil {
		return nil, err
	}
	if _, err := in.Write(append(payload, '\n')); err != nil {
		return nil, err
	}
	for {
		line, readErr := reader.ReadBytes('\n')
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] == '{' {
			var env struct {
				Type     string `json:"type"`
				Response struct {
					Subtype   string          `json:"subtype"`
					RequestID string          `json:"request_id"`
					Response  json.RawMessage `json:"response"`
					Error     string          `json:"error"`
				} `json:"response"`
			}
			if json.Unmarshal(line, &env) == nil && env.Type == "control_response" && env.Response.RequestID == reqID {
				if env.Response.Subtype != "success" {
					msg := strings.ToLower(env.Response.Error)
					if strings.Contains(msg, "unsupported") || strings.Contains(msg, "unknown") || strings.Contains(msg, "not supported") {
						return nil, &claudeControlUnsupportedError{message: env.Response.Error}
					}
					return nil, errors.New(env.Response.Error)
				}
				return env.Response.Response, nil
			}
		}
		if readErr != nil {
			return nil, readErr
		}
	}
}

// ClaudeUsageShellScript builds the interactive login-shell command that runs
// the built-in `claude` launcher (matching shell functions, aliases, and PATH
// wrappers) with explicit CLAUDE_CONFIG_DIR handling and output framing markers.
// quotePath quotes configDir for the local shell; the node root supplies its
// platform-aware scriptPath port.
func ClaudeUsageShellScript(configDir string, withEndMarker bool, quotePath func(string) string) string {
	var b strings.Builder
	b.WriteString("builtin printf '\\n" + claudeUsageBeginMarker + "\\n'; ")
	if configDir == "" {
		b.WriteString("unset CLAUDE_CONFIG_DIR; ")
	} else {
		b.WriteString("export CLAUDE_CONFIG_DIR=" + quotePath(configDir) + "; ")
	}
	b.WriteString(`claude "$@"`)
	if withEndMarker {
		b.WriteString("; __persona_rc=$?; builtin printf '\\n" + ClaudeUsageEndMarker + "\\n'; exit $__persona_rc")
	}
	return b.String()
}
