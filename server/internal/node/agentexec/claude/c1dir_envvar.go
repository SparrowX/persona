package claude

import "regexp"

// EnvVarRe matches NAME=value in a NUL- (/proc/<pid>/environ) or space-separated (ps -E)
// environment listing. The node root keeps envVarRe as the same-name thin wrapper.
func EnvVarRe(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?:^|[\x00\s])` + name + `=([^\x00\s]+)`)
}
