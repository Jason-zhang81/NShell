package sshx

import (
	"net"
	"os"
	"syscall"
	"time"
	"unsafe"
)

// dialNamedPipe opens a Windows named pipe and adapts it to net.Conn, which is
// the interface golang.org/x/crypto/ssh/agent expects.
func dialNamedPipe(path string) (net.Conn, error) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	h, err := syscall.CreateFile(
		p,
		syscall.GENERIC_READ|syscall.GENERIC_WRITE,
		0,
		nil,
		syscall.OPEN_EXISTING,
		0,
		0,
	)
	if err != nil {
		return nil, err
	}
	return &pipeConn{h: h, name: path}, nil
}

type pipeConn struct {
	h    syscall.Handle
	name string
}

func (c *pipeConn) Read(b []byte) (int, error) {
	var n uint32
	err := syscall.ReadFile(c.h, b, &n, nil)
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, os.ErrDeadlineExceeded
	}
	return int(n), nil
}

func (c *pipeConn) Write(b []byte) (int, error) {
	var n uint32
	if err := syscall.WriteFile(c.h, b, &n, nil); err != nil {
		return 0, err
	}
	return int(n), nil
}

func (c *pipeConn) Close() error                       { return syscall.CloseHandle(c.h) }
func (c *pipeConn) LocalAddr() net.Addr                { return pipeAddr(c.name) }
func (c *pipeConn) RemoteAddr() net.Addr               { return pipeAddr(c.name) }
func (c *pipeConn) SetDeadline(time.Time) error         { return nil }
func (c *pipeConn) SetReadDeadline(time.Time) error     { return nil }
func (c *pipeConn) SetWriteDeadline(time.Time) error    { return nil }

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

var _ = unsafe.Pointer(nil)
