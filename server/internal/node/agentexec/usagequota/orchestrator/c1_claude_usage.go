package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude private-usage process drivers (#12412). The pure protocol/parsing core
// lives in usagequota; here the node root binds the host effects (command
// construction through the swappable claudeUsageCommand seam, temp-file write,
// process-group kill and the Windows msys argv seam) through ClaudeUsageDeps.
// The root keeps the same-named wrappers so its white-box tests keep swapping
// the package seams.

const (
	claudeUsagePollTimeout = 45 * time.Second // each CLI invocation, covering slow login shells and launcher wrappers
	claudeUsageExitGrace   = 5 * time.Second  // for the control probe's claude to exit on end of input (about 0.5 s)
)

// ClaudeUsageCommand builds the subprocess that runs the built-in `claude`
// launcher for one probe.
type ClaudeUsageCommand func(ctx context.Context, configDir string, env []string, args []string, withEndMarker bool) (*exec.Cmd, error)

// ClaudeUsageDeps are the host effects the Claude usage drivers need. Every
// field is a narrow typed port; the root supplies closures over its own seams
// so test swaps stay visible. Fields stay unexported: the application-domain
// record ratchet counts exported-field structs, and construction goes through
// NewClaudeUsageDeps.
type ClaudeUsageDeps struct {
	now               func() time.Time
	command           ClaudeUsageCommand
	writeTempFile     func(dir, name, text string) (string, error)
	killGroupOnCancel func(cmd *exec.Cmd)
	msysCmdLine       func(cmd *exec.Cmd)
}

// NewClaudeUsageDeps binds the narrow host effect ports.
func NewClaudeUsageDeps(
	now func() time.Time,
	command ClaudeUsageCommand,
	writeTempFile func(dir, name, text string) (string, error),
	killGroupOnCancel func(cmd *exec.Cmd),
	msysCmdLine func(cmd *exec.Cmd),
) ClaudeUsageDeps {
	return ClaudeUsageDeps{
		now:               now,
		command:           command,
		writeTempFile:     writeTempFile,
		killGroupOnCancel: killGroupOnCancel,
		msysCmdLine:       msysCmdLine,
	}
}

// ReadClaudeCLIUsage reads Claude Code's subscription windows from the structured stream-json `get_usage` control
// request, falling back to `claude -p /usage --output-format json --verbose` when the CLI rejects `get_usage` as
// unsupported or reports `rate_limits_available: true` with no windows (for example `rate_limits: null` in a fresh
// process). Each subprocess step gets its own claudeUsagePollTimeout derived from ctx so slow wrappers can complete
// both steps while disable/shutdown cancels immediately. settings is the probe settings JSON of that directory.
func ReadClaudeCLIUsage(d ClaudeUsageDeps, ctx context.Context, configDir string, env []string, settings []byte, allowPrintFallback bool) (proto.UsageAccount, bool, bool) {
	ctrlCtx, cancelCtrl := context.WithTimeout(ctx, claudeUsagePollTimeout)
	acct, available, err := readClaudeControlUsage(d, ctrlCtx, configDir, env, settings)
	cancelCtrl()
	fallbackPlan := acct.Plan
	if err == nil {
		if !available {
			return proto.UsageAccount{}, false, false
		}
		if len(acct.Windows) > 0 {
			return acct, true, false
		}
		if !allowPrintFallback || ctx.Err() != nil {
			return proto.UsageAccount{}, false, false
		}
	} else if !allowPrintFallback || !errors.Is(err, usagequota.ErrClaudeControlUnsupported) || ctx.Err() != nil {
		return proto.UsageAccount{}, false, false
	}
	printCtx, cancelPrint := context.WithTimeout(ctx, claudeUsagePollTimeout)
	defer cancelPrint()
	printAcct, ok, modelTurn := readClaudePrintUsage(d, printCtx, configDir, env, settings)
	if ok && printAcct.Plan == "" && fallbackPlan != "" {
		printAcct.Plan = fallbackPlan
		printAcct.Name = usagequota.ClaudeAccountName(fallbackPlan)
	}
	return printAcct, ok, modelTurn
}

// readClaudeControlUsage runs the stream-json initialize + get_usage control probe.
func readClaudeControlUsage(d ClaudeUsageDeps, ctx context.Context, configDir string, env []string, settings []byte) (proto.UsageAccount, bool, error) {
	tmp, err := os.MkdirTemp("", "persona-claude-usage-")
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	defer os.RemoveAll(tmp)
	settingsPath, err := d.writeTempFile(tmp, "settings.json", string(settings))
	if err != nil {
		return proto.UsageAccount{}, false, err
	}

	cmd, err := d.command(ctx, configDir, env, []string{
		"-p",
		"--input-format", "stream-json",
		"--output-format", "stream-json",
		"--verbose",
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--settings", settingsPath,
		"--no-session-persistence",
	}, false)
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	cmd.Dir = tmp
	d.killGroupOnCancel(cmd)
	d.msysCmdLine(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return proto.UsageAccount{}, false, err
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil && cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	if err := cmd.Start(); err != nil {
		return proto.UsageAccount{}, false, err
	}
	defer func() {
		// The end of its input ends Claude Code, which then removes its sessions/<pid>.json and key file. Killed at once,
		// it left both behind, a pair per probe in each config directory every few minutes (#19447): the group is killed
		// only when it has not closed its output within claudeUsageExitGrace, or at once when ctx ends.
		_ = in.Close()
		closed := make(chan struct{})
		go func() { _, _ = io.Copy(io.Discard, out); close(closed) }()
		select {
		case <-closed:
		case <-time.After(claudeUsageExitGrace):
		case <-ctx.Done():
		}
		_ = cmd.Cancel()
		_ = cmd.Wait()
	}()

	reader := bufio.NewReaderSize(out, 1<<20)
	initSub, err := usagequota.SendClaudeControl(in, reader, "1", usagequota.NewClaudeControlRequest("initialize", false))
	if err != nil {
		if ctx.Err() != nil {
			return proto.UsageAccount{}, false, ctx.Err()
		}
		return proto.UsageAccount{}, false, err
	}
	var initInfo struct {
		Account *struct {
			SubscriptionType string `json:"subscriptionType"`
		} `json:"account"`
	}
	_ = json.Unmarshal(initSub, &initInfo)
	initPlan := ""
	if initInfo.Account != nil {
		initPlan = initInfo.Account.SubscriptionType
	}

	usageRaw, err := usagequota.SendClaudeControl(in, reader, "2", usagequota.NewClaudeControlRequest("get_usage", true))
	if err != nil {
		if ctx.Err() != nil {
			return proto.UsageAccount{}, false, ctx.Err()
		}
		return proto.UsageAccount{Plan: usagequota.NormalizeClaudePlan(initPlan)}, false, err
	}
	acct, available, ok := usagequota.ParseClaudeGetUsage(usageRaw, initPlan, d.now().UTC())
	if !ok {
		return proto.UsageAccount{}, false, errors.New("unexpected claude get_usage response")
	}
	return acct, available, nil
}

// readClaudePrintUsage runs the `claude -p /usage --output-format json --verbose` fallback probe.
func readClaudePrintUsage(d ClaudeUsageDeps, ctx context.Context, configDir string, env []string, settings []byte) (proto.UsageAccount, bool, bool) {
	tmp, err := os.MkdirTemp("", "persona-claude-usage-")
	if err != nil {
		return proto.UsageAccount{}, false, false
	}
	defer os.RemoveAll(tmp)
	settingsPath, err := d.writeTempFile(tmp, "settings.json", string(settings))
	if err != nil {
		return proto.UsageAccount{}, false, false
	}

	cmd, err := d.command(ctx, configDir, env, []string{
		"-p", "/usage",
		"--output-format", "json",
		"--verbose",
		"--tools", "",
		"--strict-mcp-config",
		"--setting-sources", "",
		"--settings", settingsPath,
		"--no-session-persistence",
	}, true)
	if err != nil {
		return proto.UsageAccount{}, false, false
	}
	cmd.Dir = tmp
	cmd.Stdin = nil
	d.killGroupOnCancel(cmd)
	d.msysCmdLine(cmd)
	out, _ := cmd.Output()
	if ctx.Err() != nil {
		return proto.UsageAccount{}, false, false
	}
	out = usagequota.ExtractClaudeUsageOutput(out)
	if len(out) == 0 {
		return proto.UsageAccount{}, false, false
	}
	return usagequota.ParseClaudePrintUsage(out, d.now().UTC())
}
