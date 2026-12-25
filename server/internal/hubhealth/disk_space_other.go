//go:build !linux && !darwin

package hubhealth

// statDisk: this system's disks are not read.
func statDisk(string) DiskSpace { return DiskSpace{} }
