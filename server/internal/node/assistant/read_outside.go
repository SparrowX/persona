package assistant

import (
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/larkgate"
)

// An assistant conversation reads outside its own directory without a card: Read, Glob and
// Grep change nothing, and a card for each look at a file elsewhere on the computer would ask the user
// what the assistant may simply do. What stays behind a card: the health space and every other space (a track's, the
// health space's, another manager's), Persona's state directory as a whole (the hub's credentials, other spaces'
// conversations), and credentials (keys, tokens, .env files, launcher settings, the agents' own settings).

// readOnlyTools are the file tools that only read.
var readOnlyTools = []string{"Read", "Glob", "Grep"}

// credentialRels are the home's credential folders and files, as localpath's protected folders and files: nothing in
// them is read without a card (larkgate.CredentialHomeDirs, larkgate.CredentialHomeFiles, one list for both gates).
var credentialRels = slices.Concat(larkgate.CredentialHomeDirs, larkgate.CredentialHomeFiles)

// ReadGuarded reports whether path (resolved) is one a read outside the workspace never takes without a card: a space
// other than own's (own: the conversation's directory's space, "" for the main one), Persona's state directory, a
// credential directory or file, a launcher's settings, or a file named like a credential.
func ReadGuarded(path, own, home string, stateDirs []string) bool {
	if space := identity.SpaceAt(path); space != "" && space != own || identity.InHealthSpace(path) && own != identity.SpaceHealth {
		return true
	}
	for _, d := range stateDirs {
		if d != "" && localpath.Within(path, realPath(filepath.Clean(d))) {
			return true
		}
	}
	if home != "" && localpath.ProtectedOnTheWay(path, home, credentialRels) {
		return true // a credential folder or file however it is spelled or reached (its identity)
	}
	if home != "" {
		h := realPath(filepath.Clean(home))
		for _, d := range larkgate.CredentialHomeDirs {
			if localpath.Within(path, filepath.Join(h, d)) {
				return true
			}
		}
		for _, f := range larkgate.CredentialHomeFiles {
			if path == filepath.Join(h, f) {
				return true
			}
		}
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if strings.Contains(identity.FoldName(part), "launcher-settings") {
			return true
		}
	}
	return larkgate.CredentialName(filepath.Base(path))
}

// SearchCovers reports whether a Glob or Grep of dir reaches a guarded place: dir holds Persona's state directory, the
// home directory's credentials or another space (searching the home directory reads them too).
func SearchCovers(dir, home string, stateDirs []string) bool {
	var roots []string
	for _, d := range stateDirs {
		if d != "" {
			roots = append(roots, realPath(filepath.Clean(d)))
		}
	}
	if home != "" {
		h := realPath(filepath.Clean(home))
		roots = append(roots, filepath.Join(h, ".claude"), filepath.Join(h, ".codex"))
		for _, d := range larkgate.CredentialHomeDirs {
			roots = append(roots, filepath.Join(h, d))
		}
		for _, f := range larkgate.CredentialHomeFiles {
			roots = append(roots, filepath.Join(h, f))
		}
	}
	return slices.ContainsFunc(roots, func(r string) bool { return localpath.Within(r, dir) }) ||
		home != "" && localpath.ContainsProtected(dir, home, credentialRels)
}

// grepScanLimit bounds the look for credential files under a directory Grep would read: a tree bigger than this is
// not searched without a card.
const grepScanLimit = 5000

// GrepReadsCredentials reports whether Grep over dir would read a file named like a credential (a .env in a project)
// or a space's directory, or the tree is too big to tell (more than grepScanLimit entries).
func GrepReadsCredentials(dir string) bool {
	n, found := 0, false
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		n++
		if n > grepScanLimit || larkgate.CredentialName(d.Name()) || d.IsDir() && p != dir && identity.SpaceOf(p) != "" {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}

// ReadOutsideAllowed reports whether tool (Read, Glob or Grep) on path, by a conversation whose directory is cwd, may
// go without a card: not guarded (ReadGuarded), and a search does not reach a guarded place (SearchCovers, and for Grep
// the files it would read).
func ReadOutsideAllowed(tool, path, cwd, home string, stateDirs []string) bool {
	if !slices.Contains(readOnlyTools, tool) || path == "" || !filepath.IsAbs(path) || cwd == "" {
		return false
	}
	p := realPath(filepath.Clean(path))
	if ReadGuarded(p, identity.SpaceAt(cwd), home, stateDirs) {
		return false
	}
	if tool == "Read" {
		return true
	}
	if SearchCovers(p, home, stateDirs) {
		return false
	}
	return tool == "Glob" || !GrepReadsCredentials(p)
}
