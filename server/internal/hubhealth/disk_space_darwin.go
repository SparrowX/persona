package hubhealth

import "golang.org/x/sys/unix"

// blockSize is the size of the blocks statfs counts in.
func blockSize(fs *unix.Statfs_t) int64 { return int64(fs.Bsize) }
