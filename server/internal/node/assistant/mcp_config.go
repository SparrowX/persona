package assistant

import (
	"runtime"

	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

// Kept replaceable so launch-boundary tests exercise the Windows file lifecycle on any host.
var CLIMCPFlags = func(flags []string) ([]string, func(), error) {
	return CLIMCPFlagsForOS(runtime.GOOS, flags)
}

// CLIMCPFlagsForOS keeps JSON out of Windows shell argv: Git Bash/MSYS can consume its doubled
// backslashes while parsing the incoming native command line (even builtin printf sees the loss).
// This happens before Bash launches a child; reproduced with native Claude, not an npm shim (#3402).
// The caller removes the file on failed start or process exit. Use a slash path for argv, without changing the JSON
// inside the file.
func CLIMCPFlagsForOS(goos string, flags []string) ([]string, func(), error) {
	return sessionassistant.CLIMCPFlagsForOS(goos, flags)
}

// PrivateAssistantMCPFlags also keeps credential-bearing registrations out of argv on Unix.
func PrivateAssistantMCPFlags(flags []string) ([]string, func(), error) {
	return sessionassistant.PrivateMCPFlags(flags)
}
