package sandboxinit

import (
	"os"
	"strings"
	"testing"
)

func TestStrictResourceFilesV1AndV2(t *testing.T) {
	unit := "persona-ext-example.scope"
	cases := []struct {
		name, cg, mounts string
		files            map[string]string
	}{
		{"v1", "7:memory:/user/" + unit + "\n6:cpu,cpuacct:/user/" + unit, "1 0 0:1 / /memory rw - cgroup cgroup rw,memory\n2 0 0:2 / /cpu rw - cgroup cgroup rw,cpu,cpuacct", map[string]string{"/memory/user/" + unit + "/memory.limit_in_bytes": "134217728", "/memory/user/" + unit + "/memory.memsw.limit_in_bytes": "134217728", "/cpu/user/" + unit + "/cpu.cfs_quota_us": "20000", "/cpu/user/" + unit + "/cpu.cfs_period_us": "100000"}},
		{"v2", "0::/user/" + unit, "1 0 0:1 / /cg rw - cgroup2 cgroup rw", map[string]string{"/cg/user/" + unit + "/memory.max": "134217728", "/cg/user/" + unit + "/memory.swap.max": "0", "/cg/user/" + unit + "/cpu.max": "20000 100000"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			read := func(p string) ([]byte, error) {
				v, ok := tc.files[p]
				if !ok {
					return nil, os.ErrNotExist
				}
				return []byte(v), nil
			}
			if err := verifyResourceFiles(tc.cg, tc.mounts, 128, 20, unit, read); err != nil {
				t.Fatal(err)
			}
			if err := verifyResourceFiles(strings.ReplaceAll(tc.cg, unit, "shared.scope"), tc.mounts, 128, 20, unit, read); err == nil {
				t.Fatal("accepted shared controller membership")
			}
			for p, v := range tc.files {
				tc.files[p] = "max"
				if err := verifyResourceFiles(tc.cg, tc.mounts, 128, 20, unit, read); err == nil {
					t.Errorf("accepted unenforced %s", p)
				}
				tc.files[p] = v
			}
			if err := verifyResourceFiles(tc.cg, "", 128, 20, unit, read); err == nil {
				t.Fatal("accepted missing controllers")
			}
		})
	}
}

func TestStrictResourceFilesMultiMountAndHybrid(t *testing.T) {
	unit := "persona-ext-example.scope"
	v2Files := map[string]string{
		"/sys/fs/cgroup/user/" + unit + "/memory.max":      "134217728",
		"/sys/fs/cgroup/user/" + unit + "/memory.swap.max": "0",
		"/sys/fs/cgroup/user/" + unit + "/cpu.max":         "20000 100000",
	}
	v1Files := map[string]string{
		"/sys/fs/cgroup/memory/user/" + unit + "/memory.limit_in_bytes":       "134217728",
		"/sys/fs/cgroup/memory/user/" + unit + "/memory.memsw.limit_in_bytes": "134217728",
		"/sys/fs/cgroup/cpu/user/" + unit + "/cpu.cfs_quota_us":               "20000",
		"/sys/fs/cgroup/cpu/user/" + unit + "/cpu.cfs_period_us":              "100000",
	}
	reader := func(files map[string]string) func(string) ([]byte, error) {
		return func(p string) ([]byte, error) {
			v, ok := files[p]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(v), nil
		}
	}

	t.Run("v2 mount listed after container bind mount", func(t *testing.T) {
		cg := "0::/user/" + unit
		mounts := strings.Join([]string{
			"30 20 0:28 /docker/abc /var/lib/docker/cgroup rw - cgroup2 cgroup rw",
			"31 20 0:28 / /sys/fs/cgroup rw - cgroup2 cgroup rw",
		}, "\n")
		if err := verifyResourceFiles(cg, mounts, 128, 20, unit, reader(v2Files)); err != nil {
			t.Fatalf("unexpected error with preceding unrelated cgroup2 mount: %v", err)
		}
		onlyOutside := "30 20 0:28 /docker/abc /var/lib/docker/cgroup rw - cgroup2 cgroup rw"
		if err := verifyResourceFiles(cg, onlyOutside, 128, 20, unit, reader(v2Files)); err == nil {
			t.Fatal("accepted cgroup outside all mounts")
		}
	})

	t.Run("v1 mounts listed after container bind mounts", func(t *testing.T) {
		cg := "7:memory:/user/" + unit + "\n6:cpu,cpuacct:/user/" + unit
		mounts := strings.Join([]string{
			"30 20 0:28 /docker/abc /var/lib/docker/memory rw - cgroup cgroup rw,memory",
			"31 20 0:28 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory",
			"32 20 0:29 /docker/abc /var/lib/docker/cpu rw - cgroup cgroup rw,cpu,cpuacct",
			"33 20 0:29 / /sys/fs/cgroup/cpu rw - cgroup cgroup rw,cpu,cpuacct",
		}, "\n")
		if err := verifyResourceFiles(cg, mounts, 128, 20, unit, reader(v1Files)); err != nil {
			t.Fatalf("unexpected error with preceding unrelated v1 mounts: %v", err)
		}
	})

	t.Run("hybrid v1 controllers alongside v2 unified hierarchy", func(t *testing.T) {
		cg := strings.Join([]string{
			"8:memory:/user/" + unit,
			"7:cpu,cpuacct:/user/" + unit,
			"0::/user/" + unit,
		}, "\n")
		mounts := strings.Join([]string{
			"30 20 0:27 / /sys/fs/cgroup/unified rw - cgroup2 cgroup2 rw",
			"31 20 0:28 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory",
			"32 20 0:29 / /sys/fs/cgroup/cpu rw - cgroup cgroup rw,cpu,cpuacct",
		}, "\n")
		if err := verifyResourceFiles(cg, mounts, 128, 20, unit, reader(v1Files)); err != nil {
			t.Fatalf("unexpected error on hybrid host: %v", err)
		}
		sharedMem := strings.Replace(cg, "8:memory:/user/"+unit, "8:memory:/user/shared.scope", 1)
		if err := verifyResourceFiles(sharedMem, mounts, 128, 20, unit, reader(v1Files)); err == nil {
			t.Fatal("accepted shared v1 memory controller on hybrid host")
		}
	})

	t.Run("partial hybrid memory on v1 and cpu on v2", func(t *testing.T) {
		cg := "8:memory:/user/" + unit + "\n0::/user/" + unit
		mounts := strings.Join([]string{
			"30 20 0:27 / /sys/fs/cgroup rw - cgroup2 cgroup2 rw",
			"31 20 0:28 / /sys/fs/cgroup/memory rw - cgroup cgroup rw,memory",
		}, "\n")
		mixed := map[string]string{
			"/sys/fs/cgroup/memory/user/" + unit + "/memory.limit_in_bytes":       "134217728",
			"/sys/fs/cgroup/memory/user/" + unit + "/memory.memsw.limit_in_bytes": "134217728",
			"/sys/fs/cgroup/user/" + unit + "/cpu.max":                            "20000 100000",
		}
		if err := verifyResourceFiles(cg, mounts, 128, 20, unit, reader(mixed)); err != nil {
			t.Fatalf("unexpected error on partial hybrid host: %v", err)
		}
	})
}
