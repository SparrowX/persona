package orchestrator

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// AgyProbeTimeout bounds one Antigravity wrapper or profile quota probe.
	AgyProbeTimeout = 25 * time.Second
	// agyUsageCLITimeout bounds `agy usage --json` (about 4 s on agy 1.5.24) inside AgyProbeTimeout.
	agyUsageCLITimeout     = 15 * time.Second
	agyUsageCLIOutputLimit = 1 << 20
)

// AgyUsageCommand builds the subprocess that runs an Antigravity wrapper or profile command in dir.
type AgyUsageCommand func(ctx context.Context, dir string, args []string, shellArgs string) *exec.Cmd

// AgyUsageDeps binds the host effects needed to run Antigravity CLI and ACP quota probes.
// Fields stay unexported so the application exported-record ratchet remains at zero; build one
// with NewAgyUsageDeps.
type AgyUsageDeps struct {
	now               func() time.Time
	command           AgyUsageCommand
	killGroupOnCancel func(cmd *exec.Cmd)
	msysCmdLine       func(cmd *exec.Cmd)
	quoteArg          func(string) string
	readGemini        func(ctx context.Context, pid int) string
}

// NewAgyUsageDeps binds the host effects for Antigravity quota probes. Optional hooks (now,
// killGroupOnCancel, msysCmdLine, quoteArg, readGemini) may be nil and fall back to portable defaults.
func NewAgyUsageDeps(
	now func() time.Time,
	command AgyUsageCommand,
	killGroupOnCancel func(cmd *exec.Cmd),
	msysCmdLine func(cmd *exec.Cmd),
	quoteArg func(string) string,
	readGemini func(ctx context.Context, pid int) string,
) AgyUsageDeps {
	return AgyUsageDeps{
		now:               now,
		command:           command,
		killGroupOnCancel: killGroupOnCancel,
		msysCmdLine:       msysCmdLine,
		quoteArg:          quoteArg,
		readGemini:        readGemini,
	}
}

func (d AgyUsageDeps) nowTime() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d AgyUsageDeps) quote(arg string) string {
	if d.quoteArg != nil {
		return d.quoteArg(arg)
	}
	return osproc.ShellQuote(arg)
}

func (d AgyUsageDeps) prepareCmd(cmd *exec.Cmd) {
	if d.killGroupOnCancel != nil {
		d.killGroupOnCancel(cmd)
	} else {
		cmd.SysProcAttr = osproc.SessionGroupAttr()
		cmd.Cancel = func() error {
			if cmd.Process == nil {
				return nil
			}
			return osproc.StopGroup(cmd.Process.Pid, true)
		}
		cmd.WaitDelay = 2 * time.Second
	}
	if d.msysCmdLine != nil {
		d.msysCmdLine(cmd)
	}
}

type agyCappedBuffer struct {
	buf     []byte
	max     int
	dropped int
}

func (b *agyCappedBuffer) Write(p []byte) (int, error) {
	room := b.max - len(b.buf)
	if room > 0 {
		if len(p) <= room {
			b.buf = append(b.buf, p...)
		} else {
			b.buf = append(b.buf, p[:room]...)
			b.dropped += len(p) - room
		}
	} else {
		b.dropped += len(p)
	}
	return len(p), nil
}

// ProbeAgyWrapper reads one Antigravity wrapper's quota using the CLI-first / ACP-identity state machine.
func ProbeAgyWrapper(
	d AgyUsageDeps,
	ctx context.Context,
	memory *usagequota.AgyWrapperMemory,
	stateKey, usageRoot, knownGemini string,
) proto.UsageNodeAccount {
	if memory == nil {
		memory = usagequota.NewAgyWrapperMemory()
	}
	return memory.ProbeWrapper(
		ctx,
		stateKey,
		knownGemini,
		d.nowTime,
		func(ctx context.Context, gemini string) (proto.UsageNodeAccount, int) {
			return ProbeAgyWrapperCLI(d, ctx, memory, stateKey, usageRoot, gemini)
		},
		func(ctx context.Context) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			return ProbeAgyWrapperACP(d, ctx, memory, stateKey, true)
		},
	)
}

// ProbeAgyWrapperCLI runs `<wrapper> usage --json` in a private directory in its own session whose
// whole process group is killed on timeout or cancel; where the launcher's ~/.gemini is known, it
// reads on its usage-only directory first (usagedir.Read).
func ProbeAgyWrapperCLI(
	d AgyUsageDeps,
	ctx context.Context,
	memory *usagequota.AgyWrapperMemory,
	stateKey, usageRoot, knownGemini string,
) (account proto.UsageNodeAccount, status int) {
	source := ""
	if memory == nil || memory.UsageOnly(stateKey, d.nowTime()) {
		source = knownGemini
	}
	if usagedir.Read(usageRoot, source, d.nowTime(), func(gemini string) (bool, bool) {
		started := time.Now()
		account, status = runAgyUsageCLI(d, ctx, gemini)
		return status == quota.CLIStatusRead && len(account.Windows) > 0, ctx.Err() != nil || time.Since(started) >= agyUsageCLITimeout
	}) {
		if memory != nil {
			memory.SourceOnly(stateKey, d.nowTime().Add(usagequota.AgyUsageCLIRetry))
		}
	}
	return account, status
}

