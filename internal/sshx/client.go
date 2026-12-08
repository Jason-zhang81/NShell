// Package sshx implements SSH transport, authentication, PTY sessions and
// port forwarding. It is pure Go (golang.org/x/crypto/ssh).
package sshx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"nshell/internal/session"
)

// AuthPrompt carries an interactive question to the UI.
type AuthPrompt struct {
	Instruction string
	Questions   []string
	Echo        []bool
	// Reply receives the answers, one per question.
	Reply chan []string
}

// AuthProvider supplies credentials that are not stored with the session.
type AuthProvider interface {
	// Password returns the password for the session. It may prompt the user.
	Password(ctx context.Context, s *session.Session) (string, error)
	// Passphrase returns the private key passphrase, if any.
	Passphrase(ctx context.Context, s *session.Session) (string, error)
	// KeyboardInteractive handles challenge-response prompts.
	KeyboardInteractive(ctx context.Context, name, instruction string, questions []string, echo []bool) ([]string, error)
	// HostKeyDecision is called for an unknown or mismatched host key.
	// Returning nil accepts the key; an error rejects the connection.
	HostKeyDecision(ctx context.Context, host string, key ssh.PublicKey, known bool, changed bool) error
}

// ConnectOptions configures a connection attempt.
type ConnectOptions struct {
	Session      *session.Session
	TerminalType string
	Cols, Rows   int
	// KeepAlive is the heartbeat interval; zero disables it.
	KeepAlive time.Duration
	Timeout   time.Duration
}

// Client wraps an SSH connection and an optional PTY session.
type Client struct {
	cfg    ConnectOptions
	conn   *ssh.Client
	sess   *ssh.Session
	stdin  io.WriteCloser
	stdout io.Reader

	mu       sync.Mutex
	closed   bool
	keepStop chan struct{}

	// Forwards tracks running tunnels.
	fwdMu sync.Mutex
	fwds  []*Forwarder
}

// hostKeyStore verifies host keys against a known_hosts-style file.
type hostKeyStore struct {
	path string
	mu   sync.Mutex
}

func newHostKeyStore(path string) *hostKeyStore { return &hostKeyStore{path: path} }

// lookup returns the stored key for host:port and whether one exists.
func (h *hostKeyStore) lookup(addr string) (ssh.PublicKey, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	raw, err := os.ReadFile(h.path)
	if err != nil {
		return nil, false
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if !strings.EqualFold(fields[0], addr) {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.Join(fields[1:], " ")))
		if err != nil {
			continue
		}
		return key, true
	}
	return nil, false
}

// save appends (or replaces) the key line for addr.
func (h *hostKeyStore) save(addr string, key ssh.PublicKey) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	var kept []string
	raw, _ := os.ReadFile(h.path)
	for _, line := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "#") || len(strings.Fields(t)) < 3 {
			kept = append(kept, line)
			continue
		}
		if strings.EqualFold(strings.Fields(t)[0], addr) {
			continue // drop the stale entry
		}
		kept = append(kept, line)
	}
	entry := addr + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
	kept = append(kept, entry)
	if err := os.MkdirAll(filepath.Dir(h.path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(h.path, []byte(strings.Join(kept, "\n")+"\n"), 0o600)
}

// List returns the known host entries as "addr type fingerprint" strings.
func ListKnownHosts(path string) []string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) < 3 {
			continue
		}
		key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(strings.Join(fields[1:], " ")))
		if err != nil {
			continue
		}
		out = append(out, fmt.Sprintf("%s %s %s", fields[0], key.Type(), ssh.FingerprintSHA256(key)))
	}
	return out
}

// RemoveKnownHost deletes entries matching addr (or every entry when empty).
func RemoveKnownHost(path, addr string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	var kept []string
	for _, line := range strings.Split(string(raw), "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		if addr == "" {
			continue
		}
		fields := strings.Fields(t)
		if len(fields) >= 1 && strings.EqualFold(fields[0], addr) {
			continue
		}
		kept = append(kept, line)
	}
	return os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o600)
}

