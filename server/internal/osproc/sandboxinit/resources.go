package sandboxinit

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// VerifyResources is executed INSIDE the fresh scope, BEFORE bubblewrap or the engine.
// It verifies effective kernel files and membership in this exact scope, never just
// systemd's cached property values. No guest has started when it fails.
func VerifyResources(memoryMB, cpuPercent int, unit string) error {
	if memoryMB <= 0 || cpuPercent <= 0 || !strings.HasPrefix(unit, "persona-ext-") || !strings.HasSuffix(unit, ".scope") || strings.ContainsAny(unit, "/\\") {
		return errors.New("invalid independent resource scope")
	}
	cg, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return err
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return err
	}
	return verifyResourceFiles(string(cg), string(mounts), memoryMB, cpuPercent, unit, os.ReadFile)
}

func verifyResourceFiles(cgroups, mounts string, memoryMB, cpuPercent int, unit string, read func(string) ([]byte, error)) error {
	paths := map[string]string{}
	for _, line := range strings.Split(cgroups, "\n") {
		v := strings.SplitN(line, ":", 3)
		if len(v) != 3 {
			continue
		}
		if v[0] == "0" && v[1] == "" {
			paths["v2"] = v[2]
		}
		for _, c := range strings.Split(v[1], ",") {
			paths[c] = v[2]
		}
	}
	file := func(controller, name string) (string, error) {
		cg := paths[controller]
		if filepath.Base(cg) != unit {
			return "", fmt.Errorf("%s controller is not delegated to this extension scope", controller)
		}
		sawOutside := false
		for _, line := range strings.Split(mounts, "\n") {
			parts := strings.SplitN(line, " - ", 2)
			if len(parts) != 2 {
				continue
			}
			left, right := strings.Fields(parts[0]), strings.Fields(parts[1])
			if len(left) < 5 || len(right) < 3 {
				continue
			}
			if (controller == "v2" && right[0] != "cgroup2") || (controller != "v2" && (right[0] != "cgroup" || !ContainsController(right[2], controller))) {
				continue
			}
			rel, err := filepath.Rel(left[3], cg)
			if err != nil || !filepath.IsLocal(rel) {
				sawOutside = true
				continue
			}
			return filepath.Join(left[4], rel, name), nil
		}
		if sawOutside {
			return "", errors.New("resource cgroup is outside its mount")
		}
		return "", fmt.Errorf("%s resource mount unavailable", controller)
	}
	number := func(c, name string) (int64, error) {
		p, err := file(c, name)
		if err != nil {
			return 0, err
		}
		b, err := read(p)
		if err != nil {
			return 0, err
		}
		return strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	}
	limit := int64(memoryMB) << 20
	if paths["memory"] != "" {
		m, err := number("memory", "memory.limit_in_bytes")
		if err != nil {
			return err
		}
		if m <= 0 || m > limit {
			return errors.New("independent memory limit exceeds budget")
		}
		memsw, err := number("memory", "memory.memsw.limit_in_bytes")
		if err != nil || memsw > m || memsw <= 0 {
			return errors.New("independent swap denial unavailable")
		}
	} else if paths["v2"] != "" {
		m, err := number("v2", "memory.max")
		if err != nil || m <= 0 || m > limit {
			return errors.New("independent memory.max unavailable or exceeds budget")
		}
		swap, err := number("v2", "memory.swap.max")
		if err != nil || swap != 0 {
			return errors.New("independent swap denial unavailable")
		}
	} else {
		return errors.New("memory controller is not delegated to this extension scope")
	}
	if paths["cpu"] != "" {
		q, err := number("cpu", "cpu.cfs_quota_us")
		if err != nil {
			return err
		}
		period, err := number("cpu", "cpu.cfs_period_us")
		if err != nil {
			return err
		}
		if q <= 0 || period <= 0 || q*100 > period*int64(cpuPercent) {
			return errors.New("independent CPU quota unavailable or exceeds budget")
		}
		return nil
	}
	if paths["v2"] != "" {
		p, err := file("v2", "cpu.max")
		if err != nil {
			return err
		}
		b, err := read(p)
		if err != nil {
			return err
		}
		v := strings.Fields(string(b))
		if len(v) != 2 {
			return errors.New("cpu.max unavailable")
		}
		q, e1 := strconv.ParseInt(v[0], 10, 64)
		period, e2 := strconv.ParseInt(v[1], 10, 64)
		if e1 != nil || e2 != nil || q <= 0 || period <= 0 || q*100 > period*int64(cpuPercent) {
			return errors.New("independent CPU quota unavailable or exceeds budget")
		}
		return nil
	}
	return errors.New("cpu controller is not delegated to this extension scope")
}

// ContainsController checks an exact name in a cgroup controller list.
func ContainsController(s, c string) bool {
	for _, v := range strings.Split(s, ",") {
		if v == c {
			return true
		}
	}
	return false
}
