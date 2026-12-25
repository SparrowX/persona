package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agyinput"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyUsageCLISample is what agy 1.5.24 printed for `agy usage --json` on 2026-12-04.
const agyUsageCLISample = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[` +
	`{"name":"Gemini Models","buckets":[` +
	`{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.19386,"reset_time":"2026-12-08T06:04:48Z"},` +
	`{"id":"gemini-5h","window":"5h","remaining_fraction":0.77356,"reset_time":"2026-12-04T09:04:48Z"}]},` +
	`{"name":"Claude and GPT models","buckets":[` +
	`{"id":"3p-weekly","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},` +
	`{"id":"3p-5h","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

func writeAgyTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeAgyTestExecutable(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func waitAgyCondition(t *testing.T, label string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if cond() {
				return
			}
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", label)
		}
	}
}

func directAgyUsageDeps(now func() time.Time, executable string) AgyUsageDeps {
	return NewAgyUsageDeps(
		now,
		func(ctx context.Context, dir string, args []string, _ string) *exec.Cmd {
			cmd := exec.CommandContext(ctx, executable, args...)
			cmd.Dir = dir
			return cmd
		},
		nil, nil, nil, nil,
	)
}

func TestProbeAgyWrapperUsageCLIProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	fixedNow := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return fixedNow }
	dir := t.TempDir()
	sample := filepath.Join(dir, "sample.json")
	writeAgyTestFile(t, sample, agyUsageCLISample+"\n")
	t.Setenv("PERSONA_TEST_AGY_SAMPLE", sample)

	t.Run("agy 1.5.22 and later", func(t *testing.T) {
		launcher := writeAgyTestExecutable(t, filepath.Join(dir, "agy-new"), `#!/bin/sh
[ "$#" -eq 2 ] && [ "$1" = usage ] && [ "$2" = --json ] || exit 9
case "$(pwd)" in */persona-usage-agy-*) ;; *) exit 8 ;; esac
cat "$PERSONA_TEST_AGY_SAMPLE"
`)
		account, status := ProbeAgyWrapperCLI(directAgyUsageDeps(nowFn, launcher), t.Context(), usagequota.NewAgyWrapperMemory(), "agy-new\x00"+launcher, "", "")
		if status != quota.CLIStatusRead || account.Provider != usagequota.AgyAgent || account.Name != "Antigravity" ||
			account.AccountKey != "" || len(account.Windows) != 4 || !account.SampledAt.Equal(fixedNow) {
			t.Fatalf("status %v, account %+v", status, account)
		}
	})

	t.Run("agy 1.5.20", func(t *testing.T) {
		launcher := writeAgyTestExecutable(t, filepath.Join(dir, "agy-old"), `#!/bin/sh
echo 'error: unexpected argument "usage" found' >&2
exit 2
`)
		if _, status := ProbeAgyWrapperCLI(directAgyUsageDeps(nowFn, launcher), t.Context(), usagequota.NewAgyWrapperMemory(), "agy-old\x00"+launcher, "", ""); status != quota.CLIStatusUnsupported {
			t.Fatalf("status = %v", status)
		}
	})

	t.Run("a hung read is killed with its whole process group", func(t *testing.T) {
		pids := filepath.Join(dir, "pids")
		t.Setenv("PERSONA_TEST_AGY_PIDS", pids)
		launcher := writeAgyTestExecutable(t, filepath.Join(dir, "agy-hung"), `#!/bin/sh
sleep 60 &
echo "$$ $!" > "$PERSONA_TEST_AGY_PIDS"
wait
`)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		defer cancel()
		started := time.Now()
		_, status := ProbeAgyWrapperCLI(directAgyUsageDeps(nowFn, launcher), ctx, usagequota.NewAgyWrapperMemory(), "agy-hung\x00"+launcher, "", "")
		if status != quota.CLIStatusFailed {
			t.Fatalf("status = %v", status)
		}
		if elapsed := time.Since(started); elapsed > 5*time.Second {
			t.Errorf("probe took %v", elapsed)
		}
		data, err := os.ReadFile(pids)
		if err != nil {
			t.Fatal(err)
		}
		for _, field := range strings.Fields(string(data)) {
			pid, err := strconv.Atoi(field)
			if err != nil {
				t.Fatal(err)
			}
			waitAgyCondition(t, "process "+field+" to exit", func() bool { return !osproc.Alive(pid) })
		}
	})
}

func TestProbeAgyWrapperUsageCLITruncatedOutputNotMarkedUnsupported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture")
	}
	fixedNow := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return fixedNow }

	dir := t.TempDir()
	// Emit slightly more than agyUsageCLIOutputLimit (1 MiB) and exit 0 so stdout.dropped > 0.
	launcher := writeAgyTestExecutable(t, filepath.Join(dir, "agy-huge"), `#!/bin/sh
dd if=/dev/zero bs=1024 count=1050 2>/dev/null | tr '\0' 'x'
`)
	_, status := ProbeAgyWrapperCLI(directAgyUsageDeps(nowFn, launcher), t.Context(), usagequota.NewAgyWrapperMemory(), "agy-huge\x00"+launcher, "", "")
	if status != quota.CLIStatusFailed {
		t.Fatalf("truncated exit-0 stdout returned %v, want %v (must not trigger 24h unsupported lockout)", status, quota.CLIStatusFailed)
	}
}

// A usage-only read relinks the token agy replaced; an agy refusing --gemini_dir is read on its source, then only there.
func TestProbeAgyWrapperUsageCLIReadsOnTheUsageOnlyDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell fixture and links")
	}
	fixedNow := time.Date(2026, 12, 4, 8, 0, 0, 0, time.UTC)
	nowFn := func() time.Time { return fixedNow }
	mem := usagequota.NewAgyWrapperMemory()
	dir, source := t.TempDir(), filepath.Join(t.TempDir(), ".gemini")
	token, calls := filepath.Join(source, "antigravity-cli", agy.LegacyTokenFile), filepath.Join(dir, "calls")
	writeAgyTestFile(t, token, `{"token":{"expiry":"2026-12-04T09:00:00Z"}}`)
	t.Setenv("AGY_TEST_CALLS", calls)
	usageRoot := filepath.Join(dir, "agy-usage")
	launcher := writeAgyTestExecutable(t, filepath.Join(dir, "agy-work"), `#!/bin/sh
echo "$1" >> "$AGY_TEST_CALLS"
if [ "$1" = --gemini_dir ]; then
  [ -n "$AGY_TEST_REFUSE" ] && exit 2
  rm "$2/antigravity-cli/antigravity-oauth-token" && echo renewed > "$2/antigravity-cli/antigravity-oauth-token"
fi
echo '`+agyUsageCLISample+`'
`)
	stateKey := "agy-work\x00" + launcher
	deps := directAgyUsageDeps(nowFn, launcher)
	for _, want := range []string{"--gemini_dir", "--gemini_dir usage", "usage"} {
		if want == "--gemini_dir usage" {
			t.Setenv("AGY_TEST_REFUSE", "1")
		}
		account, status := ProbeAgyWrapperCLI(deps, t.Context(), mem, stateKey, usageRoot, source)
		got, _ := os.ReadFile(calls)
		link, err := os.Readlink(filepath.Join(usagedir.Path(usageRoot, source), "antigravity-cli", agy.LegacyTokenFile))
		if status != quota.CLIStatusRead || len(account.Windows) == 0 || strings.Join(strings.Fields(string(got)), " ") != want ||
			err != nil || link != token {
			t.Fatalf("%s: status %v, calls %q, token link %q (%v)", want, status, got, link, err)
		}
		_ = os.Remove(calls)
	}
}

func TestAgyUsageProbeACPAndNativeHTTP(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake ACP launcher uses a POSIX shell")
	}
	for _, mode := range []string{"success from PATH script", "status failure", "cancel during ACP", "cancel during HTTP"} {
		t.Run(mode, func(t *testing.T) {
			fixture := t.TempDir()
			logFile, pidFile, tokenFile := filepath.Join(fixture, "log-path"), filepath.Join(fixture, "pid"), filepath.Join(fixture, "csrf")
			t.Setenv("PERSONA_TEST_AGY_LOG_PATH", logFile)
			t.Setenv("PERSONA_TEST_AGY_PID", pidFile)
			t.Setenv("PERSONA_TEST_AGY_TOKEN_FILE", tokenFile)
			t.Setenv(agyinput.ServerTokenEnv, "stale-parent-token")
			t.Setenv("PERSONA_TEST_AGY_BLOCK_ACP", map[bool]string{true: "1"}[mode == "cancel during ACP"])
			quotaRequested, statusRequested := make(chan struct{}, 1), make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				wantTokRaw, _ := os.ReadFile(tokenFile)
				wantTok := strings.TrimSpace(string(wantTokRaw))
				if err != nil || r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
					r.Header.Get("Connect-Protocol-Version") != "1" || len(wantTok) != 64 || wantTok == "stale-parent-token" || r.Header.Get("X-Codeium-Csrf-Token") != wantTok {
					t.Errorf("unexpected native request %s %s (csrf len=%d): %v", r.Method, r.URL.Path, len(wantTok), err)
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case quota.NativeService + "RetrieveUserQuotaSummary":
					if string(body) != `{"request":{"forceRefresh":false}}` {
						t.Errorf("quota request body = %s", body)
					}
					quotaRequested <- struct{}{}
					if mode == "cancel during HTTP" {
						<-r.Context().Done()
						return
					}
					_, _ = io.WriteString(w, `{"response":{"groups":[{"displayName":"Example Models","buckets":[{"window":"5h","remainingFraction":0.75},{"window":"weekly","remainingFraction":0.5}]}]}}`)
				case quota.NativeService + "GetUserStatus":
					if string(body) != `{"metadata":{}}` || len(quotaRequested) != 1 {
						t.Errorf("unexpected status request body or order: %s", body)
					}
					statusRequested <- struct{}{}
					if mode == "status failure" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					_, _ = io.WriteString(w, `{"userStatus":{"email":"  ACCOUNT-A@Example.COM  ","userTier":{"name":"Pro"}}}`)
				default:
					t.Errorf("unexpected native endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			t.Setenv("PERSONA_TEST_AGY_PORT", strconv.Itoa(server.Listener.Addr().(*net.TCPAddr).Port))

			launcher := writeAgyTestExecutable(t, filepath.Join(fixture, "agy-a"), `#!/bin/sh
[ "$#" -eq 3 ] && [ "$1" = acp ] && [ "$2" = --log-file ] || exit 2
[ -f "$3" ] && [ -f ./native.log ] || exit 3
printf '%s\n' 'Starting ACP' '{"jsonrpc":"2.0","method":"fixture/ready"}'
IFS= read -r request || exit 4
case "$request" in
  *'"id":1'*'"method":"initialize"'*'"protocolVersion":1'*) ;;
  *) exit 5 ;;
