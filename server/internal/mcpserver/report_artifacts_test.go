package mcpserver

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportArtifactArgsLocalResolutionAndSymlinkBoundary(t *testing.T) {
	base := t.TempDir()
	workspace := filepath.Join(base, "workspace")
	outside := filepath.Join(base, "outside")
	if err := os.MkdirAll(filepath.Join(workspace, "reports"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	inWorkspaceFile := filepath.Join(workspace, "reports", "result.txt")
	if err := os.WriteFile(inWorkspaceFile, []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	outsideFile := filepath.Join(outside, "secret-escape-7711.txt")
	if err := os.WriteFile(outsideFile, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Symlink staying inside workspace (allowed).
	inWorkspaceLink := filepath.Join(workspace, "alias.txt")
	if err := os.Symlink(inWorkspaceFile, inWorkspaceLink); err != nil {
		t.Skipf("symlink unsupported: %v", err)
	}
	// Direct file symlink escaping workspace (must be refused).
	escapeFileLink := filepath.Join(workspace, "escape-file-7711.txt")
	if err := os.Symlink(outsideFile, escapeFileLink); err != nil {
		t.Fatal(err)
	}
	// Symlinked directory escaping workspace (must be refused even for non-existent child).
	escapeDirLink := filepath.Join(workspace, "escape-dir-7711")
	if err := os.Symlink(outside, escapeDirLink); err != nil {
		t.Fatal(err)
	}
	// Dangling symlink pointing outside workspace (must be refused).
	danglingLink := filepath.Join(workspace, "dangling-7711.txt")
	if err := os.Symlink(filepath.Join(outside, "missing.txt"), danglingLink); err != nil {
		t.Fatal(err)
	}

	realInFile, err := filepath.EvalSymlinks(inWorkspaceFile)
	if err != nil {
		t.Fatal(err)
	}

	makePayload := func(kind, path, machineID string) json.RawMessage {
		art := map[string]any{"kind": kind, "path": path}
		if machineID != "" {
			art["machine_id"] = machineID
		}
		raw, err := json.Marshal(map[string]any{
			"kind": "done",
			"text": "completed",
			"criteria": []map[string]any{{
				"number":    1,
				"state":     "met",
				"evidence":  "attached",
				"artifacts": []map[string]any{art},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	extractPath := func(t *testing.T, raw json.RawMessage) string {
		t.Helper()
		var out struct {
			Criteria []struct {
				Artifacts []struct {
					Path string `json:"path"`
				} `json:"artifacts"`
			} `json:"criteria"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out.Criteria[0].Artifacts[0].Path
	}

	t.Run("resolves existing workspace-relative file", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload("file", "./reports/result.txt", ""), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != realInFile {
			t.Fatalf("resolved path = %q, want %q", p, realInFile)
		}
	})

	t.Run("resolves symlink staying inside workspace", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload(" FILE ", "alias.txt", ""), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != realInFile {
			t.Fatalf("resolved symlink path = %q, want %q", p, realInFile)
		}
	})

	t.Run("leaves nonexistent clean relative path for hub workspace check", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload("file", "reports/other.txt", ""), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != "reports/other.txt" {
			t.Fatalf("path = %q, want untouched relative path", p)
		}
	})

	t.Run("leaves remote machine relative path untouched for hub refusal", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload("file", "reports/result.txt", "remote-box"), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != "reports/result.txt" {
			t.Fatalf("remote path = %q, want untouched", p)
		}
	})

	t.Run("explicit same-machine id never rewrites relative path locally", func(t *testing.T) {
		got, err := reportArtifactArgs(makePayload("file", "reports/result.txt", "local-box"), workspace)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if p := extractPath(t, got); p != "reports/result.txt" {
			t.Fatalf("explicit machine_id path = %q, want untouched so hub refuses", p)
		}
	})

	t.Run("mixed-case JSON keys match EqualFold for resolution, symlink refusal, and Machine_ID protection", func(t *testing.T) {
		// Mixed-case clean relative file resolves locally.
		cleanMixed := json.RawMessage(`{"kind":"done","text":"ok","Criteria":[{"Number":1,"State":"met","Artifacts":[{"Kind":"FILE","Path":"reports/result.txt"}]}]}`)
		got, err := reportArtifactArgs(cleanMixed, workspace)
		if err != nil {
			t.Fatalf("mixed-case clean relative failed: %v", err)
		}
		if !strings.Contains(string(got), realInFile) {
			t.Fatalf("mixed-case clean relative not resolved: %s", got)
		}

		// Mixed-case symlink escape is still caught and refused without leaking path.
		escapeMixed := json.RawMessage(`{"kind":"done","text":"ok","Criteria":[{"Artifacts":[{"Kind":"image","Path":"escape-file-7711.txt"}]}]}`)
		_, err = reportArtifactArgs(escapeMixed, workspace)
		if err == nil || !strings.Contains(err.Error(), "symlink outside the workspace") || strings.Contains(err.Error(), "7711") {
			t.Fatalf("mixed-case symlink escape err = %v", err)
		}

		// Mixed-case Machine_ID prevents rewriting remote relative paths into local absolute paths.
		remoteMixed := json.RawMessage(`{"kind":"done","text":"ok","criteria":[{"artifacts":[{"kind":"file","path":"reports/result.txt","Machine_ID":"remote-box"}]}]}`)
		got, err = reportArtifactArgs(remoteMixed, workspace)
		if err != nil {
			t.Fatalf("mixed-case Machine_ID failed: %v", err)
		}
		if strings.Contains(string(got), workspace) {
			t.Fatalf("mixed-case Machine_ID rewrote remote path to local workspace: %s", got)
		}
	})

	t.Run("duplicate or case-conflicting JSON keys fail closed", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			raw  string
			want string
		}{
			{"duplicate path case variants", `{"criteria":[{"artifacts":[{"kind":"file","path":"reports/result.txt","Path":"escape-file-7711.txt"}]}]}`, `conflicting duplicate keys for "path"`},
			{"exact duplicate path keys", `{"criteria":[{"artifacts":[{"kind":"file","path":"reports/result.txt","path":"escape-file-7711.txt"}]}]}`, `conflicting duplicate keys for "path"`},
			{"duplicate machine_id case variants", `{"criteria":[{"artifacts":[{"kind":"file","path":"reports/result.txt","machine_id":"","Machine_ID":"remote-box"}]}]}`, `conflicting duplicate keys for "machine_id"`},
			{"duplicate criteria case variants", `{"criteria":[],"Criteria":[{"artifacts":[{"kind":"file","path":"escape-file-7711.txt"}]}]}`, `conflicting duplicate keys for "criteria"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := reportArtifactArgs(json.RawMessage(tc.raw), workspace)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want containing %q", err, tc.want)
				}
				if strings.Contains(err.Error(), "7711") {
					t.Fatalf("error leaked path content: %v", err)
				}
			})
		}
	})

	t.Run("root, symlink-to-root, and unverifiable local cwd fail closed instead of falling through", func(t *testing.T) {
		rootLink := filepath.Join(base, "root-link")
		if err := os.Symlink(string(filepath.Separator), rootLink); err != nil {
			t.Fatalf("create root symlink: %v", err)
		}
		missingCwd := filepath.Join(base, "does-not-exist-cwd")
		for _, tc := range []struct {
			name string
			cwd  string
		}{
			{"root directory cwd", string(filepath.Separator)},
			{"symlink to root cwd", rootLink},
			{"missing cwd where EvalSymlinks fails", missingCwd},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := reportArtifactArgs(makePayload("file", "reports/secret-7711.txt", ""), tc.cwd)
				if err == nil || !strings.Contains(err.Error(), "absolute file path required") {
					t.Fatalf("cwd %q err = %v, want refusal", tc.cwd, err)
				}
				if strings.Contains(err.Error(), "7711") || strings.Contains(err.Error(), "does-not-exist-cwd") {
					t.Fatalf("error leaked path content: %v", err)
				}
			})
		}
	})

	for _, tc := range []struct {
		name     string
		path     string
		wantPart string
	}{
		{"parent traversal", "../outside/secret-escape-7711.txt", "absolute file path required"},
		{"tilde home", "~/secret-escape-7711.txt", "absolute file path required"},
		{"dot only", ".", "absolute file path required"},
		{"control character", "reports/secret-escape-7711\n.txt", "control characters"},
		{"leading whitespace POSIX absolute", " /etc/secret-escape-7711", "absolute file path required"},
		{"leading whitespace Windows absolute", ` C:\Windows\secret-escape-7711`, "absolute file path required"},
		{"Windows single-backslash root-relative", `\reports\secret-escape-7711.png`, "absolute file path required"},
		{"leading whitespace Windows root-relative", ` \reports\secret-escape-7711.png`, "absolute file path required"},
		{"direct file symlink escape", "escape-file-7711.txt", "symlink outside the workspace"},
		{"parent directory symlink escape with nonexistent child", "escape-dir-7711/new-file.txt", "symlink outside the workspace"},
		{"dangling symlink escape", "dangling-7711.txt", "unresolvable symlink"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			_, err := reportArtifactArgs(makePayload("image", tc.path, ""), workspace)
			if err == nil {
				t.Fatal("expected refusal")
			}
			if !strings.Contains(err.Error(), tc.wantPart) {
				t.Errorf("error %q missing %q", err.Error(), tc.wantPart)
			}
			if strings.Contains(err.Error(), "7711") {
				t.Errorf("error leaked caller path: %v", err)
			}
		})
	}
}
