//go:build windows

package link

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Junction creation adapted from runkids/skillshare (MIT), which adapts the
// long-standing reparse-point approach: build an NT namespace path target
// (\??\<abs>) and write an IO_REPARSE_TAG_MOUNT_POINT reparse data buffer
// via DeviceIoControl. No admin rights or Developer Mode required.

const (
	reparseTagMountPoint = 0xA0000003
	fsctlSetReparsePoint = 0x000900A4
)

// createJunction creates a directory junction at linkPath pointing at the
// absolute target. The target must exist.
func createJunction(target, linkPath string) error {
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(absTarget); err != nil || !fi.IsDir() {
		return err
	}

	if err := os.MkdirAll(linkPath, 0o755); err != nil {
		return err
	}

	linkPtr, err := windows.UTF16PtrFromString(linkPath)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(
		linkPtr,
		windows.GENERIC_WRITE,
		0,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(windows.Handle(h))

	// Substitute name: NT namespace path; print name: the Win32 path.
	subst := `\??\` + absTarget
	subst16, err := windows.UTF16FromString(subst)
	if err != nil {
		return err
	}
	print16, err := windows.UTF16FromString(absTarget)
	if err != nil {
		return err
	}

	// REPARSE_DATA_BUFFER layout for a mount point:
	//   ReparseTag        uint32
	//   ReparseDataLength uint16
	//   Reserved          uint16
	//   SubstituteNameOffset uint16
	//   SubstituteNameLength uint16
	//   PrintNameOffset   uint16
	//   PrintNameLength   uint16
	//   PathBuffer        […]uint16
	substBytes := (len(subst16) - 1) * 2 // exclude NUL
	printBytes := (len(print16) - 1) * 2
	dataLen := 8 + substBytes + 2 + printBytes + 2 // header + both strings + NULs
	buf := make([]byte, 8+dataLen)

	*(*uint32)(unsafe.Pointer(&buf[0])) = reparseTagMountPoint
	*(*uint16)(unsafe.Pointer(&buf[4])) = uint16(dataLen)
	// Reserved at buf[6:8] stays zero.
	*(*uint16)(unsafe.Pointer(&buf[8])) = 0                       // SubstituteNameOffset
	*(*uint16)(unsafe.Pointer(&buf[10])) = uint16(substBytes)     // SubstituteNameLength
	*(*uint16)(unsafe.Pointer(&buf[12])) = uint16(substBytes + 2) // PrintNameOffset
	*(*uint16)(unsafe.Pointer(&buf[14])) = uint16(printBytes)     // PrintNameLength

	// Write the UTF-16 path buffer without unsafe.Slice: checkptr (enabled by
	// -race on Windows) rejects a []uint16 view over a []byte backing store
	// as straddling allocations. binary.LittleEndian keeps the same layout.
	off := 16
	for _, u := range subst16 {
		binary.LittleEndian.PutUint16(buf[off:], u)
		off += 2
	}
	for _, u := range print16 {
		binary.LittleEndian.PutUint16(buf[off:], u)
		off += 2
	}

	var bytesReturned uint32
	return windows.DeviceIoControl(
		windows.Handle(h),
		fsctlSetReparsePoint,
		&buf[0],
		uint32(len(buf)),
		nil,
		0,
		&bytesReturned,
		nil,
	)
}

// keep syscall imported for future use (attribute checks) without an unused
// import error if the implementation changes.
var _ = syscall.Errno(0)
