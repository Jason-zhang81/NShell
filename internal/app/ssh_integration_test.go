package app

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"nshell/internal/session"
	"nshell/internal/sshx"
)

// testSSHServer is a minimal SSH server that swallows all client auth and
// echoes input back, which is enough to exercise the transport, PTY request,
// resize and byte-stream handling.
type testSSHServer struct {
	ln       net.Listener
	hostKey  ssh.Signer
	gotPTY   chan struct{}
	gotSize  chan [2]int
	mu       sync.Mutex
	lastSize [2]int
}

func newTestSSHServer(t *testing.T) *testSSHServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &testSSHServer{
		ln:      ln,
		hostKey: signer,
		gotPTY:  make(chan struct{}, 1),
		gotSize: make(chan [2]int, 8),
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			return nil, nil // accept anything
		},
		PublicKeyCallback: func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			return nil, nil
		},
		KeyboardInteractiveCallback: func(c ssh.ConnMetadata, ch ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			return nil, nil
		},
	}
	cfg.AddHostKey(signer)

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn, cfg)
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return s
}

func (s *testSSHServer) addr() (string, int) {
	h, p, _ := net.SplitHostPort(s.ln.Addr().String())
	var port int
	fmt.Sscanf(p, "%d", &port)
	return h, port
}

// serveDirect implements the server side of a direct-tcpip channel, which is
// what -L and -D forwards use.
func (s *testSSHServer) serveDirect(newCh ssh.NewChannel) {
	payload := newCh.ExtraData()
	destHost, rest, ok := parseSSHString(payload)
	if !ok || len(rest) < 4 {
		newCh.Reject(ssh.ConnectionFailed, "bad payload")
		return
	}
	destPort := int(binary.BigEndian.Uint32(rest[:4]))

	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(destHost, fmt.Sprint(destPort)), 5*time.Second)
	if err != nil {
		newCh.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, reqs, err := newCh.Accept()
	if err != nil {
		upstream.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	go func() { defer upstream.Close(); defer ch.Close(); io.Copy(upstream, ch) }()
	io.Copy(ch, upstream)
}

// parseSSHString reads a length-prefixed string from an SSH payload.
func parseSSHString(b []byte) (string, []byte, bool) {
	if len(b) < 4 {
		return "", nil, false
	}
	n := int(binary.BigEndian.Uint32(b[:4]))
	if len(b) < 4+n {
		return "", nil, false
	}
	return string(b[4 : 4+n]), b[4+n:], true
}

func (s *testSSHServer) serve(nc net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)

	for newCh := range chans {
		if newCh.ChannelType() == "direct-tcpip" {
			// Local (-L) and dynamic (-D) forwards arrive as direct-tcpip
			// channels. Payload: dest host, dest port, origin host, origin port.
			go s.serveDirect(newCh)
			continue
		}
		if newCh.ChannelType() != "session" {
			newCh.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range chReqs {
				switch req.Type {
				case "pty-req":
					select {
					case s.gotPTY <- struct{}{}:
					default:
					}
					req.Reply(true, nil)
				case "window-change":
					// Payload: uint32 cols, uint32 rows, uint32 width, uint32 height
					if len(req.Payload) >= 8 {
						cols := int(req.Payload[0])<<24 | int(req.Payload[1])<<16 | int(req.Payload[2])<<8 | int(req.Payload[3])
						rows := int(req.Payload[4])<<24 | int(req.Payload[5])<<16 | int(req.Payload[6])<<8 | int(req.Payload[7])
						s.mu.Lock()
						s.lastSize = [2]int{cols, rows}
						s.mu.Unlock()
						select {
						case s.gotSize <- [2]int{cols, rows}:
						default:
						}
					}
					req.Reply(true, nil)
				case "shell":
					req.Reply(true, nil)
					// Echo input back, and emit a UTF-8 banner. This proves the
					// multi-byte path survives the base64 transport.
					io.WriteString(ch, "测试服务器已连接 ✓\r\n$ ")
					go func() {
						buf := make([]byte, 1024)
						for {
							n, err := ch.Read(buf)
							if n > 0 {
								ch.Write([]byte("ECHO:"))
								ch.Write(buf[:n])
							}
							if err != nil {
								return
							}
						}
					}()
				default:
					req.Reply(false, nil)
				}
			}
		}()
	}
}

// TestSSHConnectAndPTY verifies dialing, PTY setup, resize and echo.
func TestSSHConnectAndPTY(t *testing.T) {
	srv := newTestSSHServer(t)
	host, port := srv.addr()

	s := &session.Session{
		Name: "test", Protocol: session.ProtoSSH,
		Host: host, Port: port, Username: "tester",
		AuthType: session.AuthPassword, TerminalType: "xterm-256color",
		KeepAliveSec: 0,
	}
	s.Normalize()

	provider := &testProvider{password: "secret"}
	khPath := t.TempDir() + "/known_hosts"

	client, err := sshx.Dial(context.Background(), sshx.ConnectOptions{
		Session: s, Cols: 100, Rows: 30,
	}, provider, khPath)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer client.Close()

	select {
	case <-srv.gotPTY:
	case <-time.After(3 * time.Second):
		t.Fatal("服务器没有收到 pty-req")
	}

	// Read the banner and confirm UTF-8 survived.
	buf := make([]byte, 4096)
	deadline := time.Now().Add(3 * time.Second)
	var got strings.Builder
	for time.Now().Before(deadline) {
		n, err := client.Read(buf)
		if n > 0 {
			got.Write(buf[:n])
			if strings.Contains(got.String(), "测试服务器已连接") {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if !strings.Contains(got.String(), "测试服务器已连接 ✓") {
		t.Fatalf("未收到正确的中文横幅，收到: %q", got.String())
	}

	// Resize and verify the server saw it.
	if err := client.Resize(132, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
	select {
	case size := <-srv.gotSize:
		if size != [2]int{132, 40} {
			t.Fatalf("resize 不匹配: %v", size)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("服务器没有收到 window-change")
	}

	// Write input and expect the echo.
	if _, err := client.Write([]byte("hello")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	deadline = time.Now().Add(3 * time.Second)
	var echoed strings.Builder
	for time.Now().Before(deadline) {
		n, err := client.Read(buf)
		if n > 0 {
			echoed.Write(buf[:n])
			if strings.Contains(echoed.String(), "ECHO:hello") {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if !strings.Contains(echoed.String(), "ECHO:hello") {
		t.Fatalf("没有收到回显，收到: %q", echoed.String())
	}

	// known_hosts must have been written.
	entries := sshx.ListKnownHosts(khPath)
	if len(entries) != 1 {
		t.Fatalf("known_hosts 应有一条记录，实际 %d", len(entries))
	}
}

// testProvider auto-answers authentication without a UI.
type testProvider struct{ password string }

type contextContext = context.Context

func (p *testProvider) Password(ctx context.Context, s *session.Session) (string, error) {
	return p.password, nil
}
func (p *testProvider) Passphrase(ctx context.Context, s *session.Session) (string, error) {
	return "", nil
}
func (p *testProvider) KeyboardInteractive(ctx context.Context, name, instruction string, q []string, e []bool) ([]string, error) {
	out := make([]string, len(q))
	for i := range out {
		out[i] = p.password
	}
	return out, nil
}
func (p *testProvider) HostKeyDecision(ctx context.Context, host string, key sshPublicKey, known, changed bool) error {
	return nil
}

var _ = base64.StdEncoding
var _ = io.EOF
