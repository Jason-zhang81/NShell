package xshimport

import (
	"syscall"
	"unsafe"
)

// gb18030Decode converts a byte slice from the system ANSI code page (GB2312 /
// GBK / GB18030 on Chinese Windows) to a Go string using MultiByteToWideChar.
func gb18030Decode(b []byte) (string, error) {
	if len(b) == 0 {
		return "", nil
	}
	const cpACP = 0 // CP_ACP: use the system ANSI code page
	// First call with zero length to learn the required UTF-16 buffer size.
	n, _, err := procMultiByteToWideChar.Call(
		uintptr(cpACP), 0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		0, 0,
	)
	if n == 0 {
		return "", err
	}
	buf := make([]uint16, n)
	n2, _, err := procMultiByteToWideChar.Call(
		uintptr(cpACP), 0,
		uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)),
	)
	if n2 == 0 {
		return "", err
	}
	return syscall.UTF16ToString(buf[:n2]), nil
}

var (
	kernel32                   = syscall.NewLazyDLL("kernel32.dll")
	procMultiByteToWideChar    = kernel32.NewProc("MultiByteToWideChar")
)
