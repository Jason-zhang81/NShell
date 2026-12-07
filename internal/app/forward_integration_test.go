package app

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"nshell/internal/session"
	"nshell/internal/sshx"
)

// TestLocalForward verifies -L style forwarding through the SSH transport.
func TestLocalForward(t *testing.T) {
	srv := newTestSSHServer(t)
	host, port := srv.addr()

	// A plain TCP echo server standing in for a service behind the SSH host.
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				io.Copy(c, c)
			}(c)
		}
	}()
	echoHost, echoPortStr, _ := net.SplitHostPort(echoLn.Addr().String())
	var echoPort int
	fmt.Sscanf(echoPortStr, "%d", &echoPort)

	s := &session.Session{
		Name: "fwd", Protocol: session.ProtoSSH, Host: host, Port: port,
		Username: "tester", AuthType: session.AuthPassword,
		TerminalType: "xterm-256color",
	}
	s.Normalize()

	client, err := sshx.Dial(context.Background(), sshx.ConnectOptions{Session: s, Cols: 80, Rows: 24},
		&testProvider{password: "x"}, t.TempDir()+"/kh")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	fw, err := client.AddForward(session.Forward{
		Kind: session.ForwardLocal, BindHost: "127.0.0.1", BindPort: 0,
		DestHost: echoHost, DestPort: echoPort,
	})
	if err != nil {
		t.Fatalf("AddForward: %v", err)
	}
	defer fw.Close()

	conn, err := net.DialTimeout("tcp", fw.Local, 3*time.Second)
	if err != nil {
		t.Fatalf("连接转发端口失败: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("tunnel-data")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 64)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("读取转发数据失败: %v", err)
	}
	if got := string(buf[:n]); got != "tunnel-data" {
		t.Fatalf("转发数据不匹配: %q", got)
	}
}

// TestSOCKS5Forward verifies the dynamic (-D) SOCKS5 proxy.
func TestSOCKS5Forward(t *testing.T) {
	srv := newTestSSHServer(t)
	host, port := srv.addr()

	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) { defer c.Close(); io.Copy(c, c) }(c)
		}
	}()
	echoHost, echoPortStr, _ := net.SplitHostPort(echoLn.Addr().String())
	var echoPort int
	fmt.Sscanf(echoPortStr, "%d", &echoPort)

	s := &session.Session{
		Name: "socks", Protocol: session.ProtoSSH, Host: host, Port: port,
		Username: "tester", AuthType: session.AuthPassword,
		TerminalType: "xterm-256color",
	}
	s.Normalize()
	client, err := sshx.Dial(context.Background(), sshx.ConnectOptions{Session: s, Cols: 80, Rows: 24},
		&testProvider{password: "x"}, t.TempDir()+"/kh")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	fw, err := client.AddForward(session.Forward{
		Kind: session.ForwardDynamic, BindHost: "127.0.0.1", BindPort: 0,
	})
	if err != nil {
		t.Fatalf("启动 SOCKS5 失败: %v", err)
	}
	defer fw.Close()

	conn, err := net.DialTimeout("tcp", fw.Local, 3*time.Second)
	if err != nil {
		t.Fatalf("连接 SOCKS5 失败: %v", err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))

	// Greeting: version 5, one method (no auth).
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatal(err)
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil {
		t.Fatal(err)
	}
	if resp[0] != 0x05 || resp[1] != 0x00 {
		t.Fatalf("SOCKS5 方法协商失败: %v", resp)
	}

	// CONNECT to the echo server by IPv4.
	req := []byte{0x05, 0x01, 0x00, 0x01}
	ip := net.ParseIP(echoHost).To4()
	req = append(req, ip...)
	req = append(req, byte(echoPort>>8), byte(echoPort))
	if _, err := conn.Write(req); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 10)
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatal(err)
	}
	if reply[1] != 0x00 {
		t.Fatalf("SOCKS5 CONNECT 被拒绝: rep=%d", reply[1])
	}

	if _, err := conn.Write([]byte("socks-ok")); err != nil {
		t.Fatal(err)
	}
	out := make([]byte, 16)
	n, err := conn.Read(out)
	if err != nil {
		t.Fatalf("读取失败: %v", err)
	}
	if string(out[:n]) != "socks-ok" {
		t.Fatalf("数据不匹配: %q", string(out[:n]))
	}
	_ = binary.BigEndian
}