// authMethods builds the authentication chain for a session.
func authMethods(ctx context.Context, s *session.Session, ap AuthProvider) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod

	// Public key is used only when the session is actually configured for key
	// auth. A leftover KeyPath from an imported .xsh must not override an
	// explicit switch to password auth, which used to make "password" sessions
	// fail with "解析私钥失败 ... no key found".
	useKey := s.AuthType == session.AuthKey && strings.TrimSpace(s.KeyPath) != ""
	if useKey {
		keyPath := strings.TrimSpace(s.KeyPath)
		if keyPath != "" {
			keyPath = expandHome(keyPath)
			if alt, ok := resolveKeyPath(keyPath); ok {
				keyPath = alt
			}
			raw, err := os.ReadFile(keyPath)
			if err != nil {
				return nil, fmt.Errorf("读取私钥失败 %s: %w", keyPath, err)
			}
			var signer ssh.Signer
			signer, err = ssh.ParsePrivateKey(raw)
			if err != nil {
				if _, ok := err.(*ssh.PassphraseMissingError); ok {
					pass, perr := ap.Passphrase(ctx, s)
					if perr != nil {
						return nil, perr
					}
					signer, err = ssh.ParsePrivateKeyWithPassphrase(raw, []byte(pass))
				}
				if err != nil {
					return nil, fmt.Errorf("解析私钥失败 %s: %w", keyPath, err)
				}
			}
			methods = append(methods, ssh.PublicKeys(signer))
		}
	}

	if s.AuthType == session.AuthAgent || s.AuthType == "" {
		if sock := agentSocket(s.AgentSock); sock != "" {
			if m, err := agentAuth(sock); err == nil {
				methods = append(methods, m)
			}
		}
	}

	// Password and keyboard-interactive are always offered; servers pick.
	methods = append(methods, ssh.KeyboardInteractive(func(name, instruction string, questions []string, echos []bool) ([]string, error) {
		return ap.KeyboardInteractive(ctx, name, instruction, questions, echos)
	}))
	methods = append(methods, ssh.PasswordCallback(func() (string, error) {
		return ap.Password(ctx, s)
	}))

	return methods, nil
}

// expandHome expands a leading ~ to the user home directory.
func expandHome(p string) string {
	if strings.HasPrefix(p, "~") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(p, "~"), string(os.PathSeparator)))
		}
	}
	return p
}

// resolveKeyPath tries common key locations when the exact path is missing.
func resolveKeyPath(p string) (string, bool) {
	if _, err := os.Stat(p); err == nil {
		return p, true
	}
	home, _ := os.UserHomeDir()
	for _, cand := range []string{
		filepath.Join(home, ".ssh", filepath.Base(p)),
		filepath.Join(home, ".ssh", "id_rsa"),
		filepath.Join(home, ".ssh", "id_ed25519"),
	} {
		if _, err := os.Stat(cand); err == nil {
			return cand, true
		}
	}
	return p, false
}

