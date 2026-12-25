package hubhealth

import "golang.org/x/sys/unix"

// blockSize is the size of the blocks statfs counts in: the fragment's where the file system names one. The block size
// itself is only what it likes to be read in, which a FUSE share can put at a megabyte.
func blockSize(fs *unix.Statfs_t) int64 {
	if fs.Frsize > 0 {
		return fs.Frsize
	}
	return fs.Bsize
}
