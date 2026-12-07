//go:build windows

package main

import (
	_ "embed"
	"syscall"
	"unsafe"
)

// appIcon is the generated multi-resolution icon. Embedding it lets the app set
// its own window and taskbar icon at runtime, without needing a .syso resource
// compiled by windres (which would require a C toolchain).
//
//go:embed assets/app.ico
var appIcon []byte

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	procCreateIconFrom   = user32.NewProc("CreateIconFromResourceEx")
	procSendMessageW     = user32.NewProc("SendMessageW")
	procSetClassLongPtr  = user32.NewProc(setClassLongPtrName)
)

// WM_SETICON and its wParam values.
const (
	wmSetIcon   = 0x0080
	iconSmall   = 0
	iconBig     = 1
)

// setWindowIcon installs the embedded icon on a window so the title bar,
// taskbar and Alt-Tab switcher all show it.
func setWindowIcon(hwnd uintptr) {
	if hwnd == 0 || len(appIcon) == 0 {
		return
	}
	// Prefer a large icon for the title bar/taskbar, then a small one.
	if h, err := iconFromICO(appIcon, 256); err == nil && h != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, uintptr(iconBig), h)
	}
	if h, err := iconFromICO(appIcon, 32); err == nil && h != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, uintptr(iconSmall), h)
	}
}

// iconFromICO extracts the PNG image of the requested size from an .ico blob.
// CreateIconFromResourceEx accepts PNG data directly on Vista and later.
func iconFromICO(data []byte, want uint32) (uintptr, error) {
	if len(data) < 6 {
		return 0, syscall.EINVAL
	}
	count := int(uint16(data[4]) | uint16(data[5])<<8)
	if len(data) < 6+16*count {
		return 0, syscall.EINVAL
	}
	for i := 0; i < count; i++ {
		base := 6 + 16*i
		w := uint32(data[base])
		if w == 0 {
			w = 256
		}
		if w != want {
			continue
		}
		sz := uint32(data[base+8]) | uint32(data[base+9])<<8 |
			uint32(data[base+10])<<16 | uint32(data[base+11])<<24
		off := uint32(data[base+12]) | uint32(data[base+13])<<8 |
			uint32(data[base+14])<<16 | uint32(data[base+15])<<24
		if int(off)+int(sz) > len(data) {
			continue
		}
		img := data[off : off+sz]
		h, _, err := procCreateIconFrom.Call(
			uintptr(unsafe.Pointer(&img[0])),
			uintptr(sz),
			1,           // fIcon
			uintptr(want),
			uintptr(want),
			0, 0, 0,
		)
		if h == 0 {
			return 0, err
		}
		return h, nil
	}
	return 0, syscall.ENOENT
}

var _ = procSetClassLongPtr
