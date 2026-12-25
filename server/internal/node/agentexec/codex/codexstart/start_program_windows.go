//go:build windows

package codexstart

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// StartProgram is the program codex-start runs for a launcher found at path. A batch file would have cmd.exe read
// the message (and the launcher's words) as a command line again: quotes, &, % and line breaks would cut it up or run
// what follows them. npm's codex.cmd only has node start Codex's native codex.exe, so that is run instead, with the
// variables npm's codex.js sets for it; another batch file is run only without a message.
func StartProgram(path string, message bool, env []string) (string, []string, error) {
	if ext := strings.ToLower(filepath.Ext(path)); ext != ".cmd" && ext != ".bat" {
		return path, env, nil
	}
	if exe, root := npmCodexNative(path); exe != "" {
		env = withoutEnvKeys(env, []string{"CODEX_MANAGED_*"})
		return exe, append(env, "CODEX_MANAGED_PACKAGE_ROOT="+root, "CODEX_MANAGED_BY_NPM=1"), nil
	}
	if message {
		return "", nil, fmt.Errorf("%s is a batch file: cmd.exe would read the message as commands, so it was not run; put Codex's codex.exe on PATH", path)
	}
	return path, env, nil
}

// npmCodexNative is the codex.exe behind npm's codex.cmd shim (shim is <prefix>\codex.cmd, the package
// <prefix>\node_modules\@openai\codex), found where its bin\codex.js looks: the platform package under the package's
// node_modules, then hoisted next to it, then the package's own vendor directory. root is the package's real path.
func npmCodexNative(shim string) (exe, root string) {
	if !strings.EqualFold(filepath.Base(shim), "codex.cmd") {
		return "", ""
	}
	prefix := filepath.Dir(shim)
	pkg := filepath.Join(prefix, "node_modules", "@openai", "codex")
	if _, err := os.Stat(filepath.Join(pkg, "bin", "codex.js")); err != nil {
		return "", ""
	}
	root = pkg
	if real, err := filepath.EvalSymlinks(pkg); err == nil {
		root = real
	}
	platform, triple := "codex-win32-x64", "x86_64-pc-windows-msvc"
	if runtime.GOARCH == "arm64" {
		platform, triple = "codex-win32-arm64", "aarch64-pc-windows-msvc"
	}
	for _, vendor := range []string{
		filepath.Join(root, "node_modules", "@openai", platform, "vendor"),
		filepath.Join(prefix, "node_modules", "@openai", platform, "vendor"),
		filepath.Join(root, "vendor"),
	} {
		exe := filepath.Join(vendor, triple, "bin", "codex.exe")
		if st, err := os.Stat(exe); err == nil && st.Mode().IsRegular() {
			return exe, root
		}
	}
	return "", ""
}
