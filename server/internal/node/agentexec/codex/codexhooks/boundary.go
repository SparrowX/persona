package codexhooks

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// BoundaryMatcher is the built-in tool matcher the Persona write-boundary hook
// is installed for.
const BoundaryMatcher = "^(Bash|apply_patch)$"

// BoundaryArgs builds the Codex CLI -c flag that declares the session-scoped
// pre-tool write-boundary hook. Codex 0.177.4 only lists this as sessionFlags
// before thread creation with -c.
func BoundaryArgs(command string) []string {
	quoted, _ := json.Marshal(command)
	return []string{"-c", "hooks.PreToolUse=[{matcher=" +
		`"` + BoundaryMatcher + `",hooks=[{type="command",command=` + string(quoted) +
		`,onFailure="block",timeout=` + strconv.Itoa(nodeclient.CodexBoundaryTimeoutSeconds) + "}]}]"}
}

// BoundaryHookMatch is the attested metadata of Persona's pre-tool write-boundary
// hook from Codex's hooks/list response. Fields remain unexported to satisfy the
// library layer rules.
type BoundaryHookMatch struct {
	key         string
	currentHash string
	trustStatus string
}

// Key returns the hook key used in hooks.state trust entries.
func (m BoundaryHookMatch) Key() string { return m.key }

// CurrentHash returns the sha256 digest attested by Codex.
func (m BoundaryHookMatch) CurrentHash() string { return m.currentHash }

// TrustStatus returns the hook's reported trust status.
func (m BoundaryHookMatch) TrustStatus() string { return m.trustStatus }

// BoundaryTrustConfig returns the thread/start hooks.state entry trusting m.
func BoundaryTrustConfig(m BoundaryHookMatch) map[string]map[string]string {
	return map[string]map[string]string{m.key: {
		"trusted_hash": m.currentHash,
	}}
}

type boundaryHookWire struct {
	Key         string
	EventName   string
	Matcher     string
	HandlerType string
	Command     string
	CurrentHash string
	TrustStatus string
	Source      string
	Async       bool
	Enabled     bool
	TimeoutSec  int
}

// VerifyListedBoundaryHook parses a hooks/list response payload and verifies
// that Persona's session-scoped write-boundary hook is loaded with exact
// metadata and, when forThread is true, no other active synchronous hook can
// rewrite checked commands or patches.
func VerifyListedBoundaryHook(raw json.RawMessage, wantCommand string, forThread bool) (BoundaryHookMatch, error) {
	var listed struct {
		Data []struct{ Hooks []boundaryHookWire }
	}
	if err := json.Unmarshal(raw, &listed); err != nil {
		return BoundaryHookMatch{}, errors.New("Codex could not verify the main conversation write hook")
	}
	var match BoundaryHookMatch
	for _, entry := range listed.Data {
		for _, hook := range entry.Hooks {
			if hook.Command != wantCommand {
				if forThread && CanRewriteBoundaryTool(hook.Enabled, hook.Async, hook.EventName, hook.TrustStatus, hook.Matcher) {
					return BoundaryHookMatch{}, errors.New("another active Codex hook can rewrite commands or patches in the main conversation")
				}
				continue
			}
			if match.key != "" || hook.Key == "" || hook.Source != "sessionFlags" || hook.EventName != "preToolUse" ||
				hook.Matcher != BoundaryMatcher || hook.HandlerType != "command" || hook.Async || !hook.Enabled ||
				hook.TimeoutSec != nodeclient.CodexBoundaryTimeoutSeconds || !strings.HasPrefix(hook.CurrentHash, "sha256:") {
				return BoundaryHookMatch{}, errors.New("Codex returned unexpected metadata for the main conversation write hook")
			}
			match = BoundaryHookMatch{
				key:         hook.Key,
				currentHash: hook.CurrentHash,
				trustStatus: hook.TrustStatus,
			}
		}
	}
	if match.key == "" {
		return BoundaryHookMatch{}, errors.New("Codex did not load the main conversation write hook; restart the local conversation after enabling it")
	}
	return match, nil
}

// AttestBoundaryHook checks that the thread's matched write-boundary hook keeps
// the expected startup digest and is trusted or managed by Codex.
func AttestBoundaryHook(m BoundaryHookMatch, expectedHash string) error {
	if m.currentHash != expectedHash || (m.trustStatus != "trusted" && m.trustStatus != "managed") {
		return errors.New("Codex did not attest the main conversation write hook as trusted")
	}
	return nil
}

// boundaryToolAliases are the built-in tool names a native synchronous hook can
// rewrite. Scope attestation to these aliases and leave unrelated or
// asynchronous observation hooks alone.
var boundaryToolAliases = []string{"Bash", "apply_patch", "Edit", "Write"}

// CanRewriteBoundaryTool reports whether a listed hook is a synchronous
// pre-tool hook that is trusted and may rewrite a checked command or patch.
func CanRewriteBoundaryTool(enabled, async bool, eventName, trustStatus, matcher string) bool {
	if !enabled || async || eventName != "preToolUse" || trustStatus == "untrusted" || trustStatus == "modified" {
		return false
	}
	if matcher == "" {
		return true
	}
	re, err := regexp.Compile(matcher)
	return err != nil || slices.ContainsFunc(boundaryToolAliases, re.MatchString)
}

// PatchPaths returns the write targets named by a Codex apply_patch envelope.
// Only Codex patch headers can name a write target. Diff body lines carry a
// context/add/delete prefix, and a move has a second path. An unrecognized
// envelope has no verified targets and is checked as such.
func PatchPaths(patch string) []string {
	patch = strings.TrimSpace(patch)
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return []string{}
	}
	var paths []string
	for _, line := range lines[1 : len(lines)-1] {
		if !strings.HasPrefix(line, "***") {
			continue
		}
		if line == "*** End of File" {
			continue
		}
		for _, header := range []string{"*** Add File: ", "*** Delete File: ", "*** Update File: ", "*** Move to: "} {
			if path, ok := strings.CutPrefix(line, header); ok && path != "" && strings.TrimSpace(path) == path {
				paths = append(paths, path)
				goto nextLine
			}
		}
		return []string{}
	nextLine:
	}
	if paths == nil {
		return []string{}
	}
	return paths
}
