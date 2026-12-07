// Command testsshd starts a local SSH server for manual end-to-end checks.
// It accepts any password and echoes input, so the GUI can be driven without
// touching a real host.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"net"
	"time"

	"golang.org/x/crypto/ssh"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:2222", "listen address")
	expectedPassword := flag.String("password", "testpass123", "the only accepted password")
	pubkeyPath := flag.String("pubkey", "", "authorized public key file (optional)")
	sftpDir := flag.String("sftproot", "", "directory exposed via the SFTP subsystem")
	// kbdOnly mimics a typical Linux sshd: "password" auth is disabled and the
	// password travels over keyboard-interactive instead. That config used to
	// make a saved password useless because the client always prompted again.
	kbdOnly := flag.Bool("kbdonly", false, "expose the password only via keyboard-interactive")
	flag.Parse()
	sftpRoot = *sftpDir

	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		log.Fatal(err)
	}
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
			// Reject wrong passwords so the login path is actually exercised,
			// and log the exact bytes received to catch answer corruption.
			log.Printf("password auth: user=%s pass=%q from=%s", c.User(), string(p), c.RemoteAddr())
			if string(p) != *expectedPassword {
				return nil, fmt.Errorf("密码错误")
			}
			return nil, nil
		},
	}
	if *kbdOnly {
		cfg.PasswordCallback = nil
		cfg.KeyboardInteractiveCallback = func(c ssh.ConnMetadata, challenge ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
			answers, err := challenge(c.User(), "NShell password test", []string{"Password: "}, []bool{false})
			if err != nil {
				return nil, err
			}
			if len(answers) != 1 {
				return nil, fmt.Errorf("需要 1 个回答，收到 %d", len(answers))
			}
			log.Printf("keyboard-interactive auth: user=%s pass=%q from=%s", c.User(), answers[0], c.RemoteAddr())
			if answers[0] != *expectedPassword {
				return nil, fmt.Errorf("密码错误")
			}
			return nil, nil
		}
		log.Printf("password auth disabled; keyboard-interactive only")
	}

	// Accept a specific public key when one is supplied, so key-based login can
	// be verified end to end.
	if *pubkeyPath != "" {
		raw, err := os.ReadFile(*pubkeyPath)
		if err != nil {
			log.Fatalf("读取公钥失败: %v", err)
		}
		allowed, _, _, _, err := ssh.ParseAuthorizedKey(raw)
		if err != nil {
			log.Fatalf("解析公钥失败: %v", err)
		}
		log.Printf("pubkey auth enabled: %s", ssh.FingerprintSHA256(allowed))
		cfg.PublicKeyCallback = func(c ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if ssh.FingerprintSHA256(key) != ssh.FingerprintSHA256(allowed) {
				log.Printf("pubkey rejected: %s", ssh.FingerprintSHA256(key))
				return nil, fmt.Errorf("公钥不匹配")
			}
			log.Printf("pubkey accepted: %s", ssh.FingerprintSHA256(key))
			return nil, nil
		}
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("testsshd listening on %s\n", *addr)
	fmt.Printf("hostkey SHA256 %s\n", ssh.FingerprintSHA256(signer.PublicKey()))

	for {
		nc, err := ln.Accept()
		if err != nil {
			return
		}
		go serve(nc, cfg)
	}
}

// serveDirect bridges a direct-tcpip channel to the requested TCP destination.
// This is what makes -L and -D forwards work against this test server.
func serveDirect(newCh ssh.NewChannel) {
	payload := newCh.ExtraData()
	destHost, rest, ok := readSSHString(payload)
	if !ok || len(rest) < 4 {
		newCh.Reject(ssh.ConnectionFailed, "bad payload")
		return
	}
	destPort := int(binary.BigEndian.Uint32(rest[:4]))
	log.Printf("direct-tcpip -> %s:%d", destHost, destPort)

	upstream, err := net.DialTimeout("tcp", net.JoinHostPort(destHost, fmt.Sprint(destPort)), 5*time.Second)
	if err != nil {
		log.Printf("direct-tcpip dial failed: %v", err)
		newCh.Reject(ssh.ConnectionFailed, err.Error())
		return
	}
	ch, reqs, err := newCh.Accept()
	if err != nil {
		upstream.Close()
		return
	}
	go ssh.DiscardRequests(reqs)
	done := make(chan struct{}, 2)
	go func() { defer func() { done <- struct{}{} }(); io.Copy(upstream, ch) }()
	go func() { defer func() { done <- struct{}{} }(); io.Copy(ch, upstream) }()
	<-done
	upstream.Close()
	ch.Close()
}

// readSSHString reads a uint32-length-prefixed string from an SSH payload.
func readSSHString(b []byte) (string, []byte, bool) {
	if len(b) < 4 {
		return "", nil, false
	}
	n := int(binary.BigEndian.Uint32(b[:4]))
	if len(b) < 4+n {
		return "", nil, false
	}
	return string(b[4 : 4+n]), b[4+n:], true
}

func serve(nc net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)

	for newCh := range chans {
		// Local (-L) and dynamic (-D) forwards arrive as direct-tcpip
		// channels. The payload is: dest host, dest port, origin host, origin port.
		if newCh.ChannelType() == "direct-tcpip" {
			go serveDirect(newCh)
			continue
		}
		// Remote (-R) forwards ask the server to listen on a port.
		if newCh.ChannelType() != "session" {
			newCh.Reject(ssh.UnknownChannelType, "only session/direct-tcpip")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func() {
			for req := range chReqs {
				switch req.Type {
				case "pty-req", "window-change":
					req.Reply(true, nil)
				case "subsystem":
					// "subsystem sftp" — used by the drag-and-drop upload tests.
					name := ""
					if len(req.Payload) > 4 {
						name = string(req.Payload[4:])
					}
					if name == "sftp" {
						serveSFTPRW(ch, req)
						return
					}
					req.Reply(false, nil)
				case "shell":
					req.Reply(true, nil)
					io.WriteString(ch, "\r\n=== NShell 测试服务器 ===\r\n")
					io.WriteString(ch, "中文与 emoji 渲染测试: 你好世界 ✓ 🚀\r\n")
					io.WriteString(ch, "colors: \x1b[31mred\x1b[0m \x1b[32mgreen\x1b[0m \x1b[1;33mbold-yellow\x1b[0m\r\n")
					io.WriteString(ch, "ERROR something failed\r\nWARN a warning\r\nOK success\r\n")
					io.WriteString(ch, "\x1b[36mtest@nshell\x1b[0m:\x1b[34m~\x1b[0m$ ")
					go func() {
						buf := make([]byte, 1024)
						for {
							n, err := ch.Read(buf)
							if n > 0 {
								io.WriteString(ch, "\r\n\x1b[33m[echo]\x1b[0m "+string(buf[:n]))
								io.WriteString(ch, "\r\n\x1b[36mtest@nshell\x1b[0m:\x1b[34m~\x1b[0m$ ")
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
