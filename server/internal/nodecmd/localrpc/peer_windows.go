//go:build windows

package localrpc

import (
	"fmt"
	"net"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// sioAfUnixGetPeerPid is Windows's SIO_AF_UNIX_GETPEERPID (afunix.h):
// IOC_OUT (0x40000000) | IOC_VENDOR (0x18000000) | 256.
const sioAfUnixGetPeerPid = 0x58000100

var procGetNamedPipeClientProcessId = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetNamedPipeClientProcessId")

type fdConn interface {
	Fd() uintptr
}

// PeerPID is the process at the other end of a Windows AF_UNIX socket (SIO_AF_UNIX_GETPEERPID)
// or named pipe connection (GetNamedPipeClientProcessId).
func PeerPID(c net.Conn) (int, error) {
	if uc, ok := c.(*net.UnixConn); ok {
		return unixPeerPID(uc)
	}
	if fc, ok := c.(fdConn); ok {
		return pipePeerPID(c, fc)
	}
	return 0, fmt.Errorf("not a unix socket or named pipe")
}

func unixPeerPID(uc *net.UnixConn) (int, error) {
	raw, err := uc.SyscallConn()
	if err != nil {
		return 0, err
	}
	var pid uint32
	var returned uint32
	var serr error
	if err := raw.Control(func(fd uintptr) {
		serr = windows.WSAIoctl(
			windows.Handle(fd),
			sioAfUnixGetPeerPid,
			nil,
			0,
			(*byte)(unsafe.Pointer(&pid)),
			uint32(unsafe.Sizeof(pid)),
			&returned,
			nil,
			0,
		)
	}); err != nil {
		return 0, err
	}
	if serr != nil {
		return 0, serr
	}
	// Windows afunix.sys populates pid while leaving lpcbBytesReturned as 0,
	// so validate pid directly instead of requiring returned == sizeof(pid).
	if pid == 0 {
		return 0, fmt.Errorf("SIO_AF_UNIX_GETPEERPID returned invalid pid")
	}
	return int(pid), nil
}

func pipePeerPID(c net.Conn, fc fdConn) (int, error) {
	h := windows.Handle(fc.Fd())
	if h == 0 || h == windows.InvalidHandle {
		return 0, fmt.Errorf("invalid pipe handle")
	}
	var pid uint32
	r1, _, e1 := procGetNamedPipeClientProcessId.Call(uintptr(h), uintptr(unsafe.Pointer(&pid)))
	runtime.KeepAlive(c)
	if r1 == 0 {
		if e1 != nil && e1 != windows.ERROR_SUCCESS {
			return 0, e1
		}
		return 0, fmt.Errorf("GetNamedPipeClientProcessId failed")
	}
	if pid == 0 {
		return 0, fmt.Errorf("GetNamedPipeClientProcessId returned invalid pid")
	}
	return int(pid), nil
}

// SameUser reports whether the process at the other end of c runs under the same Windows user SID
// as this process.
func SameUser(c net.Conn) bool {
	pid, err := PeerPID(c)
	if err != nil || pid <= 0 {
		return false
	}
	selfUser, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || selfUser == nil || selfUser.User.Sid == nil {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var tok windows.Token
	if err := windows.OpenProcessToken(h, windows.TOKEN_QUERY, &tok); err != nil {
		return false
	}
	defer tok.Close()
	peerUser, err := tok.GetTokenUser()
	if err != nil || peerUser == nil || peerUser.User.Sid == nil {
		return false
	}
	return peerUser.User.Sid.Equals(selfUser.User.Sid)
}