esac
printf '%s\n' "$$" > "$PERSONA_TEST_AGY_PID"
printf '%s\n' "$3" > "$PERSONA_TEST_AGY_LOG_PATH"
printf '%s\n' "$ANTIGRAVITY_SERVER_CSRF_TOKEN" > "$PERSONA_TEST_AGY_TOKEN_FILE"
if [ -z "$PERSONA_TEST_AGY_BLOCK_ACP" ]; then
  printf '%s\n' '{"jsonrpc":"2.0","id":1,"result":{"protocolVersion":1}}'
  IFS= read -r request || exit 6
  case "$request" in
    *'"id":2'*'"method":"session/list"'*'"params":{}'*) ;;
    *) exit 7 ;;
  esac
  printf 'random port at %s for HTTP\n' "$PERSONA_TEST_AGY_PORT" >> "$3"
  printf '%s\n' '{"jsonrpc":"2.0","id":2,"result":{"sessions":[]}}'
fi
while IFS= read -r request; do :; done
`)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			mem := usagequota.NewAgyWrapperMemory()
			result := make(chan proto.UsageNodeAccount, 1)
			go func() {
				result <- ProbeAgyWrapper(directAgyUsageDeps(time.Now, launcher), ctx, mem, "agy-a\x00"+launcher, "", "")
			}()
			switch mode {
			case "cancel during ACP":
				waitAgyCondition(t, "fake ACP initialize", func() bool {
					data, _ := os.ReadFile(logFile)
					return len(data) > 0
				})
				cancel()
			case "cancel during HTTP":
				select {
				case <-quotaRequested:
				case <-ctx.Done():
					t.Fatal("fake ACP worker never reached the native quota request")
				}
				cancel()
			}
			var account proto.UsageNodeAccount
			select {
			case account = <-result:
			case <-time.After(5 * time.Second):
				t.Fatal("probe did not return")
			}
			if mode == "success from PATH script" || mode == "status failure" {
				wantName, wantPlan, wantKey := "ACCOUNT-A@Example.COM", "Pro", usagequota.AgyAccountKey("account-a@example.com")
				if mode == "status failure" {
					wantName, wantPlan, wantKey = "", "", ""
				}
				if account.Provider != usagequota.AgyAgent || account.Name != cmp.Or(wantPlan, "Antigravity") || account.AccountLabel != wantName || account.Plan != wantPlan ||
					account.AccountKey != wantKey || len(statusRequested) != 1 ||
					len(account.Windows) != 2 || account.Windows[0].UsedPercent != 25 || account.Windows[1].UsedPercent != 50 {
					t.Fatalf("unexpected account %+v", account)
				}
			} else if len(account.Windows) != 0 || len(statusRequested) != 0 {
				t.Errorf("canceled probe returned an account or requested status: %+v", account)
			}
			path, err := os.ReadFile(logFile)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Dir(strings.TrimSpace(string(path)))); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("probe left the native log directory behind: %v", err)
			}
			pidData, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
			if err != nil || osproc.Alive(pid) {
				t.Errorf("probe left the ACP process running: %q (%v)", pidData, err)
			}
		})
	}
}
