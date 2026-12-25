package nodekit

import (
	"os"
	"testing"

	"github.com/nwverse/persona/server/internal/compat"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == VisitorRunCommand { // the tests run this binary as personad
		os.Exit(RunVisitor(os.Args[2:], os.Stderr))
	}
	var home string
	if os.Getenv("PERSONA_NODE_TEST_ENV_CLEAN") == "" {
		_, legacyHome := compat.EnvNames("PERSONA_HOME")
		for _, k := range []string{
			"PERSONA_HOME", legacyHome, "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME",
		} {
			_ = os.Unsetenv(k)
		}
		if dir, err := os.MkdirTemp("", "persona-nodekit-test-home-"); err == nil {
			home = dir
			_ = os.Setenv("HOME", home)
		}
		_ = os.Setenv("PERSONA_NODE_TEST_ENV_CLEAN", "1")
	}
	code := m.Run()
	if home != "" {
		_ = os.RemoveAll(home)
	}
	os.Exit(code)
}
