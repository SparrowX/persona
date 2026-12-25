//go:build !windows

package extmgr

import "syscall"

func healthClaimDiskFreeBytes(path string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, err
	}
	available := int64(stat.Bavail) * int64(stat.Bsize)
	if available < 0 {
		return 0, syscall.EINVAL
	}
	return available, nil
}
