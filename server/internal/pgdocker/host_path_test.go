package pgdocker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestHostPath(t *testing.T) {
	here := t.TempDir()
	closed := filepath.Join(here, "pgsql", "data")
	if err := os.MkdirAll(closed, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(closed), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(closed), 0o700) })
	const volume = "/var/lib/postgresql\n/var/lib/docker/volumes/persona-pgdata/_data\n/etc/extra\n/srv/extra\n\n"
	for _, tc := range []struct {
		name, url, dir string
		names, mounts  string // what docker answers; names "!": docker does not
		want           string
	}{
		{"in a container here", "postgres://persona:pw@127.0.0.1:18661/persona?sslmode=disable", "/var/lib/postgresql/18/docker", "persona-postgres\n", volume, "/var/lib/docker/volumes/persona-pgdata/_data/18/docker"},
		{"the mount itself", "postgres://localhost:18661/persona", "/var/lib/postgresql", "db\n", volume, "/var/lib/docker/volumes/persona-pgdata/_data"},
		{"inside the container only", "postgres://127.0.0.1:18661/persona", "/var/lib/postgresql-other/data", "db\n", volume, ""},
		{"two containers", "postgres://127.0.0.1:18661/persona", "/var/lib/postgresql/18/docker", "a\nb\n", volume, ""},
		{"runs here on its own", "postgres://127.0.0.1/persona", here, "", "", here},
		{"here, and no docker", "postgres://[::1]:5432/persona", here, "!", "", here},
		{"closed to this user", "postgres://127.0.0.1:5432/persona", closed, "", "", closed},
		{"closed, and docker does not say", "postgres://127.0.0.1:5432/persona", closed, "!", "", ""},
		{"a directory that is not here", "postgres://127.0.0.1:5432/persona", here + "/gone", "!", "", ""},
		{"on another computer", "postgres://db.example:5432/persona", here, "", "", ""},
		{"sent elsewhere by the query", "postgres://127.0.0.1:5432/persona?host=db.example", here, "", "", ""},
		{"no directory told", "postgres://127.0.0.1:5432/persona", "", "", "", ""},
	} {
		if tc.dir == closed && (os.Getuid() == 0 || runtime.GOOS == "windows") {
			continue // nothing is closed to this user
		}
		run := func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
			switch {
			case tc.names == "!":
				return []byte("not found"), errors.New("exit status 127")
			case name == "docker" && args[0] == "ps":
				if want := map[bool]string{true: "publish=18661", false: "publish=5432"}[strings.Contains(tc.url, ":18661")]; args[2] != want {
					t.Errorf("%s: asked docker for %q, want %q", tc.name, args[2], want)
				}
				return []byte(tc.names), nil
			case name == "docker" && args[0] == "inspect":
				return []byte(tc.mounts), nil
			}
			t.Fatalf("%s: ran %s %v", tc.name, name, args)
			return nil, nil
		}
		if got, ok := HostPath(t.Context(), run, tc.url, tc.dir); got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: %q %v, want %q", tc.name, got, ok, tc.want)
		}
	}
}
