package sshx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"nshell/internal/session"
)

// Forwarder is one running tunnel.
type Forwarder struct {
	Rule    session.Forward
	Local   string // bound address for local/dynamic forwards
	closers []io.Closer
	mu      sync.Mutex
	closed  bool
	once    sync.Once
	// Stats
	BytesIn  func() int64
	BytesOut func() int64
}

// Close stops the forwarder and all listeners.
func (f *Forwarder) Close() error {
	var err error
	f.once.Do(func() {
		f.mu.Lock()
		f.closed = true
		f.mu.Unlock()
		for _, c := range f.closers {
			if e := c.Close(); e != nil {
				err = e
			}
		}
	})
	return err
}

// StartForward dispatches on the rule kind.
func StartForward(client *ssh.Client, rule session.Forward) (*Forwarder, error) {
	switch rule.Kind {
	case session.ForwardLocal:
		return startLocalForward(client, rule)
	case session.ForwardRemote:
		return startRemoteForward(client, rule)
	case session.ForwardDynamic:
		return startDynamicForward(client, rule)
	}
	return nil, fmt.Errorf("未知转发类型: %s", rule.Kind)
}

func bindAddr(host string, port int) string {
	if host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// startLocalForward listens locally and dials dest through the SSH transport.
func startLocalForward(client *ssh.Client, rule session.Forward) (*Forwarder, error) {
	ln, err := net.Listen("tcp", bindAddr(rule.BindHost, rule.BindPort))
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败: %w", bindAddr(rule.BindHost, rule.BindPort), err)
	}
	f := &Forwarder{Rule: rule, Local: ln.Addr().String(), closers: []io.Closer{ln}}
	dest := net.JoinHostPort(rule.DestHost, strconv.Itoa(rule.DestPort))
	go func() {
		for {
			local, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				remote, err := client.Dial("tcp", dest)
				if err != nil {
					return
				}
				defer remote.Close()
				bridge(c, remote)
			}(local)
		}
	}()
	return f, nil
}

// startRemoteForward asks the server to listen and forwards to a local dest.
func startRemoteForward(client *ssh.Client, rule session.Forward) (*Forwarder, error) {
	listenAddr := bindAddr(rule.BindHost, rule.BindPort)
	ln, err := client.Listen("tcp", listenAddr)
	if err != nil {
		return nil, fmt.Errorf("远程监听 %s 失败: %w", listenAddr, err)
	}
	f := &Forwarder{Rule: rule, Local: listenAddr, closers: []io.Closer{ln}}
	dest := net.JoinHostPort(rule.DestHost, strconv.Itoa(rule.DestPort))
	go func() {
		for {
			remote, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				local, err := net.DialTimeout("tcp", dest, 10*time.Second)
				if err != nil {
					return
				}
				defer local.Close()
				bridge(c, local)
			}(remote)
		}
	}()
	return f, nil
}

// startDynamicForward runs a SOCKS5 server over the SSH transport.
func startDynamicForward(client *ssh.Client, rule session.Forward) (*Forwarder, error) {
	ln, err := net.Listen("tcp", bindAddr(rule.BindHost, rule.BindPort))
	if err != nil {
		return nil, fmt.Errorf("监听 SOCKS5 %s 失败: %w", bindAddr(rule.BindHost, rule.BindPort), err)
	}
	f := &Forwarder{Rule: rule, Local: ln.Addr().String(), closers: []io.Closer{ln}}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go serveSOCKS5(c, client)
		}
	}()
	return f, nil
}

// serveSOCKS5 handles the SOCKS5 handshake (no auth, CONNECT only).
func serveSOCKS5(c net.Conn, client *ssh.Client) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))

	hdr := make([]byte, 2)
	if _, err := io.ReadFull(c, hdr); err != nil || hdr[0] != 0x05 {
		return
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return
	}
	// No authentication required.
	if _, err := c.Write([]byte{0x05, 0x00}); err != nil {
		return
	}

	req := make([]byte, 4)
	if _, err := io.ReadFull(c, req); err != nil {
		return
	}
	if req[0] != 0x05 || req[1] != 0x01 { // only CONNECT
		c.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}

	var host string
	switch req[3] {
	case 0x01: // IPv4
		b := make([]byte, 4)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	case 0x03: // domain
		l := make([]byte, 1)
		if _, err := io.ReadFull(c, l); err != nil {
			return
		}
		b := make([]byte, int(l[0]))
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = string(b)
	case 0x04: // IPv6
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err != nil {
			return
		}
		host = net.IP(b).String()
	default:
		c.Write([]byte{0x05, 0x08, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	pb := make([]byte, 2)
	if _, err := io.ReadFull(c, pb); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(pb))

	remote, err := client.Dial("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return
	}
	defer remote.Close()

	c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
	c.SetDeadline(time.Time{})
	bridge(c, remote)
}

// bridge copies bytes both ways until either side closes.
func bridge(a, b io.ReadWriteCloser) {
	done := make(chan struct{}, 2)
	go func() { io.Copy(a, b); done <- struct{}{} }()
	go func() { io.Copy(b, a); done <- struct{}{} }()
	<-done
}

// ErrForwardNotFound is returned when a rule cannot be located.
var ErrForwardNotFound = errors.New("转发规则不存在")
