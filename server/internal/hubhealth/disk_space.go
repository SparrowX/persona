package hubhealth

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// DiskSpace is what is left on a writable disk, free as df's available; the zero value is a disk that is not seen.
type DiskSpace struct {
	disk        uint64 // the device, to tell two disks apart
	free, total int64
}

// NewDiskSpace is a look at the disk with this device number: its free and total bytes.
func NewDiskSpace(disk uint64, free, total int64) DiskSpace { return DiskSpace{disk, free, total} }

// sharesWith: d and other are one disk, or volumes that share one pool of free space under device numbers of their own
// (btrfs, APFS, ZFS), which show in having the same space left, give or take what is written between two reads. Two
// disks that are both full read as one until one has room.
func (d DiskSpace) sharesWith(other DiskSpace) bool {
	const between = int64(64) << 20
	return d.total > 0 && other.total > 0 && (d.disk == other.disk || max(d.free, other.free)-min(d.free, other.free) < between)
}

// diskSpaceOf is the space of the disk that holds dir. This user may have no access to dir (a database's files,
// Docker's volumes): the table of mounts still says which disk it is on (Linux). A disk that cannot be told is not
// guessed: dir is not on this computer, its disk is read-only, or this system is not read.
func diskSpaceOf(dir string) DiskSpace {
	if dir == "" {
		return DiskSpace{}
	}
	if d := statDisk(dir); d.total > 0 {
		return d
	}
	if mount, ok := mountHolding(dir); ok {
		return statDisk(mount)
	}
	return DiskSpace{}
}

// mountHolding is the mount point dir is under, when dir is there but closed to this user.
func mountHolding(dir string) (string, bool) {
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrPermission) {
		return "", false // open to this user, or not on this computer
	}
	table, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", false
	}
	rest := ""
	for at := filepath.Clean(dir); ; at = filepath.Dir(at) { // what of the path can be followed, links and all
		if real, err := filepath.EvalSymlinks(at); err == nil {
			return nearestMount(table, filepath.Join(real, rest))
		}
		if at == filepath.Dir(at) {
			return "", false
		}
		rest = filepath.Join(filepath.Base(at), rest)
	}
}

// mountEscapes undoes what the kernel escapes in a mount point.
var mountEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\043`, "#", `\134`, `\`)

// nearestMount is the longest mount point in mountinfo that holds dir.
func nearestMount(mountinfo []byte, dir string) (string, bool) {
	nearest := ""
	for _, line := range strings.Split(string(mountinfo), "\n") {
		f := strings.Fields(line)
		if len(f) < 5 {
			continue
		}
		point := mountEscapes.Replace(f[4])
		if len(point) >= len(nearest) && (dir == point || strings.HasPrefix(dir, strings.TrimSuffix(point, "/")+"/")) {
			nearest = point
		}
	}
	return nearest, nearest != ""
}
