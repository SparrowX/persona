package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/osproc/sandboxinit"
)

// ProbeStrict tests real namespaces/mounts and independent memory/CPU delegation,
// including cgroup v1. A working systemd bus or accepted unit properties is not proof.
var strictProbes sync.Map // executable -> capability probe, a Transient one for probeRetryInterval; starts verify their fresh scope again

type strictProbeResult struct {
	mu  sync.Mutex
	at  time.Time // when err was found; zero before the first probe
	err error
}

// transientError is a strict probe that was cut short (Support.Transient): it is kept only
// for probeRetryInterval, as Probe keeps a failure.
type transientError struct{ cause error }

func (e *transientError) Error() string { return e.cause.Error() }
func (e *transientError) Unwrap() error { return e.cause }

// Transient is err as the failure of a probe that was cut short.
func Transient(err error) error { return &transientError{cause: err} }

// IsTransient says whether err is, or wraps, a Transient one.
func IsTransient(err error) bool {
	var cut *transientError
	return errors.As(err, &cut)
}

// strictFailure is err, as a Transient one when transient.
func strictFailure(transient bool, err error) error {
	if transient {
		return Transient(err)
	}
	return err
}

func ProbeStrict(self string) error {
	value, _ := strictProbes.LoadOrStore(self, &strictProbeResult{})
	result := value.(*strictProbeResult)
	result.mu.Lock()
	defer result.mu.Unlock()
	if result.at.IsZero() || IsTransient(result.err) && time.Since(result.at) >= probeRetryInterval {
		result.err = probeStrict(self)
		result.at = time.Now()
	}
	return result.err
}

// ResourceUnavailable distinguishes missing independent resource controls from
// missing namespaces. Only the former may use the development-only fallback.
type ResourceUnavailable struct{ Cause error }

func (e *ResourceUnavailable) Error() string {
	return "independent resource enforcement unavailable: " + e.Cause.Error()
}
func (e *ResourceUnavailable) Unwrap() error { return e.Cause }

func probeStrict(self string) error {
	if err := ProbeNamespaces(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	unit := fmt.Sprintf("persona-ext-probe-%d.scope", time.Now().UnixNano())
	out, err := exec.CommandContext(ctx, "systemd-run", "--user", "--scope", "--quiet", "--collect", "--unit", unit,
		"-p", "MemoryMax=128M", "-p", "MemorySwapMax=0", "-p", "CPUQuota=20%", "--", initProgram(self), RunCommand, "--resource-check", "128", "20", unit, "--", "/bin/true").CombinedOutput()
	if err != nil {
		return strictFailure(cutShort(ctx, err), &ResourceUnavailable{Cause: errors.New(firstLine(out, err))})
	}
	return nil
}

// ProbeNamespaces verifies the unchanged filesystem/network boundary separately.
func ProbeNamespaces() error {
	s := Probe()
	if s.OS != "linux" || !s.Available() {
		return strictFailure(s.Transient, errors.New("independent Linux sandbox unavailable: "+s.Why))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "persona-strict-probe-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	hidden := filepath.Join(dir, "hidden")
	if err := os.WriteFile(hidden, []byte("private"), 0o600); err != nil {
		return err
	}
	ns, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		return err
	}
	args := []string{"--unshare-user", "--unshare-ipc", "--unshare-pid", "--unshare-net", "--unshare-uts", "--cap-drop", "ALL"}
	for _, d := range sandboxSystemDirs() {
		args = append(args, "--ro-bind-try", d, d)
	}
	args = append(args, "--ro-bind", "/proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp", "--remount-ro", "/", "--", "/bin/sh", "-c",
		`test ! -e "$1" && test "$(readlink /proc/self/ns/net)" != "$2" && ! touch /persona-probe-write`, "probe", hidden, ns)
	if out, err := exec.CommandContext(ctx, s.Bwrap, args...).CombinedOutput(); err != nil {
		return strictFailure(cutShort(ctx, err), fmt.Errorf("namespace/read-only enforcement unavailable: %s", firstLine(out, err)))
	}
	return nil
}

// VerifyResources checks the fresh scope before running a validator.
func VerifyResources(memoryMB, cpuPercent int, unit string) error {
	return sandboxinit.VerifyResources(memoryMB, cpuPercent, unit)
}
