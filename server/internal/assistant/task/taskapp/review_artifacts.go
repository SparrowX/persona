package taskapp

import (
	"encoding/hex"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// CleanCriterionArtifacts preserves checked revisions and never accepts caller-supplied live facts.
// bindPR validates the PR URL and fills a missing head from existing observations.
// linkedMachine confirms whether a file or image belongs to a current task agent.
//
// defaultMachine is the verified machine of the caller reporting the evidence. A file or image that
// omits machine_id is attributed to it before the same linkedMachine check runs; the check is never
// skipped, so a supervisor/conversation machine that is not an active task agent is rejected. An
// empty defaultMachine means no caller machine is available, so a missing machine_id is rejected.
// An explicitly supplied other machine is never overwritten or trusted.
func CleanCriterionArtifacts(input []assistantwire.CriterionArtifact, defaultMachine wireids.MachineID, bindPR func(*assistantwire.CriterionArtifact) error, linkedMachine func(wireids.MachineID) bool) ([]assistantwire.CriterionArtifact, error) {
	return CleanCriterionArtifactsWithBase(input, defaultMachine, "", bindPR, linkedMachine)
}

// ResolveAgentArtifactBase returns the unique, verified non-root workspace directory of the active
// calling agent (callerMachine, callerSession), or "" when no unique safe anchor is available.
func ResolveAgentArtifactBase(callerMachine, callerSession string, count int, agent func(i int) (machine, session, cwd string, active bool)) string {
	if callerMachine == "" || callerSession == "" || agent == nil {
		return ""
	}
	var anchor string
	for i := range count {
		m, s, cwd, active := agent(i)
		if !active || m != callerMachine || s != callerSession {
			continue
		}
		cwd = strings.TrimSpace(cwd)
		if !proto.NodeAbs(cwd) || hasArtifactControlChar(cwd) || isArtifactRootDir(cwd) {
			return ""
		}
		clean := proto.NodeClean(cwd)
		if anchor != "" && proto.NodeKey(anchor) != proto.NodeKey(clean) {
			return "" // ambiguous active workspaces for the same session
		}
		anchor = clean
	}
	return anchor
}

// CleanCriterionArtifactsWithBase validates criterion artifacts and, when baseDir is a verified
// non-root workspace anchor on defaultMachine, safely resolves clean relative file/image paths
// strictly inside baseDir while rejecting parent traversal (".."), "~", drive-relative, control
// characters, cross-machine relative paths, and unanchored relative paths.
func CleanCriterionArtifactsWithBase(input []assistantwire.CriterionArtifact, defaultMachine wireids.MachineID, baseDir string, bindPR func(*assistantwire.CriterionArtifact) error, linkedMachine func(wireids.MachineID) bool) ([]assistantwire.CriterionArtifact, error) {
	if len(input) > 8 {
		return nil, fmt.Errorf("artifacts: at most 8 per criterion")
	}
	out := slices.Clone(input)
	for j := range out {
		a := &out[j]
		loc := fmt.Sprintf("artifacts[%d]", j)
		a.Kind = assistantwire.CriterionArtifactKind(strings.ToLower(strings.TrimSpace(string(a.Kind))))
		if !a.Kind.Valid() {
			return nil, fmt.Errorf(`%s: unknown artifact kind %q (must be pr, file, image, url or deploy)`, loc, a.Kind)
		}
		a.Label = strings.TrimSpace(a.Label)
		if len(a.Label) > 200 || len(a.URL) > 2048 || len(a.Path) > 4096 || len(a.HeadOid) > 128 || len(a.Build) > 256 {
			return nil, fmt.Errorf("%s (%s): field too long", loc, a.Kind)
		}
		a.CurrentBuild, a.Stale = "", false
		a.CurrentHeadOid, a.ObservedState, a.ObservedAt, a.VersionChangedAt = "", "", "", ""
		if a.URL != "" {
			u, err := url.Parse(a.URL)
			if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
				return nil, fmt.Errorf(`%s (%s): safe HTTP(S) URL required in "url" (for example, "https://example.com")`, loc, a.Kind)
			}
		}
		switch a.Kind {
		case assistantwire.CriterionArtifactKindPr:
			if err := bindPR(a); err != nil {
				return nil, fmt.Errorf("%s (%s): %w", loc, a.Kind, err)
			}
		case assistantwire.CriterionArtifactKindFile, assistantwire.CriterionArtifactKindImage:
			a.MachineID = wireids.MachineID(strings.TrimSpace(string(a.MachineID)))
			if hasArtifactControlChar(a.Path) {
				return nil, fmt.Errorf(`%s (%s): absolute file path required in "path" (control characters are not allowed; for example, "/tmp/report.png")`, loc, a.Kind)
			}
			if !proto.NodeAbs(a.Path) {
				resolved, unsafeRel, ok := resolveAnchoredArtifactPath(a.Path, baseDir, a.MachineID, defaultMachine)
				if !ok {
					if unsafeRel {
						return nil, fmt.Errorf(`%s (%s): absolute file path required in "path" (relative paths with "..", "~", or invalid segments are rejected; pass a full path such as "/tmp/report.png")`, loc, a.Kind)
					}
					return nil, fmt.Errorf(`%s (%s): absolute file path required in "path" (for example, "/tmp/report.png"; relative paths are only allowed when "machine_id" is omitted and an active workspace exists on the same machine)`, loc, a.Kind)
				}
				if len(resolved) > 4096 {
					return nil, fmt.Errorf("%s (%s): field too long", loc, a.Kind)
				}
				a.Path = resolved
			}
			if a.MachineID == "" {
				if defaultMachine == "" {
					return nil, fmt.Errorf(`%s (%s): "machine_id" is required and no calling task machine is available`, loc, a.Kind)
				}
				a.MachineID = defaultMachine
			}
			if !linkedMachine(a.MachineID) {
				return nil, fmt.Errorf(`%s (%s): "machine_id" is not linked to this task`, loc, a.Kind)
			}
		case assistantwire.CriterionArtifactKindURL:
			if a.URL == "" {
				return nil, fmt.Errorf(`%s (%s): URL required in "url" (for example, "https://example.com")`, loc, a.Kind)
			}
		case assistantwire.CriterionArtifactKindDeploy:
			if a.HeadOid != "" {
				if _, err := hex.DecodeString(a.HeadOid); len(a.HeadOid) != 40 || err != nil {
					return nil, fmt.Errorf(`%s (%s): checked deployment commit must be a 40-character hex SHA in "head_oid"`, loc, a.Kind)
				}
			}
			a.HeadOid = strings.ToLower(a.HeadOid)
			if strings.TrimSpace(a.Build) == "" {
				return nil, fmt.Errorf(`%s (%s): checked deployment build required: set the "build" field (for example, {"kind":"deploy","build":"<version>"})`, loc, a.Kind)
			}
		}
	}
	return out, nil
}

