//go:build windows

package procinfo

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Parent returns pid's parent process ID on Windows via NtQueryInformationProcess(ProcessBasicInformation).
// Because Windows does not reparent orphaned processes and reuses PIDs aggressively, if the recorded
// parent PID is currently alive with a creation time strictly after pid's creation time, the original
// parent has exited and its PID was reused; Parent returns ErrUnknown so lineage walks stop safely.
func Parent(pid int) (int, error) {
	if pid <= 0 {
		return 0, fmt.Errorf("invalid pid %d", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, err
	}
	defer windows.CloseHandle(h)
	if exitCode(h) != stillActive {
		return 0, fmt.Errorf("process %d has exited", pid)
	}
	childCreated := createdTicks(h)
	var info windows.PROCESS_BASIC_INFORMATION
	if err := windows.NtQueryInformationProcess(
		h,
		windows.ProcessBasicInformation,
		unsafe.Pointer(&info),
		uint32(unsafe.Sizeof(info)),
		nil,
	); err != nil {
		return 0, err
	}
	ppid := int(info.InheritedFromUniqueProcessId)
	if ppid <= 0 || ppid == pid {
		return 0, ErrUnknown
	}
	if childCreated > 0 && parentReused(ppid, childCreated) {
		return 0, ErrUnknown
	}
	return ppid, nil
}

func createdTicks(h windows.Handle) uint64 {
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) != nil {
		return 0
	}
	return uint64(created.HighDateTime)<<32 | uint64(created.LowDateTime)
}

func parentReused(ppid int, childCreated uint64) bool {
	ph, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(ppid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(ph)
	if exitCode(ph) != stillActive {
		return false
	}
	parentCreated := createdTicks(ph)
	return parentCreated > 0 && parentCreated > childCreated
}
