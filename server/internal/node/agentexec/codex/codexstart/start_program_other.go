//go:build !windows

package codexstart

// StartProgram returns path unchanged off Windows: POSIX exec carries argv as
// a native array with no batch-file shell expansion.
func StartProgram(path string, _ bool, env []string) (string, []string, error) {
	return path, env, nil
}
