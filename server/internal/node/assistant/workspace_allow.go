package assistant

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// workspaceConfigNames are the entries at the top of the directory that change what the conversation's own agent may do
// (its settings and hooks, its MCP servers, the repository's history): writing them still asks.
var workspaceConfigNames = []string{".claude", ".codex", ".agents", ".git", ".mcp.json"}

// realPath resolves p through symlinks as far as it exists (its longest existing ancestor), matching the node root's
// realPath helper so a path written through a symlink compares equal to its resolved spelling.
func realPath(p string) string {
	return localpath.ResolveExisting(p, filepath.EvalSymlinks)
}

// WorkspaceToolPath is the file or directory a file tool's call names: the file of Read, Edit, Write, MultiEdit and
// NotebookEdit, the directory Glob and Grep search. Returns "" for any other tool, or a relative path.
func WorkspaceToolPath(name string, input json.RawMessage) string {
	var a struct {
		FilePath     string `json:"file_path"`
		NotebookPath string `json:"notebook_path"`
		Path         string `json:"path"`
	}
	_ = json.Unmarshal(input, &a)
	var p string
	switch name {
	case "Read", "Edit", "Write", "MultiEdit", "NotebookEdit":
		p = a.FilePath
		if p == "" {
			p = a.NotebookPath
		}
	case "Glob", "Grep":
		p = a.Path
	}
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	return p
}

// InWorkspace reports whether path is inside dir, both as they resolve (realPath: the longest existing ancestor, so a
// file about to be written compares too), and not one of the directory's own configuration (workspaceConfigNames). A
// link inside dir that leads out of it is out of it. A path in another space than dir's (identity.SpaceAt) is not dir's
// either.
func InWorkspace(path, dir string) bool {
	if path == "" || dir == "" || !filepath.IsAbs(path) || !filepath.IsAbs(dir) {
		return false
	}
	path, dir = filepath.Clean(path), filepath.Clean(dir)
	rel, err := filepath.Rel(realPath(dir), realPath(path))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return false
	}
	if first, _, _ := strings.Cut(filepath.ToSlash(rel), "/"); slices.Contains(workspaceConfigNames, first) {
		return false
	}
	return identity.SpaceAt(path) == identity.SpaceAt(dir)
}

// HealthReportRules let a health conversation write the records of the reports uploaded to it (reports/,
// docs/assistant/health.md "checkup reports") without the phone asking each time; nil outside the health space, and
// for a path the comma-joined --allowedTools could not carry.
func HealthReportRules(cwd string) []string {
	if cwd == "" || identity.SpaceOf(cwd) != identity.SpaceHealth || strings.Contains(cwd, ",") {
		return nil
	}
	// Edit(path) covers Write too: Claude Code matches path rules on Read and Edit only. Claude Code names a file by
	// the directory as it resolved it (<target>/health/... for a ~/.persona that is a link): both spellings.
	rules := []string{"Edit(/" + filepath.Join(cwd, "reports") + "/**)"}
	if real := realPath(filepath.Clean(cwd)); real != filepath.Clean(cwd) && !strings.Contains(real, ",") {
		rules = append(rules, "Edit(/"+filepath.Join(real, "reports")+"/**)")
	}
	return rules
}