// runAgyUsageCLI runs one `usage --json` read, with --gemini_dir gemini before the subcommand when gemini is set.
func runAgyUsageCLI(d AgyUsageDeps, ctx context.Context, gemini string) (proto.UsageNodeAccount, int) {
	var empty proto.UsageNodeAccount
	if d.command == nil {
		return empty, quota.CLIStatusFailed
	}
	dir, err := os.MkdirTemp("", "persona-usage-agy-")
	if err != nil {
		return empty, quota.CLIStatusFailed
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return empty, quota.CLIStatusFailed
	}
	ctx, cancel := context.WithTimeout(ctx, agyUsageCLITimeout)
	defer cancel()
	args, shellArgs := []string{"usage", "--json"}, "usage --json"
	if gemini != "" {
		args = append([]string{"--gemini_dir", gemini}, args...)
		shellArgs = "--gemini_dir " + d.quote(gemini) + " " + shellArgs
	}
	cmd := d.command(ctx, dir, args, shellArgs)
	d.prepareCmd(cmd)
	stdout := &agyCappedBuffer{max: agyUsageCLIOutputLimit}
	stderr := &agyCappedBuffer{max: 64 << 10}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	reap, err := modelpool.StartAgyProcess(cmd)
	if err != nil {
		return empty, quota.CLIStatusFailed
	}
	runErr := cmd.Wait()
	reap()
	if ctx.Err() != nil {
		return empty, quota.CLIStatusFailed
	}
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		return empty, quota.CLIStatusFailed
	}
	if runErr == nil && stdout.dropped > 0 {
		return empty, quota.CLIStatusFailed
	}
	sampledAt := d.nowTime().UTC()
	windows, status := quota.ParseCLIUsage(stdout.buf, stderr.buf, runErr == nil, sampledAt)
	if status != quota.CLIStatusRead {
		return empty, status
	}
	return proto.UsageNodeAccount{UsageAccount: proto.UsageAccount{
		Provider: usagequota.AgyAgent, Name: "Antigravity", SampledAt: sampledAt, Windows: windows,
	}}, quota.CLIStatusRead
}

// ProbeAgyWrapperACP starts a private ACP worker, reads its quota and signed-in identity over
// local ConnectRPC HTTP, then stops its process group. ok reports whether GetUserStatus answered
// with an account.
func ProbeAgyWrapperACP(
	d AgyUsageDeps,
	ctx context.Context,
	memory *usagequota.AgyWrapperMemory,
	stateKey string,
	learnGemini bool,
) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
	var empty proto.UsageNodeAccount
	var none usagequota.AgyIdentity
	if d.command == nil {
		return empty, none, false
	}
	ctx, cancel := context.WithTimeout(ctx, AgyProbeTimeout)
	defer cancel()
	dir, err := os.MkdirTemp("", "persona-usage-agy-")
	if err != nil {
		return empty, none, false
	}
	defer os.RemoveAll(dir)
	dir, err = filepath.Abs(dir)
	if err != nil {
		return empty, none, false
	}
	logPath := filepath.Join(dir, "native.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		return empty, none, false
	}
	csrfToken, err := quota.NewCSRFToken()
	if err != nil {
		return empty, none, false
	}
	cmd := d.command(ctx, dir, []string{"acp", "--log-file", logPath}, "acp --log-file "+d.quote(logPath))
	cmd.Env = quota.WithServerTokenEnv(cmd.Environ(), csrfToken)
	d.prepareCmd(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return empty, none, false
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		_ = in.Close()
		return empty, none, false
	}
	stopGroup := cmd.Cancel
	cmd.Cancel = sync.OnceValue(func() error {
		// Closing our pipe ends also unblocks reads if a descendant kept stdout open.
		_ = in.Close()
		_ = out.Close()
		if err := stopGroup(); err != nil && cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	})
	reap, err := modelpool.StartAgyProcess(cmd)
	if err != nil {
		_ = in.Close()
		_ = out.Close()
		return empty, none, false
	}
	defer func() {
		_ = cmd.Cancel()
		_ = cmd.Wait()
		reap()
	}()

	lines := bufio.NewScanner(out)
	lines.Buffer(make([]byte, 64<<10), 8<<20)
	if !quota.ProbeACP(json.NewEncoder(in), lines) {
		return empty, none, false
	}
	port := quota.WaitHTTPPort(ctx, logPath)
	if port == 0 {
		return empty, none, false
	}
	gemini := ""
	if learnGemini && d.readGemini != nil {
		gemini = d.readGemini(ctx, cmd.Process.Pid)
	}
	client := quota.NativeHTTPClient()
	quotaRaw, err := quota.ReadNativeJSON(ctx, client, port, csrfToken, "RetrieveUserQuotaSummary", `{"request":{"forceRefresh":false}}`, 1<<20)
	if err != nil {
		return empty, none, false
	}
	sampledAt := d.nowTime().UTC()
	windows := quota.ParseQuotaWindows(quotaRaw, sampledAt)
	if len(windows) == 0 {
		return empty, none, false
	}
	us, ok := quota.QueryUserStatusPort(ctx, client, port, csrfToken)
	if ctx.Err() != nil {
		return empty, none, false
	}
	var id usagequota.AgyIdentity
	if ok {
		id = usagequota.AgyIdentity{
			Name: us.Name, Plan: us.Plan, AccountKey: usagequota.AgyAccountKey(us.Email),
		}
	}
	if learnGemini && memory != nil {
		memory.Learn(stateKey, gemini)
	}
	return proto.UsageNodeAccount{
		UsageAccount: proto.UsageAccount{
			Provider: usagequota.AgyAgent, Name: cmp.Or(id.Plan, "Antigravity"), Plan: id.Plan, AccountLabel: id.Name,
			SampledAt: sampledAt, Windows: windows,
		},
		AccountKey: id.AccountKey,
	}, id, ok
}
