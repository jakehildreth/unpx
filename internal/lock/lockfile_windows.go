//go:build windows

package lock

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// errHeld is returned when another process holds the lockfile.
var errHeld = errors.New("another unpx process is running (lock file held)")

var (
	modkernel32      = windows.NewLazySystemDLL("kernel32.dll")
	procLockFileEx   = modkernel32.NewProc("LockFileEx")
	procUnlockFileEx = modkernel32.NewProc("UnlockFileEx")
)

const (
	lockfileExclusiveLock   = 0x2
	lockfileFailImmediately = 0x1
)

// Acquire takes the lockfile for path (path + ".lock") with a non-blocking
// LockFileEx and returns a release function (SPEC.md, Concurrency).
func Acquire(path string) (func(), error) {
	lockPath := path + ".lock"
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open lockfile: %w", err)
	}
	var ol syscall.Overlapped
	r1, _, e := procLockFileEx.Call(
		f.Fd(),
		lockfileExclusiveLock|lockfileFailImmediately,
		1, 0, // lock 1 byte
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		_ = f.Close()
		if errors.Is(e, windows.ERROR_LOCK_VIOLATION) || errors.Is(e, windows.ERROR_IO_PENDING) {
			return nil, errHeld
		}
		return nil, fmt.Errorf("LockFileEx: %w", e)
	}
	return func() {
		_, _, _ = procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
		_ = f.Close()
	}, nil
}
