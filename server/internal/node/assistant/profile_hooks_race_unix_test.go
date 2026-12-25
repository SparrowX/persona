//go:build !windows

package assistant

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func waitForProfile(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for !ok() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", what)
		case <-ticker.C:
		}
	}
}

// Two starts share one launcher profile. Hold the first start's source read
// open until the second has a chance to run: it must not start before the seed
// is complete, and a failed seed must remain retryable.
func TestAssistantProfileSeedSerializesConcurrentStarts(t *testing.T) {
	home := t.TempDir()
	source := filepath.Join(home, ".claude")
	if err := os.MkdirAll(source, 0o700); err != nil {
		t.Fatal(err)
	}
	fifo := filepath.Join(source, "settings.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	settings := []byte(`{"hooks":{"PermissionRequest":[{"matcher":"Bash","hooks":[{"type":"command","command":"extension hook --persona-extension=agent-bypass-allow"}]}]}}`)
	release := make(chan struct{})
	writerDone := make(chan error, 1)
	go func() {
		file, err := os.OpenFile(fifo, os.O_WRONLY, 0)
		if err == nil {
			<-release
			_, err = file.Write(settings)
		}
		// Replace the FIFO before closing it: the first reader keeps its open file, and later startup reads see a regular file.
		regular := fifo + ".regular"
		if err == nil {
			err = os.WriteFile(regular, settings, 0o600)
		}
		if err == nil {
			err = os.Rename(regular, fifo)
		}
		if file != nil {
			if closeErr := file.Close(); err == nil {
				err = closeErr
			}
		}
		writerDone <- err
	}()

	var mu sync.Mutex
	profile := filepath.Join(t.TempDir(), "profiles", "claude")
	start := func(ch chan<- error) {
		ch <- PrepareProfile(&mu, profile, source, source, []string{source}, nil, nil, nil)
	}
	first := make(chan error, 1)
	go start(first)
	waitForProfile(t, "first start to create the profile", func() bool {
		_, err := os.Stat(profile)
		return err == nil
	})
	second := make(chan error, 1)
	go start(second)
	returnedEarly := false
	select {
	case err := <-second:
		returnedEarly = true
		if err != nil {
			t.Fatalf("second start failed before the source was released: %v", err)
		}
	case <-time.After(400 * time.Millisecond):
	}
	close(release)
	wait := func(ch chan error) {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("a start remained blocked after the source was released")
		}
	}
	wait(first)
	if !returnedEarly {
		wait(second)
	}
	if err := <-writerDone; err != nil {
		t.Fatal(err)
	}
	if returnedEarly {
		t.Fatal("second start returned before the first start finished seeding the shared profile")
	}
	path := filepath.Join(profile, "settings.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
}
