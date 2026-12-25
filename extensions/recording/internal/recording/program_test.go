package recordingext

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var recordingHostEnvKeys = []string{
	"PERSONA_EXTENSION_SOCKET",
	"PERSONA_SESSION_BRIDGE_SOCKET", "PERSONA_AUDIO_BRIDGE_SOCKET",
	"PERSONA_TRANSCRIPTION_BRIDGE_SOCKET",
	"PERSONA_SESSION_BRIDGE_TOKEN", "PERSONA_AUDIO_BRIDGE_TOKEN",
	"PERSONA_TRANSCRIPTION_BRIDGE_TOKEN", captureTokenEnv,
}

func setRecordingBridgeEnv(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	for _, key := range recordingHostEnvKeys[1:4] {
		t.Setenv(key, filepath.Join(dir, strings.ToLower(key)+".sock"))
	}
	for _, key := range recordingHostEnvKeys[4:] {
		t.Setenv(key, "c5c-test-token")
	}
}

// TestNoPrivateServerImports locks the standalone-module boundary: production
// and test sources may import only the public SDK, the standard library and
// this module's own packages.
func TestNoPrivateServerImports(t *testing.T) {
	const (
		forbiddenServer = "github.com/nwverse/persona/server/"
		selfModule      = "github.com/nwverse/persona-extensions/extensions/recording"
		otherExtPrefix  = "github.com/nwverse/persona-extensions/extensions/"
	)
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(filePath string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(filePath, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, filePath, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		relFile, _ := filepath.Rel(root, filePath)
		for _, imp := range f.Imports {
			importPath := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(importPath, forbiddenServer) {
				t.Errorf("%s imports private server package %s", relFile, importPath)
			}
			if strings.HasPrefix(importPath, otherExtPrefix) && importPath != selfModule &&
				!strings.HasPrefix(importPath, selfModule+"/") {
				t.Errorf("%s imports another extension %s", relFile, importPath)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk sources: %v", err)
	}
}