func resolveAnchoredArtifactPath(raw, baseDir string, targetMachine, defaultMachine wireids.MachineID) (resolved string, unsafeRel bool, ok bool) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", false, false
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, `\`) || strings.HasPrefix(p, "~") || (len(p) >= 2 && p[1] == ':') {
		return "", true, false
	}
	// Only implicit same-machine artifacts (machine_id omitted) may resolve workspace-relative paths.
	// Explicit machine_id always requires an absolute path so callers cannot bypass local symlink checks.
	if defaultMachine == "" || strings.TrimSpace(string(targetMachine)) != "" {
		return "", false, false
	}
	baseDir = strings.TrimSpace(baseDir)
	if baseDir == "" || !proto.NodeAbs(baseDir) || hasArtifactControlChar(baseDir) || isArtifactRootDir(baseDir) {
		return "", false, false
	}
	winBase := proto.WindowsPath(baseDir)
	if !winBase && strings.Contains(p, `\`) {
		return "", true, false
	}
	normalized := p
	if winBase {
		normalized = strings.ReplaceAll(normalized, `\`, "/")
	}
	var segs []string
	for _, seg := range strings.Split(normalized, "/") {
		switch seg {
		case "", ".":
			continue
		case "..":
			return "", true, false
		default:
			segs = append(segs, seg)
		}
	}
	if len(segs) == 0 {
		return "", true, false
	}
	cleanBase := proto.NodeClean(baseDir)
	joined := proto.NodeJoin(cleanBase, strings.Join(segs, "/"))
	if !artifactPathStrictlyInside(cleanBase, joined) {
		return "", true, false
	}
	return joined, false, true
}

func hasArtifactControlChar(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func isArtifactRootDir(dir string) bool {
	clean := proto.NodeClean(strings.TrimSpace(dir))
	if clean == "/" || clean == "." || clean == "" {
		return true
	}
	if proto.WindowsPath(clean) {
		if len(clean) == 3 && clean[1] == ':' && clean[2] == '\\' {
			return true
		}
		if rest, ok := strings.CutPrefix(clean, `\\`); ok && strings.Count(rest, `\`) <= 1 {
			return true
		}
	}
	return false
}

func artifactPathStrictlyInside(cleanBase, candidate string) bool {
	baseKey := proto.NodeKey(cleanBase)
	candKey := proto.NodeKey(candidate)
	sep := "/"
	if proto.WindowsPath(cleanBase) {
		sep = `\`
	}
	prefix := strings.TrimRight(baseKey, sep) + sep
	return strings.HasPrefix(candKey, prefix) && len(candKey) > len(prefix)
}
