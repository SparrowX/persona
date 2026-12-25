package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	recordingext "github.com/nwverse/persona-extensions/extensions/recording/internal/recording"
	"github.com/nwverse/persona/sdk/go/exttest"
)

func setRecordingTestBridgeEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{
		"PERSONA_SESSION_BRIDGE_SOCKET",
		"PERSONA_AUDIO_BRIDGE_SOCKET",
		"PERSONA_TRANSCRIPTION_BRIDGE_SOCKET",
	} {
		t.Setenv(key, filepath.Join(dir, strings.ToLower(key)+".sock"))
	}
	for _, key := range []string{
		"PERSONA_SESSION_BRIDGE_TOKEN",
		"PERSONA_AUDIO_BRIDGE_TOKEN",
		"PERSONA_TRANSCRIPTION_BRIDGE_TOKEN",
		"PERSONA_RECORDING_CAPTURE_TOKEN",
	} {
		t.Setenv(key, "recording-market-test-token")
	}
}

// TestPackagedManifestPreservesRecordingContract verifies the packaged manifest
// drops source-only fields (tags, replaces, icon) and preserves the exact
// runtime, permissions, and 23 recording API routes expected by the host.
func TestPackagedManifestPreservesRecordingContract(t *testing.T) {
	var got map[string]any
	if err := json.Unmarshal(manifest, &got); err != nil {
		t.Fatal(err)
	}
	for _, stripped := range []string{"icon", "tags", "replaces"} {
		if _, present := got[stripped]; present {
			t.Fatalf("packaged manifest still carries source-only field %q", stripped)
		}
	}
	if got["id"] != "recording" {
		t.Fatalf("id = %v, want recording", got["id"])
	}
	wantRuntime := map[string]any{
		"command": map[string]any{
			"linux-amd64":  "bin/recording-linux-amd64",
			"linux-arm64":  "bin/recording-linux-arm64",
			"darwin-amd64": "bin/recording-darwin-amd64",
			"darwin-arm64": "bin/recording-darwin-arm64",
		},
		"rpc":  "stdio",
		"http": true,
	}
	if !reflect.DeepEqual(got["runtime"], wantRuntime) {
		t.Fatalf("runtime changed:\n got %#v\nwant %#v", got["runtime"], wantRuntime)
	}
	wantPermissions := map[string]any{
		"hub": []any{"kb.read", "models"},
	}
	if !reflect.DeepEqual(got["permissions"], wantPermissions) {
		t.Fatalf("permissions changed:\n got %#v\nwant %#v", got["permissions"], wantPermissions)
	}
	contributes, ok := got["contributes"].(map[string]any)
	if !ok {
		t.Fatalf("contributes is %T", got["contributes"])
	}
	apis, ok := contributes["api"].([]any)
	if !ok || len(apis) != 1 {
		t.Fatalf("contributes.api = %#v", contributes["api"])
	}
	apiItem, ok := apis[0].(map[string]any)
	if !ok {
		t.Fatalf("contributes.api[0] is %T", apis[0])
	}
	routes, ok := apiItem["routes"].([]any)
	if !ok || len(routes) != 23 {
		t.Fatalf("contributes.api[0].routes len = %d, want 23", len(routes))
	}
}

func TestStandaloneProgramConformance(t *testing.T) {
	setRecordingTestBridgeEnv(t)
	p := recordingext.ProgramWithManifest(manifest)
	if p.ID != "recording" {
		t.Fatalf("program id = %q, want recording", p.ID)
	}
	if len(p.Manifest) == 0 {
		t.Fatal("program manifest is empty")
	}
	exttest.Check(t, manifest, exttest.Serve(t, p))
}

func TestStandaloneBinaryBuildAndManifestProbe(t *testing.T) {
	setRecordingTestBridgeEnv(t)
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not available")
	}
	moduleRoot, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(t.TempDir(), "recording")
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, goBin, "build", "-o", bin, ".")
	build.Dir = moduleRoot
	build.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build .: %v\n%s", err, out)
	}
	probeCtx, cancelProbe := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelProbe()
	probe := exec.CommandContext(probeCtx, bin, "manifest")
	probe.Dir = moduleRoot
	out, err := probe.Output()
	if err != nil {
		t.Fatalf("recording manifest: %v", err)
	}
	if !bytes.Contains(out, []byte(`"id":"recording"`)) && !bytes.Contains(out, []byte(`"id": "recording"`)) {
		t.Fatalf("manifest probe output missing recording id: %s", out)
	}
	sock := filepath.Join(t.TempDir(), "recording.sock")
	serveCtx, cancelServe := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancelServe()
	serve := exec.CommandContext(serveCtx, bin)
	serve.Stdin = strings.NewReader("{\"id\":\"1\",\"method\":\"initialize\",\"params\":{\"protocol\":1}}\n")
	serve.Dir = moduleRoot
	serve.Env = append(os.Environ(), "GOWORK=off", "GOPROXY=off", "PERSONA_EXTENSION_SOCKET="+sock)
	if out, err := serve.CombinedOutput(); err != nil {
		t.Fatalf("recording stdio init + EOF: %v\n%s", err, out)
	}
}
