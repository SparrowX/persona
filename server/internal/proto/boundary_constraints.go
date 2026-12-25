package proto

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// ParamBoundaryConstraints is the session.start wire parameter carrying
	// hub-validated, deterministically enforced task boundary constraints.
	ParamBoundaryConstraints = "boundary_constraints"

	// MaxBoundaryWritableRoots bounds the number of writable root paths allowed in BoundaryConstraints.
	MaxBoundaryWritableRoots = 16
	// MaxBoundaryDeniedTools bounds the number of explicit tool denials allowed in BoundaryConstraints.
	MaxBoundaryDeniedTools = 32
	maxBoundaryToolNameLen = 128
)

// BoundaryConstraints defines optional, deterministically enforced runtime restrictions
// attached to a planned task and enforced by node hooks and hub tool gates.
// Unlike free-text out_of_bounds (which is advisory prompt guidance only), every enabled
// constraint here is enforced fail-closed at runtime.
type BoundaryConstraints struct {
	NoFileWrites   bool     `json:"no_file_writes,omitempty"`
	NoGitPushMerge bool     `json:"no_git_push_merge,omitempty"`
	NoOutwardSend  bool     `json:"no_outward_send,omitempty"`
	WritableRoots  []string `json:"writable_roots,omitempty"`
	DeniedTools    []string `json:"denied_tools,omitempty"`
}

// Active reports whether b enables at least one runtime-enforced constraint.
func (b *BoundaryConstraints) Active() bool {
	if b == nil {
		return false
	}
	return b.NoFileWrites || b.NoGitPushMerge || b.NoOutwardSend || len(b.WritableRoots) > 0 || len(b.DeniedTools) > 0
}

// Clone returns a deep copy of b, or nil when b is inactive.
func (b *BoundaryConstraints) Clone() *BoundaryConstraints {
	if !b.Active() {
		return nil
	}
	cp := *b
	cp.WritableRoots = slices.Clone(b.WritableRoots)
	cp.DeniedTools = slices.Clone(b.DeniedTools)
	return &cp
}

// Equal reports whether b and other represent the same constraint set.
// Nil and zero-value constraints compare equal.
func (b *BoundaryConstraints) Equal(other *BoundaryConstraints) bool {
	if !b.Active() && !other.Active() {
		return true
	}
	if !b.Active() || !other.Active() {
		return false
	}
	return b.NoFileWrites == other.NoFileWrites &&
		b.NoGitPushMerge == other.NoGitPushMerge &&
		b.NoOutwardSend == other.NoOutwardSend &&
		slices.Equal(b.WritableRoots, other.WritableRoots) &&
		slices.Equal(b.DeniedTools, other.DeniedTools)
}

// Validate checks b for malformed or contradictory boundary rules without modifying b.
func (b *BoundaryConstraints) Validate() error {
	_, err := b.Normalize()
	return err
}

// Normalize validates and canonicalizes b. Inactive constraints normalize to (nil, nil)
// so wire payloads omit unset boundaries for full backward compatibility.
func (b *BoundaryConstraints) Normalize() (*BoundaryConstraints, error) {
	if !b.Active() {
		return nil, nil
	}
	if b.NoFileWrites && len(b.WritableRoots) > 0 {
		return nil, fmt.Errorf("boundary_constraints: writable_roots cannot be combined with no_file_writes")
	}
	if len(b.WritableRoots) > MaxBoundaryWritableRoots {
		return nil, fmt.Errorf("boundary_constraints: writable_roots accepts at most %d entries", MaxBoundaryWritableRoots)
	}
	if len(b.DeniedTools) > MaxBoundaryDeniedTools {
		return nil, fmt.Errorf("boundary_constraints: denied_tools accepts at most %d entries", MaxBoundaryDeniedTools)
	}

	var roots []string
	for _, raw := range b.WritableRoots {
		norm, err := normalizeBoundaryRoot(raw)
		if err != nil {
			return nil, err
		}
		roots = append(roots, norm)
	}
	if len(roots) > 0 {
		slices.Sort(roots)
		roots = slices.Compact(roots)
	}

	var tools []string
	for _, raw := range b.DeniedTools {
		norm, err := normalizeBoundaryToolName(raw)
		if err != nil {
			return nil, err
		}
		tools = append(tools, norm)
	}
	if len(tools) > 0 {
		slices.Sort(tools)
		tools = slices.Compact(tools)
	}

	out := &BoundaryConstraints{
		NoFileWrites:   b.NoFileWrites,
		NoGitPushMerge: b.NoGitPushMerge,
		NoOutwardSend:  b.NoOutwardSend,
		WritableRoots:  roots,
		DeniedTools:    tools,
	}
	if !out.Active() {
		return nil, nil
	}
	return out, nil
}

// SummaryLines returns deterministic, human-readable lines describing every active
// runtime-enforced constraint for handoff prompts and diagnostics.
func (b *BoundaryConstraints) SummaryLines() []string {
	if !b.Active() {
		return nil
	}
	var out []string
	if b.NoFileWrites {
		out = append(out, "no_file_writes: block file edits and writing shell commands")
	}
	if b.NoGitPushMerge {
		out = append(out, "no_git_push_merge: block git push and git/PR merge commands")
	}
	if b.NoOutwardSend {
		out = append(out, "no_outward_send: block outward-facing messages, emails, and external writes")
	}
	if len(b.WritableRoots) > 0 {
		out = append(out, "writable_roots: "+strings.Join(b.WritableRoots, ", "))
	}
	if len(b.DeniedTools) > 0 {
		out = append(out, "denied_tools: "+strings.Join(b.DeniedTools, ", "))
	}
	return out
}