// Dial establishes an SSH connection and opens a PTY session.
func Dial(ctx context.Context, opt ConnectOptions, ap AuthProvider, knownHostsPath string) (*Client, error) {
	s := opt.Session
	if s == nil {
		return nil, errors.New("会话为空")
	}
	if strings.TrimSpace(s.Host) == "" {
		return nil, errors.New("主机地址不能为空")
	}
	host := s.Host
	port := s.Port
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))

	hk := newHostKeyStore(knownHostsPath)
	hostKeyCallback := func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		stored, known := hk.lookup(addr)
		if known {
			if ssh.FingerprintSHA256(stored) == ssh.FingerprintSHA256(key) {
				return nil
			}
			if err := ap.HostKeyDecision(ctx, addr, key, true, true); err != nil {
				return err
			}
			return hk.save(addr, key)
		}
		if err := ap.HostKeyDecision(ctx, addr, key, false, false); err != nil {
			return err
		}
		return hk.save(addr, key)
	}

	cfg := &ssh.ClientConfig{
		User:            s.Username,
		HostKeyCallback: hostKeyCallback,
		Timeout:         opt.Timeout,
		// Modern algorithms by default; older devices can be enabled via
		// the legacy toggle in settings (appended by the caller).
		Config: ssh.Config{
			RekeyThreshold: 0,
		},
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 20 * time.Second
	}

	type dialResult struct {
		conn *ssh.Client
		err  error
	}

	var client *ssh.Client
	// Retry on authentication failure so a mistyped password can be corrected.
	// The provider clears its cached secret when asked to re-prompt.
	const maxAuthAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAuthAttempts; attempt++ {
		methods, aerr := authMethods(ctx, s, ap)
		if aerr != nil {
			return nil, aerr
		}
		cfg.Auth = methods

		ch := make(chan dialResult, 1)
		go func() {
			c, e := ssh.Dial("tcp", addr, cfg)
			ch <- dialResult{c, e}
		}()

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case r := <-ch:
			if r.err == nil {
				client = r.conn
				break
			}
			lastErr = r.err
			if !isAuthError(r.err) {
				return nil, friendlyDialError(r.err, addr)
			}
			if attempt < maxAuthAttempts {
				if rp, ok := ap.(interface{ ResetSecret() }); ok {
					rp.ResetSecret()
				}
			}
		}
		if client != nil {
			break
		}
	}
	if client == nil {
		if lastErr != nil {
			return nil, friendlyDialError(lastErr, addr)
		}
		return nil, errors.New("连接失败")
	}

	cl := &Client{cfg: opt, conn: client, keepStop: make(chan struct{})}

	cols, rows := opt.Cols, opt.Rows
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 32
	}
	term := opt.TerminalType
	if term == "" {
		term = s.TerminalType
	}
	if term == "" {
		term = "xterm-256color"
	}

	sess, err := client.NewSession()
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("创建会话失败: %w", err)
	}
	modes := ssh.TerminalModes{
		ssh.ECHO:          1,
		ssh.TTY_OP_ISPEED: 14400,
		ssh.TTY_OP_OSPEED: 14400,
	}
	if err := sess.RequestPty(term, rows, cols, modes); err != nil {
		sess.Close()
		client.Close()
		return nil, fmt.Errorf("申请伪终端失败: %w", err)
	}
	stdin, err := sess.StdinPipe()
	if err != nil {
		sess.Close()
		client.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		sess.Close()
		client.Close()
		return nil, err
	}
	// Merge stderr into the terminal stream like a real tty.
	sess.Stderr = sess.Stdout
	if err := sess.Shell(); err != nil {
		sess.Close()
		client.Close()
		return nil, fmt.Errorf("启动 shell 失败: %w", err)
	}
	cl.sess = sess
	cl.stdin = stdin
	cl.stdout = stdout

	if opt.KeepAlive > 0 {
		cl.startKeepAlive(opt.KeepAlive)
	}
	return cl, nil
}

// isAuthError reports whether the SSH error means the credentials were
// rejected (as opposed to a network or protocol problem).
func isAuthError(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "unable to authenticate") ||
		strings.Contains(msg, "no supported methods remain") ||
		strings.Contains(msg, "permission denied")
}

func friendlyDialError(err error, addr string) error {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "unable to authenticate"):
		return fmt.Errorf("认证失败（用户名/密码/密钥不正确）: %s", addr)
	case strings.Contains(msg, "connection refused"):
		return fmt.Errorf("连接被拒绝，请检查 %s 是否开放 SSH 端口", addr)
	case strings.Contains(msg, "i/o timeout"), strings.Contains(msg, "deadline exceeded"):
		return fmt.Errorf("连接 %s 超时，请检查网络或防火墙", addr)
	case strings.Contains(msg, "no such host"):
		return fmt.Errorf("无法解析主机名 %s", strings.Split(addr, ":")[0])
	case strings.Contains(msg, "handshake failed"):
		// Keep the underlying reason: it distinguishes an auth failure from a
		// host-key rejection and from a genuine algorithm mismatch.
		return fmt.Errorf("SSH 握手失败: %s（%v）", addr, err)
	}
	return fmt.Errorf("连接到 %s 失败: %w", addr, err)
}

// startKeepAlive sends periodic keepalive requests.
func (c *Client) startKeepAlive(every time.Duration) {
	go func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-c.keepStop:
				return
			case <-t.C:
				_, _, err := c.conn.SendRequest("keepalive@openssh.com", true, nil)
				if err != nil {
					return
				}
			}
		}
	}()
}

// Read reads terminal output bytes.
func (c *Client) Read(p []byte) (int, error) { return c.stdout.Read(p) }

// Write sends terminal input bytes.
func (c *Client) Write(p []byte) (int, error) { return c.stdin.Write(p) }

