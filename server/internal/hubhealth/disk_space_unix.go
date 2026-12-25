//go:build linux || darwin

package hubhealth

import "golang.org/x/sys/unix"

// statDisk is statfs of the disk that holds dir; a read-only one (an image) is none that fills.
func statDisk(dir string) DiskSpace {
	var fs unix.Statfs_t
	var at unix.Stat_t
	if unix.Statfs(dir, &fs) != nil || unix.Stat(dir, &at) != nil || blockSize(&fs) <= 0 || unix.Access(dir, unix.W_OK) == unix.EROFS {
		return DiskSpace{}
	}
	size, free := uint64(blockSize(&fs)), uint64(fs.Bavail)
	used := fs.Blocks - min(fs.Bfree, fs.Blocks)
	return NewDiskSpace(uint64(at.Dev), int64(free*size), int64((used+free)*size)) //nolint:unconvert // Dev is an int32 on macOS
}
