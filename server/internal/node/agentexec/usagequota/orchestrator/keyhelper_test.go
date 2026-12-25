package orchestrator_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/quota"
)

// helperScript writes an executable mock apiKeyHelper (a shell script) and gives its path.
func helperScript(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the mock helper is a POSIX shell script")
	}
	path := filepath.Join(t.TempDir(), "key-helper.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func killGroupForTest(cmd *exec.Cmd) {
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return osproc.StopGroup(cmd.Process.Pid, true)
	}
	cmd.WaitDelay = 2 * time.Second
}

// A claude launcher whose key comes from its settings' apiKeyHelper (#29714): the quota request runs the helper in the
// launcher's environment and sends what it prints; the metadata says there is a key without running it; a key in the
// environment wins and the helper is not run.
// Migrated verbatim from internal/node/launcherquota_test.go (W13-2A, Refs #41307 / #33387).
func TestLauncherQuotaKeyFromAPIKeyHelper(t *testing.T) {
	helper := helperScript(t, `printf '%s-key\n' "$MOCK_KEY_PREFIX"`)
	env := map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com", "MOCK_KEY_PREFIX": "sk-mock"}
	var gotKey string
	do := func(_ context.Context, _ *http.Client, _, key string, _ quota.Request) (quota.Response, error) {
		gotKey = key
		return quota.Response{Status: 200, Body: `{}`}, nil
	}
	run := func(ctx context.Context, cmd string) (string, error) {
		return orchestrator.RunKeyHelper(ctx, cmd, env, t.TempDir(), orchestrator.DefaultKeyHelperTimeout, killGroupForTest)
	}
	if _, err := usagequota.QuotaAnswer(context.Background(), env, helper, &quota.Request{URL: "/me"}, do, run); err != nil {
		t.Fatal(err)
	}
	if gotKey != "sk-mock-key" {
		t.Fatalf("key sent = %q, want the helper's output in the launcher's environment", gotKey)
	}
	never := func(context.Context, string) (string, error) {
		t.Fatal("the helper must not run")
		return "", nil
	}
	out, err := usagequota.QuotaAnswer(context.Background(), env, helper, nil, nil, never)
	if err != nil || out.Metadata == nil || !out.Metadata.HasKey {
		t.Fatalf("metadata = %#v, %v; want has_key true without running the helper", out, err)
	}
	env["ANTHROPIC_AUTH_TOKEN"] = "sk-env"
	if _, err := usagequota.QuotaAnswer(context.Background(), env, helper, &quota.Request{URL: "/me"}, do, never); err != nil || gotKey != "sk-env" {
		t.Fatalf("key sent = %q, %v; want the environment's", gotKey, err)
	}
}

// A helper that fails, prints nothing or more than one line, or takes too long gives no key, and the error says so
// without the command or anything it printed.
// Migrated verbatim from internal/node/launcherquota_test.go (W13-2A, Refs #41307 / #33387).
func TestLauncherKeyHelperFailuresSayNothingOfTheHelper(t *testing.T) {
	const testTimeout = 300 * time.Millisecond
	for name, c := range map[string]struct {
		body string
		want error
	}{
		"exit":    {`echo sk-leaked; echo secret-detail >&2; exit 3`, orchestrator.ErrKeyHelperFailed},
		"empty":   {`exit 0`, orchestrator.ErrKeyHelperFailed},
		"lines":   {`printf 'sk-a\nsk-b\n'`, orchestrator.ErrKeyHelperFailed},
		"timeout": {`sleep 5; echo sk-late`, orchestrator.ErrKeyHelperTimeout},
	} {
		t.Run(name, func(t *testing.T) {
			helper := helperScript(t, c.body)
			start := time.Now()
			key, err := orchestrator.RunKeyHelper(context.Background(), helper, nil, t.TempDir(), testTimeout, killGroupForTest)
			if key != "" || !errors.Is(err, c.want) {
				t.Fatalf("key %q, err %v; want no key and %v", key, err, c.want)
			}
			for _, leak := range []string{"sk-", "secret", helper} {
				if strings.Contains(err.Error(), leak) {
					t.Fatalf("error %q gives away %q", err, leak)
				}
			}
			if time.Since(start) > 4*time.Second {
				t.Fatalf("the helper ran %v: its group was not stopped at the timeout", time.Since(start))
			}
		})
	}
	// the quota read fails with that error, and the gateway is not asked
	failingHelper := helperScript(t, `exit 1`)
	env := map[string]string{"ANTHROPIC_BASE_URL": "https://gw.example.com"}
	_, err := usagequota.QuotaAnswer(context.Background(), env, failingHelper, &quota.Request{URL: "/me"},
		func(context.Context, *http.Client, string, string, quota.Request) (quota.Response, error) {
			t.Fatal("quota.Do must not be called without a key")
			return quota.Response{}, nil
		},
		func(ctx context.Context, cmd string) (string, error) {
			return orchestrator.RunKeyHelper(ctx, cmd, env, t.TempDir(), testTimeout, killGroupForTest)
		})
	if !errors.Is(err, orchestrator.ErrKeyHelperFailed) {
		t.Fatalf("err = %v, want the helper's failure", err)
	}
}