// Resize applies a new window size.
func (c *Client) Resize(cols, rows int) error {
	if c.sess == nil {
		return nil
	}
	if cols <= 0 || rows <= 0 {
		return nil
	}
	return c.sess.WindowChange(rows, cols)
}

// Close tears down the session, tunnels and transport.
func (c *Client) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	close(c.keepStop)
	c.mu.Unlock()

	c.fwdMu.Lock()
	for _, f := range c.fwds {
		_ = f.Close()
	}
	c.fwds = nil
	c.fwdMu.Unlock()

	if c.sess != nil {
		_ = c.sess.Close()
	}
	if c.conn != nil {
		return c.conn.Close()
	}
	return nil
}

// clientConn exposes the underlying SSH client for forwarding.
// Conn exposes the underlying ssh.Client so an SFTP session can be opened on
// the SAME authenticated connection (works for password auth too).
func (c *Client) Conn() *ssh.Client { return c.conn }

// AddForward starts a forwarding rule and remembers it for cleanup.
func (c *Client) AddForward(f session.Forward) (*Forwarder, error) {
	fw, err := StartForward(c.conn, f)
	if err != nil {
		return nil, err
	}
	c.fwdMu.Lock()
	c.fwds = append(c.fwds, fw)
	c.fwdMu.Unlock()
	return fw, nil
}

// StartAutoForwards launches every rule marked Auto.
func (c *Client) StartAutoForwards() []error {
	var errs []error
	if c.cfg.Session == nil {
		return errs
	}
	for _, f := range c.cfg.Session.Forwards {
		if !f.Auto {
			continue
		}
		if _, err := c.AddForward(f); err != nil {
			errs = append(errs, fmt.Errorf("%s:%d → %s:%d: %w", f.BindHost, f.BindPort, f.DestHost, f.DestPort, err))
		}
	}
	return errs
}

var validHostPattern = regexp.MustCompile(`^[A-Za-z0-9._:\-\[\]]+$`)

// ProbeHostKey dials only far enough to fetch the server's host key, without
// authenticating. It is used to trust a host before an unattended connection
// (for example when only port forwarding is needed).
func ProbeHostKey(host string, port int, timeout time.Duration) (ssh.PublicKey, error) {
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	if timeout == 0 {
		timeout = 10 * time.Second
	}
	// The callback runs once during the handshake; capture via a buffered
	// channel so concurrent probes cannot interfere.
	got := make(chan ssh.PublicKey, 1)
	cfg := &ssh.ClientConfig{
		User: "probe",
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			select {
			case got <- key:
			default:
			}
			return errors.New("probe complete")
		},
		Timeout: timeout,
	}
	// ssh.Dial always returns an error here; we only care about the key.
	go func() { _, _ = ssh.Dial("tcp", addr, cfg) }()
	select {
	case key := <-got:
		return key, nil
	case <-time.After(timeout):
		return nil, fmt.Errorf("无法获取 %s 的主机密钥（连接超时）", addr)
	}
}

// SaveHostKey records a host key in known_hosts so future connections skip
// the prompt.
func SaveHostKey(path, host string, port int, key ssh.PublicKey) error {
	if port == 0 {
		port = 22
	}
	return newHostKeyStore(path).save(net.JoinHostPort(host, strconv.Itoa(port)), key)
}

// HasHostKey reports whether known_hosts already contains host:port.
func HasHostKey(path, host string, port int) bool {
	if port == 0 {
		port = 22
	}
	_, known := newHostKeyStore(path).lookup(net.JoinHostPort(host, strconv.Itoa(port)))
	return known
}

// ValidateSession performs pre-flight checks before connecting.
func ValidateSession(s *session.Session) error {
	if s.Protocol != session.ProtoSSH {
		return nil
	}
	if strings.TrimSpace(s.Host) == "" {
		return errors.New("主机地址不能为空")
	}
	if s.Port < 0 || s.Port > 65535 {
		return fmt.Errorf("端口 %d 无效", s.Port)
	}
	if strings.TrimSpace(s.Username) == "" {
		return errors.New("用户名不能为空")
	}
	if s.KeyPath != "" {
		p := expandHome(s.KeyPath)
		if _, err := os.Stat(p); err != nil {
			if alt, ok := resolveKeyPath(p); !ok || alt == p {
				return fmt.Errorf("私钥文件不存在: %s", s.KeyPath)
			}
		}
	}
	return nil
}
