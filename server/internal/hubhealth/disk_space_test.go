package hubhealth

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDiskSpaceOf(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("this system's disks are not read")
	}
	dir := t.TempDir()
	open := diskSpaceOf(dir)
	if open.total <= 0 || open.free < 0 || open.free > open.total || open.disk == 0 {
		t.Fatalf("the temporary directory's disk: %+v", open)
	}
	for _, gone := range []string{"", filepath.Join(dir, "gone"), filepath.Join(dir, "gone", "deeper")} {
		if got := diskSpaceOf(gone); got != (DiskSpace{}) {
			t.Errorf("%q is not here, and its disk was told: %+v", gone, got)
		}
	}
	// A directory closed to this user, as Docker's volumes are.
	if os.Getuid() == 0 || runtime.GOOS != "linux" {
		t.Skip("needs a Linux user without root's rights")
	}
	closed := filepath.Join(dir, "docker")
	if err := os.MkdirAll(filepath.Join(closed, "volumes", "pg"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(closed, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(closed, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(closed, 0o755) })
	for _, p := range []string{filepath.Join(closed, "volumes", "pg"), filepath.Join(link, "volumes", "pg")} {
		if got := diskSpaceOf(p); got.disk != open.disk || got.total != open.total {
			t.Errorf("%s: %+v, want the disk of %+v", p, got, open)
		}
	}
}

func TestNearestMount(t *testing.T) {
	const table = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
30 22 8:17 / /var/lib/docker rw - ext4 /dev/sdb1 rw
31 30 0:52 / /var/lib/docker/overlay2/x/merged rw - overlay overlay rw
32 22 8:33 / /mnt/with\040space rw - xfs /dev/sdc1 rw
bad line
`
	for dir, want := range map[string]string{
		"/var/lib/docker/volumes/persona-pgdata/_data": "/var/lib/docker",
		"/var/lib/docker":          "/var/lib/docker",
		"/var/lib/docker-other/pg": "/",
		"/mnt/with space/pg":       "/mnt/with space",
		"/srv/pg":                  "/",
	} {
		if got, ok := nearestMount([]byte(table), dir); !ok || got != want {
			t.Errorf("%s is on %q, want %q", dir, got, want)
		}
	}
	if got, ok := nearestMount(nil, "/srv"); ok {
		t.Errorf("an empty table told %q", got)
	}
}
