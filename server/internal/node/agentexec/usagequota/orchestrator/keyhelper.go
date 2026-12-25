package orchestrator

import (
	"context"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// DefaultKeyHelperTimeout is how long an apiKeyHelper may take to print a key
// (a password manager's command line can ask the network first).
const DefaultKeyHelperTimeout = 15 * time.Second

var (
	// ErrKeyHelperFailed reports a non-zero exit, empty output, or multi-line output from an apiKeyHelper.
	ErrKeyHelperFailed = i18n.Err("node-launcherquota.key_helper_failed")
	// ErrKeyHelperTimeout reports an apiKeyHelper that exceeded its timeout.
	ErrKeyHelperTimeout = i18n.Err("node-launcherquota.key_helper_timeout")
)

// RunKeyHelper runs keyHelper as Claude Code does: a shell command (/bin/sh -c; cmd /C on Windows) in
// the environment the launcher gave the agent (env over this process's), from home, its trimmed output
// the key. Nothing of it is kept: no stderr is read, and a failure (a non-zero exit, no output, more
// than one line, the timeout) says only that the helper gave no key, never the command or what it printed.
func RunKeyHelper(ctx context.Context, keyHelper string, env map[string]string, home string, timeout time.Duration, killGroup func(*exec.Cmd)) (string, error) {
	if timeout <= 0 {
		timeout = DefaultKeyHelperTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", keyHelper)
	} else {
		cmd = exec.CommandContext(ctx, "/bin/sh", "-c", keyHelper)
	}
	procEnv := os.Environ()
	for k, v := range env {
		procEnv = append(procEnv, k+"="+v)
	}
	cmd.Env, cmd.Dir, cmd.Stdin, cmd.Stderr = procEnv, home, nil, io.Discard
	if killGroup != nil {
		killGroup(cmd)
	}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ErrKeyHelperTimeout
	}
	key := strings.TrimSpace(string(out))
	if err != nil || key == "" || strings.ContainsAny(key, "\r\n") {
		return "", ErrKeyHelperFailed
	}
	return key, nil
}
