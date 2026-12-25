//go:build unix

package agytranscripttest_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func holdAgyPresenceLock(t *testing.T, agyDir, rawID string) {
	t.Helper()
	p := filepath.Join(agyDir, "presence", rawID+".lock")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
}

func TestAgyTerminalHeldArchive(t *testing.T) {
	const rawID = "11111111-2222-4333-8444-555555555555"
	const sid = "agy-" + rawID

	t.Run("companion without archive cap answers unsupported", func(t *testing.T) {
		dir, agyDir, call := newDesktopParityNode(t, &herdrMock{}, true)
		holdAgyPresenceLock(t, agyDir, rawID)
		hello := map[string]any{
			"runtime": "agy",
			"agent":   "agy",
			"name":    "Antigravity",
			"version": "test",
			"caps":    map[string]any{"send": true},
		}
		sessions := []any{map[string]any{"session_id": sid, "agent": "agy", "status": "idle"}}
		fc := dialFakeRuntime(t, filepath.Join(dir, "runtime.sock"), "fake-agy", hello, sessions, func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})

		for _, method := range []string{"session.archive", "session.archive_guarded", "session.unarchive"} {
			params := map[string]any{"session_id": sid}
			if method == "session.archive_guarded" {
				params["retirement_token"] = "tok-1"
			}
			var res struct {
				Native string `json:"native"`
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			err := call(ctx, method, params, &res)
			cancel()
			if err != nil {
				t.Fatalf("%s failed while terminal holds conversation: %v", method, err)
			}
			if res.Native != "unsupported" {
				t.Fatalf("%s native = %q, want %q", method, res.Native, "unsupported")
			}
			if calls := fc.got(method); len(calls) != 0 {
				t.Fatalf("%s forwarded %d call(s) to companion without caps.archive", method, len(calls))
			}
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err := call(ctx, "session.send", map[string]any{"session_id": sid, "text": "hi", "client_msg_id": "m-1"}, nil)
		cancel()
		if got := parityRPCCode(err); got != "agy_in_terminal" {
			t.Fatalf("session.send while held code = %q (err=%v), want agy_in_terminal", got, err)
		}
		if calls := fc.got("session.send"); len(calls) != 0 {
			t.Fatalf("session.send forwarded %d call(s) while terminal holds conversation", len(calls))
		}
	})

	t.Run("no owning runtime answers unsupported", func(t *testing.T) {
		_, agyDir, call := newDesktopParityNode(t, &herdrMock{}, false)
		holdAgyPresenceLock(t, agyDir, rawID)

		for _, method := range []string{"session.archive", "session.unarchive"} {
			var res struct {
				Native string `json:"native"`
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			err := call(ctx, method, map[string]any{"session_id": sid}, &res)
			cancel()
			if err != nil {
				t.Fatalf("%s failed with no owning runtime: %v", method, err)
			}
			if res.Native != "unsupported" {
				t.Fatalf("%s native = %q, want %q", method, res.Native, "unsupported")
			}
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		err := call(ctx, "session.archive_guarded", map[string]any{"session_id": sid, "retirement_token": "tok-1"}, nil)
		cancel()
		if got := parityRPCCode(err); got != "unsupported" {
			t.Fatalf("session.archive_guarded with no owning runtime code = %q (err=%v), want unsupported", got, err)
		}
	})

	t.Run("runtime with archive cap stays fail-closed", func(t *testing.T) {
		dir, agyDir, call := newDesktopParityNode(t, &herdrMock{}, true)
		holdAgyPresenceLock(t, agyDir, rawID)
		hello := map[string]any{
			"runtime": "agy",
			"agent":   "agy",
			"name":    "Antigravity",
			"version": "test",
			"caps":    map[string]any{"send": true, "archive": true},
		}
		sessions := []any{map[string]any{"session_id": sid, "agent": "agy", "status": "idle"}}
		fc := dialFakeRuntime(t, filepath.Join(dir, "runtime.sock"), "fake-agy-arch", hello, sessions, func(string, json.RawMessage) (any, error) {
			return map[string]any{"ok": true}, nil
		})

		for _, method := range []string{"session.archive", "session.archive_guarded", "session.unarchive"} {
			params := map[string]any{"session_id": sid}
			if method == "session.archive_guarded" {
				params["retirement_token"] = "tok-1"
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			err := call(ctx, method, params, nil)
			cancel()
			if got := parityRPCCode(err); got != "agy_in_terminal" {
				t.Fatalf("%s with caps.archive while held code = %q (err=%v), want agy_in_terminal", method, got, err)
			}
			if calls := fc.got(method); len(calls) != 0 {
				t.Fatalf("%s forwarded %d call(s) while terminal holds conversation", method, len(calls))
			}
		}
	})
}
