package desktop

import "strings"

// epitaxyPrefix opens a desktop session by its index local id. The index local
// id carries a "local_" marker that the shell validator strips before checking
// the underlying session id.
const epitaxyPrefix = "claude://claude.ai/epitaxy/"

// localIDPrefix marks an epitaxy local id ("local_<session id>").
const localIDPrefix = "local_"

// resumePrefix is the CLI/desktop resume link carrying a transcript id.
const resumePrefix = "claude://resume?session="

// SessionLink builds the background-open link for a session's local id.
func SessionLink(localID string) string { return epitaxyPrefix + localID }

// validSessionLink reports whether link is one of the two desktop session
// links whose id is a valid Persona session identifier. The Windows shell
// opener refuses anything else before touching the registry or shell.
func validSessionLink(link string) bool {
	if strings.HasPrefix(link, epitaxyPrefix+localIDPrefix) &&
		validID(strings.TrimPrefix(link, epitaxyPrefix+localIDPrefix)) {
		return true
	}
	return strings.HasPrefix(link, resumePrefix) && validID(strings.TrimPrefix(link, resumePrefix))
}
