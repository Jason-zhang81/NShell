package serialx

import (
	"fmt"
	"io"
	"syscall"
	"time"
	"unsafe"

	"nshell/internal/session"
)

const (
	purgeTxAbort  = 0x0001
	purgeRxClear  = 0x0002
	purgeTxClear  = 0x0004
	purgeRxAbort  = 0x0008
)

// Port is an open serial port.
type Port struct {
	h    syscall.Handle
	name string
}

// dcb mirrors the Win32 DCB layout.
type dcb struct {
	DCBlength  uint32
	BaudRate   uint32
	Flags      uint32
	wReserved  uint16
	XonLim     uint16
	XoffLim    uint16
	ByteSize   uint8
	Parity     uint8
	StopBits   uint8
	XonChar    byte
	XoffChar   byte
	ErrorChar  byte
	EofChar    byte
	EvtChar    byte
	wReserved1 uint16
}

// commTimeouts mirrors COMMTIMEOUTS.
type commTimeouts struct {
	ReadIntervalTimeout         uint32
	ReadTotalTimeoutMultiplier  uint32
	ReadTotalTimeoutConstant    uint32
	WriteTotalTimeoutMultiplier uint32
	WriteTotalTimeoutConstant   uint32
}

var (
	kernel32              = syscall.NewLazyDLL("kernel32.dll")
	procGetCommState      = kernel32.NewProc("GetCommState")
	procSetCommState      = kernel32.NewProc("SetCommState")
	procSetCommTimeouts   = kernel32.NewProc("SetCommTimeouts")
	procPurgeComm         = kernel32.NewProc("PurgeComm")
	procSetupComm         = kernel32.NewProc("SetupComm")
)

// Open opens and configures a COM port.
func Open(opt *session.SerialOptions) (*Port, error) {
	if opt == nil || opt.Port == "" {
		return nil, fmt.Errorf("串口名称不能为空")
	}
	path := opt.Port
	if len(path) > 3 && path[:3] != `\\.` {
		path = `\\.\` + path
	}
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, fmt.Errorf("打开 %s 失败: %w（请检查串口是否被占用）", opt.Port, err)
	}
	port := &Port{h: h, name: opt.Port}
	if err := port.configure(opt); err != nil {
		port.Close()
		return nil, err
	}
	return port, nil
}

func (p *Port) configure(opt *session.SerialOptions) error {
	var d dcb
	d.DCBlength = uint32(unsafe.Sizeof(d))
	if r, _, err := procGetCommState.Call(uintptr(p.h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("读取串口参数失败: %w", err)
	}

	d.BaudRate = uint32(opt.Baud)
	d.ByteSize = uint8(opt.DataBits)
	d.Parity = parityByte(opt.Parity)
	d.StopBits = stopBitsByte(opt.StopBits)
	d.Flags = 0x0001 // fBinary

	switch opt.Flow {
	case "rtscts":
		d.Flags |= 0x0004 | 0x0008 // fRtsControl=handshake | fOutxCtsFlow
	case "xonxoff":
		d.Flags |= 0x0100 | 0x0200 | 0x0400 // fOutX | fInX | fXonXoff? keep simple
		d.XonChar, d.XoffChar = 0x11, 0x13
	}

	if r, _, err := procSetCommState.Call(uintptr(p.h), uintptr(unsafe.Pointer(&d))); r == 0 {
		return fmt.Errorf("设置串口参数失败: %w", err)
	}

	// Non-blocking reads: return immediately when no bytes are available so
	// the read loop can be cancelled by closing the handle.
	to := commTimeouts{
		ReadIntervalTimeout:         0xFFFFFFFF,
		ReadTotalTimeoutMultiplier:  0xFFFFFFFF,
		ReadTotalTimeoutConstant:    1000,
		WriteTotalTimeoutMultiplier: 10,
		WriteTotalTimeoutConstant:   1000,
	}
	if r, _, err := procSetCommTimeouts.Call(uintptr(p.h), uintptr(unsafe.Pointer(&to))); r == 0 {
		return fmt.Errorf("设置串口超时失败: %w", err)
	}
	procSetupComm.Call(uintptr(p.h), 64*1024, 64*1024)
	procPurgeComm.Call(uintptr(p.h), purgeTxAbort|purgeRxClear|purgeTxClear|purgeRxAbort)
	return nil
}

func parityByte(s string) uint8 {
	switch s {
	case "odd":
		return 1
	case "even":
		return 2
	case "mark":
		return 3
	case "space":
		return 4
	default:
		return 0 // none
	}
}

func stopBitsByte(s string) uint8 {
	switch s {
	case "1.5":
		return 1
	case "2":
		return 2
	default:
		return 0 // 1 stop bit
	}
}

// Read reads available bytes.
func (p *Port) Read(b []byte) (int, error) {
	var n uint32
	err := syscall.ReadFile(p.h, b, &n, nil)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		// Timeout: no data yet. Block briefly so the caller doesn't spin.
		time.Sleep(20 * time.Millisecond)
		return 0, nil
	}
	return int(n), nil
}

// Write sends bytes to the port.
func (p *Port) Write(b []byte) (int, error) {
	var n uint32
	if err := syscall.WriteFile(p.h, b, &n, nil); err != nil {
		return 0, err
	}
	return int(n), nil
}

// Close releases the port.
func (p *Port) Close() error {
	if p.h == 0 || p.h == syscall.InvalidHandle {
		return nil
	}
	err := syscall.CloseHandle(p.h)
	p.h = syscall.InvalidHandle
	return err
}

// Resize is a no-op for serial connections but satisfies the terminal interface.
func (p *Port) Resize(int, int) error { return nil }

var _ io.ReadWriteCloser = (*Port)(nil)

// ListPorts enumerates COM ports from the registry.
func ListPorts() []string {
	const maxPorts = 256
	var out []string
	for i := 1; i < maxPorts; i++ {
		name := fmt.Sprintf(`\\.\COM%d`, i)
		p, err := syscall.UTF16PtrFromString(name)
		if err != nil {
			continue
		}
		h, err := syscall.CreateFile(p,
			syscall.GENERIC_READ|syscall.GENERIC_WRITE,
			0, nil, syscall.OPEN_EXISTING, 0, 0)
		if err != nil {
			continue
		}
		syscall.CloseHandle(h)
		out = append(out, fmt.Sprintf("COM%d", i))
	}
	return out
}
