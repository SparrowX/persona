package readonlycmd

import (
	"encoding/json"
	"path/filepath"
)

// WithinPhysicalRoot reports whether child is the same directory as root or a
// physical descendant of it. Both paths are resolved through symlinks first,
// so a symlink that points outside root is not treated as inside. The check is
// purely lexical on the resolved paths and never follows a missing leaf.
//
// It aligns the card placement root (the conversation launch directory) with
// the directory the hook actually runs in after the model's `cd`s: a subdirectory
// of the workspace is a valid execution site, while a path that physically
// resolves outside the root fails closed.
func WithinPhysicalRoot(child, root string) bool {
	if child == "" || root == "" || !filepath.IsAbs(child) || !filepath.IsAbs(root) {
		return false
	}
	childReal, ok := physicalPath(child)
	if !ok {
		return false
	}
	rootReal, ok := physicalPath(root)
	if !ok {
		return false
	}
	return childReal == rootReal || within(childReal, rootReal)
}

// WorkspaceReadAt proves a read-only inspection whose shell runs in execCwd but
// whose trust boundary is the card/launch root workspaceRoot. Relative arguments
// resolve from execCwd (the real hook cwd, possibly a subdirectory), while every
// resolved path and every validated literal `cd` landing must stay inside the
// physical workspaceRoot once symlinks resolve.
//
// This is the node-local counterpart of the remote card proof: the executing
// machine is the only party that can resolve symlinks and inspect the filesystem,
// so it is the party that attests the physical subtree. It fails closed when
// either directory cannot be resolved or the execution cwd has drifted outside
// the card root.
func WorkspaceReadAt(raw json.RawMessage, execCwd, workspaceRoot string, external ExternalClassifier) bool {
	policy, ok := localScope(workspaceRoot)
	if !ok {
		return false
	}
	policy.strictWorkspace = true
	execReal, ok := physicalPath(execCwd)
	if !ok {
		return false
	}
	if execReal != policy.root && !within(execReal, policy.root) {
		return false
	}
	// Track the lexical PWD from the actual execution site so a default `cd`
	// pops ".." against the directory the shell is really in.
	policy.logicalRoot = execCwd
	return policy.evaluatePaths(raw, execReal, external, func(file string) bool {
		return workspaceFile(file, execCwd)
	}).Allowed
}