// MergeBoundaryConstraints returns the monotonic lattice join (strictest combination) of a and b.
// It never weakens any enabled restriction; disjoint writable_roots fail closed to NoFileWrites.
func MergeBoundaryConstraints(a, b *BoundaryConstraints) *BoundaryConstraints {
	if !a.Active() {
		return b.Clone()
	}
	if !b.Active() {
		return a.Clone()
	}
	out := &BoundaryConstraints{
		NoFileWrites:   a.NoFileWrites || b.NoFileWrites,
		NoGitPushMerge: a.NoGitPushMerge || b.NoGitPushMerge,
		NoOutwardSend:  a.NoOutwardSend || b.NoOutwardSend,
	}
	if len(a.DeniedTools) > 0 || len(b.DeniedTools) > 0 {
		tools := make([]string, 0, len(a.DeniedTools)+len(b.DeniedTools))
		for _, t := range a.DeniedTools {
			if norm, err := normalizeBoundaryToolName(t); err == nil {
				tools = append(tools, norm)
			}
		}
		for _, t := range b.DeniedTools {
			if norm, err := normalizeBoundaryToolName(t); err == nil {
				tools = append(tools, norm)
			}
		}
		slices.Sort(tools)
		out.DeniedTools = slices.Compact(tools)
	}
	if out.NoFileWrites {
		return out
	}
	switch {
	case len(a.WritableRoots) == 0:
		out.WritableRoots = slices.Clone(b.WritableRoots)
	case len(b.WritableRoots) == 0:
		out.WritableRoots = slices.Clone(a.WritableRoots)
	default:
		roots := intersectWritableRoots(a.WritableRoots, b.WritableRoots)
		if len(roots) == 0 {
			out.NoFileWrites = true
		} else {
			out.WritableRoots = roots
		}
	}
	return out
}

func intersectWritableRoots(a, b []string) []string {
	var out []string
	for _, ra := range a {
		for _, rb := range b {
			switch {
			case lexicalRootWithin(ra, rb):
				out = append(out, ra)
			case lexicalRootWithin(rb, ra):
				out = append(out, rb)
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	out = slices.Compact(out)
	// Remove redundant child entries already covered by an ancestor in out?
	// Keep all minimal intersection elements; deduplicating exact matches preserves exact set.
	return out
}

func lexicalRootWithin(child, parent string) bool {
	if child == parent {
		return true
	}
	if parent == "." && !filepath.IsAbs(child) && !strings.HasPrefix(child, "~/") {
		return true
	}
	if strings.HasPrefix(child, "~/") && strings.HasPrefix(parent, "~/") {
		return strings.HasPrefix(child, parent+"/")
	}
	if filepath.IsAbs(child) && filepath.IsAbs(parent) {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if !filepath.IsAbs(child) && !filepath.IsAbs(parent) && !strings.HasPrefix(child, "~/") && !strings.HasPrefix(parent, "~/") {
		rel, err := filepath.Rel(parent, child)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return false
}

func normalizeBoundaryRoot(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("boundary_constraints: writable_roots entries must be non-empty")
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("boundary_constraints: writable_roots entry contains control characters")
	}
	if hasRawDotDotSegment(trimmed) {
		return "", fmt.Errorf("boundary_constraints: writable_roots entry %q must not contain '..'", trimmed)
	}
	if trimmed == "~" {
		return "", fmt.Errorf("boundary_constraints: writable_roots must not be bare '~'")
	}
	if rest, ok := strings.CutPrefix(trimmed, "~/"); ok {
		clean := filepath.Clean(rest)
		if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) ||
			filepath.IsAbs(clean) || filepath.VolumeName(clean) != "" || strings.HasPrefix(clean, "/") ||
			strings.HasPrefix(clean, string(filepath.Separator)) {
			return "", fmt.Errorf("boundary_constraints: invalid home-relative writable_root %q", trimmed)
		}
		return "~/" + filepath.ToSlash(clean), nil
	}
	if filepath.IsAbs(trimmed) {
		clean := filepath.Clean(trimmed)
		if clean == filepath.VolumeName(clean)+string(filepath.Separator) {
			return "", fmt.Errorf("boundary_constraints: writable_roots must not be filesystem root")
		}
		return clean, nil
	}
	if strings.ContainsRune(trimmed, '\\') {
		return "", fmt.Errorf("boundary_constraints: relative writable_root %q must use '/' separators", trimmed)
	}
	clean := filepath.Clean(trimmed)
	if clean == "." {
		return ".", nil
	}
	if !filepath.IsLocal(clean) {
		return "", fmt.Errorf("boundary_constraints: invalid relative writable_root %q", trimmed)
	}
	return filepath.ToSlash(clean), nil
}

func hasRawDotDotSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

func normalizeBoundaryToolName(raw string) (string, error) {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" {
		return "", fmt.Errorf("boundary_constraints: denied_tools entries must be non-empty")
	}
	if len(trimmed) > maxBoundaryToolNameLen {
		return "", fmt.Errorf("boundary_constraints: denied_tools entry %q exceeds %d bytes", trimmed, maxBoundaryToolNameLen)
	}
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		valid := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' || c == ':' || c == '/'
		if !valid {
			return "", fmt.Errorf("boundary_constraints: invalid denied_tools name %q", raw)
		}
	}
	return trimmed, nil
}
