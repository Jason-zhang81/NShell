package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"nshell/internal/config"
	"nshell/internal/keys"
	"nshell/internal/secret"
	"nshell/internal/serialx"
	"nshell/internal/session"
	"nshell/internal/shellx"
	"nshell/internal/sshx"
	"nshell/internal/telnetx"
	"nshell/internal/term"
	"nshell/internal/zmodem"
)

// sshPublicKey aliases the crypto/ssh type used by the auth provider.
type sshPublicKey = ssh.PublicKey

// sshFingerprint returns the SHA256 fingerprint string for a key.
func sshFingerprint(k ssh.PublicKey) string { return ssh.FingerprintSHA256(k) }

// wsSink adapts a WebSocket to term.Sink.
type wsSink struct {
	c      *wsConn
	closed chan struct{}
	once   sync.Once
	mu     sync.Mutex
}

func newWSSink(c *wsConn) *wsSink {
	return &wsSink{c: c, closed: make(chan struct{})}
}

func (s *wsSink) Send(m term.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.c.WriteText(term.Marshal(m))
}

func (s *wsSink) Closed() <-chan struct{} { return s.closed }

func (s *wsSink) close() { s.once.Do(func() { close(s.closed) }) }

// clientReq is the JSON body for POST /api/connect.
type clientReq struct {
	SessionID string          `json:"sessionId"`
	Override  *session.Session `json:"override"`
	Cols      int             `json:"cols"`
	Rows      int             `json:"rows"`
	ShellID   string          `json:"shellId"`
}

// prompt turns a question into a UI prompt and waits for the answer.
type promptReq struct {
	Kind        string   `json:"kind"` // password | passphrase | keyboard | hostkey
	SessionID   string   `json:"sessionId,omitempty"`
	Instruction string   `json:"instruction,omitempty"`
	Questions   []string `json:"questions,omitempty"`
	Echo        []bool   `json:"echo,omitempty"`
	Host        string   `json:"host,omitempty"`
	KeyType     string   `json:"keyType,omitempty"`
	Fingerprint string   `json:"fingerprint,omitempty"`
	Known       bool     `json:"known,omitempty"`
	Changed     bool     `json:"changed,omitempty"`
	// Seq is a monotonically increasing id so the UI can tell a retry from a
	// duplicate delivery of the same prompt.
	Seq int64 `json:"seq,omitempty"`
}

func (a *App) registerWS(mux *http.ServeMux) {
	// A terminal is created by POST /api/connect, which returns a tab ID; the
	// browser then opens /ws/term?tab=ID&token=....
	mux.HandleFunc("/api/connect", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		var req clientReq
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		tab, err := a.prepareTab(&req)
		if err != nil {
			fail(w, 400, "%v", err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"tabId": tab.ID,
			"title": tab.Title,
			// connInfo lets the UI show ssh://user@host:port in the status bar.
			"connInfo": tab.ConnInfo,
		})
	})

	mux.HandleFunc("/ws/term", func(w http.ResponseWriter, r *http.Request) {
		tabID := r.URL.Query().Get("tab")
		a.mu.Lock()
		tab, ok := a.tabs[tabID]
		a.mu.Unlock()
		if !ok {
			http.Error(w, "终端不存在", 404)
			return
		}
		ws, err := upgradeWS(w, r)
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		a.runTab(tab, ws)
	})

	// Answer a pending prompt.
	mux.HandleFunc("/api/prompt", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		var body struct {
			TabID   string   `json:"tabId"`
			Answers []string `json:"answers"`
			Accept  bool     `json:"accept"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		if err := a.answerPrompt(body.TabID, body.Answers, body.Accept); err != nil {
			fail(w, 400, "%v", err)
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	})

	// Resize a live terminal.
	mux.HandleFunc("/api/resize", func(w http.ResponseWriter, r *http.Request) {		var body struct {
			TabID string `json:"tabId"`
			Cols  int    `json:"cols"`
			Rows  int    `json:"rows"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		a.mu.Lock()
		tab := a.tabs[body.TabID]
		a.mu.Unlock()
		if tab == nil {
			fail(w, 404, "终端不存在")
			return
		}
		if rs, ok := tab.device.(resizable); ok {
			_ = rs.Resize(body.Cols, body.Rows)
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	})

	mux.HandleFunc("/api/close", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TabID string `json:"tabId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		a.mu.Lock()
		tab := a.tabs[body.TabID]
		a.mu.Unlock()
		if tab != nil {
			a.closeTab(tab)
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
	})

	// Quick-command broadcast to several terminals.
	mux.HandleFunc("/api/broadcast", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TabIDs  []string `json:"tabIds"`
			Command string   `json:"command"`
			Newline bool     `json:"newline"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		payload := body.Command
		if body.Newline {
			payload += "\r"
		}
		sent := 0
		a.mu.Lock()
		targets := make([]*Tab, 0, len(body.TabIDs))
		for _, id := range body.TabIDs {
			if t := a.tabs[id]; t != nil {
				targets = append(targets, t)
			}
		}
		a.mu.Unlock()
		for _, t := range targets {
			if _, err := t.device.Write([]byte(payload)); err == nil {
				sent++
			}
		}
		writeJSON(w, 200, map[string]any{"sent": sent})
	})

	// ZMODEM upload: stream local files to a running `rz` on the remote side.
	// The browser drops file paths (obtained through the file picker) here.
	mux.HandleFunc("/api/upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		var body struct {
			TabID string   `json:"tabId"`
			Paths []string `json:"paths"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		if len(body.Paths) == 0 {
			fail(w, 400, "没有选择文件")
			return
		}
		a.mu.Lock()
		tab := a.tabs[body.TabID]
		a.mu.Unlock()
		if tab == nil {
			fail(w, 404, "终端不存在")
			return
		}
		if tab.zmodemBusy {
			fail(w, 409, "该终端正在进行 ZMODEM 传输")
			return
		}
		tab.zmodemBusy = true
		defer func() { tab.zmodemBusy = false }()

		// Verify all paths exist before touching the terminal. Paths are also
		// confined to the same roots the file picker may browse, so a stolen
		// token cannot exfiltrate arbitrary files (e.g. C:\Windows\...) over
		// ZMODEM.
		for _, p := range body.Paths {
			if _, err := resolveBrowsePath(p, a.DataDir); err != nil {
				fail(w, 403, "不允许的文件路径 %s: %v", p, err)
				return
			}
			if st, err := os.Stat(p); err != nil || st.IsDir() {
				fail(w, 400, "文件不存在或不是普通文件: %s", p)
				return
			}
		}
		if err := a.sendWithZmodem(tab, body.Paths); err != nil {
			fail(w, 500, "%v", err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "count": len(body.Paths)})
	})

	// Multipart upload: the browser sends the file BYTES (it cannot reveal the
	// local path of a dragged file), we stage them under data/uploads and then
	// push them through ZMODEM to the remote `rz`.
	mux.HandleFunc("/api/upload/files", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		tabID := r.URL.Query().Get("tabId")
		a.mu.Lock()
		tab := a.tabs[tabID]
		a.mu.Unlock()
		if tab == nil {
			fail(w, 404, "终端不存在")
			return
		}
		if tab.zmodemBusy {
			fail(w, 409, "该终端正在进行 ZMODEM 传输")
			return
		}

		paths, cleanup, err := a.saveUploaded(w, r)
		if err != nil {
			if errors.Is(err, errUploadTooLarge) {
				fail(w, 413, "%v", err)
				return
			}
			fail(w, 400, "%v", err)
			return
		}
		defer cleanup()

		tab.zmodemBusy = true
		defer func() { tab.zmodemBusy = false }()

		// Prefer SFTP: it rides the existing authenticated SSH connection, so it
		// works for password logins and needs nothing installed on the server.
		remoteDir := r.URL.Query().Get("dir")
		if serr := a.uploadViaSFTP(tab, paths, remoteDir); serr != nil {
			// Fall back to ZMODEM (requires  on the remote side).
			if zerr := a.sendWithZmodem(tab, paths); zerr != nil {
				fail(w, 500, "上传失败: %v；ZMODEM 回退也失败: %v", serr, zerr)
				return
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true, "count": len(paths)})
	})

	a.registerFileResolveRoutes(mux)
}

// sendWithZmodem streams the given local files to the remote `rz` on this
// terminal, reporting progress into the terminal and enforcing a deadline.
func (a *App) sendWithZmodem(tab *Tab, paths []string) error {
	if len(paths) == 0 {
		return fmt.Errorf("没有要上传的文件")
	}
	for _, p := range paths {
		if st, err := os.Stat(p); err != nil || st.IsDir() {
			return fmt.Errorf("文件不存在或不是普通文件: %s", p)
		}
	}
	if tab.bridge != nil {
		tab.bridge.SendToClient(term.Message{
			Type: term.FrameInfo,
			Msg:  fmt.Sprintf("开始 ZMODEM 上传 %d 个文件…", len(paths)),
		})
	}
	type sendResult struct{ err error }
	done := make(chan sendResult, 1)
	go func() {
		done <- sendResult{zmodem.Send(tab.device, tab.device, paths, func(name string, sent, total int64) {
			if total > 0 && (sent == total || sent%(256*1024) == 0) {
				if tab.bridge != nil {
					tab.bridge.SendToClient(term.Message{
						Type: term.FrameInfo,
						Msg:  fmt.Sprintf("上传 %s: %d/%d 字节", name, sent, total),
					})
				}
			}
		})}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			return fmt.Errorf("ZMODEM 上传失败: %w", res.err)
		}
		return nil
	case <-time.After(5 * time.Minute):
		return fmt.Errorf("ZMODEM 上传超时")
	}
}

// prepareTab resolves a session (or override) and opens the transport.
func (a *App) prepareTab(req *clientReq) (*Tab, error) {
	cfg := a.Config.Get()

	var s *session.Session
	switch {
	case req.Override != nil:
		cp := *req.Override
		cp.Normalize()
		if err := sealSession(&cp); err != nil {
			return nil, err
		}
		s = &cp
	case req.SessionID != "":
		stored, ok := a.Sessions.Get(req.SessionID)
		if !ok {
			return nil, errors.New("会话不存在")
		}
		s = &stored
	case req.ShellID != "":
		return a.startLocalTab(req.ShellID, req.Cols, req.Rows, cfg)
	default:
		return nil, errors.New("缺少会话参数")
	}

	cols, rows := req.Cols, req.Rows
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 32
	}

	tab := &Tab{
		ID:      NewToken()[:12],
		Title:   s.Name,
		Proto:   s.Protocol,
		Created: time.Now(),
		ConnInfo: connInfo{
			Protocol: string(s.Protocol),
			Host:     s.Host,
			Port:     s.Port,
			Username: s.Username,
		},
		closeCh: make(chan struct{}),
	}
	if s.Protocol == session.ProtoSerial && s.Serial != nil {
		tab.ConnInfo.SerialPort = s.Serial.Port
	}

	switch s.Protocol {
	case session.ProtoSSH:
		if err := sshx.ValidateSession(s); err != nil {
			return nil, err
		}
		ls := &lazySSH{app: a, s: s, cols: cols, rows: rows, cfg: cfg, tab: tab}
		tab.device = ls
		// If this session has auto-start forwarding and we can authenticate
		// without prompting, bring the connection up now so the tunnels start
		// even before a terminal attaches.
		if len(s.Forwards) > 0 {
			ls.tryDialWithStoredCreds()
		}
	case session.ProtoTelnet:
		c, err := telnetx.Dial(context.Background(), s.Host, s.Port, s.TerminalType, cols, rows)
		if err != nil {
			return nil, err
		}
		tab.device = c
	case session.ProtoSerial:
		p, err := serialx.Open(s.Serial)
		if err != nil {
			return nil, err
		}
		tab.device = p
	default:
		return nil, fmt.Errorf("不支持的协议: %s", s.Protocol)
	}

	a.mu.Lock()
	a.tabs[tab.ID] = tab
	a.mu.Unlock()
	return tab, nil
}

// lazySSH defers the SSH handshake until the WebSocket is attached, so that
// interactive password prompts can be delivered to the UI.
type lazySSH struct {
	app      *App
	s        *session.Session
	cols     int
	rows     int
	cfg      config.Settings
	tab      *Tab
	client   *sshx.Client
	mu       sync.Mutex
	dialOnce sync.Once
	dialErr  error
	// savedPassword records that this dial wrote a password back to the saved
	// session, so the UI can tell the user it will not be asked again.
	savedPassword bool
}

// Read blocks until the SSH connection is established, then reads output.
func (l *lazySSH) Read(p []byte) (int, error) {
	l.mu.Lock()
	c := l.client
	l.mu.Unlock()
	if c == nil {
		time.Sleep(50 * time.Millisecond)
		return 0, nil
	}
	return c.Read(p)
}

func (l *lazySSH) Write(p []byte) (int, error) {
	l.mu.Lock()
	c := l.client
	l.mu.Unlock()
	if c == nil {
		return 0, errors.New("尚未连接")
	}
	return c.Write(p)
}

func (l *lazySSH) Resize(cols, rows int) error {
	l.mu.Lock()
	c := l.client
	l.mu.Unlock()
	if c == nil {
		return nil
	}
	return c.Resize(cols, rows)
}

func (l *lazySSH) Close() error {
	l.mu.Lock()
	c := l.client
	l.mu.Unlock()
	if c != nil {
		return c.Close()
	}
	return nil
}

// tryDialWithStoredCreds attempts the SSH handshake using only credentials
// already saved with the session (no UI prompts). It is used at connect time
// so auto-start forwarding works even before a terminal is attached. Failure
// is silent: the WebSocket path will retry with prompts.
func (l *lazySSH) tryDialWithStoredCreds() {
	s := l.s
	// We can only proceed unattended when we have something to authenticate
	// with and the host key is already trusted.
	password, _, err := openSessionSecrets(s)
	if err != nil {
		return
	}
	hasCred := s.AuthType == session.AuthKey || s.KeyPath != "" || password != ""
	if !hasCred {
		return
	}
	if s.AuthType == session.AuthAgent {
		return // agent auth is better handled interactively
	}
	// Only auto-dial when the host key is already known; otherwise we would
	// have nowhere to show the trust prompt.
	if !hostKeyTrusted(l.app.KnownHostsPath, s.Host, s.Port) {
		return
	}
	_ = l.dial()
}

// hostKeyTrusted reports whether known_hosts already has an entry for host:port.
func hostKeyTrusted(path, host string, port int) bool {
	if port == 0 {
		port = 22
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	for _, line := range sshx.ListKnownHosts(path) {
		if strings.HasPrefix(line, addr+" ") {
			return true
		}
	}
	return false
}

// dial performs the SSH handshake using credentials from the UI when needed.
func (l *lazySSH) dial() error {
	l.dialOnce.Do(func() {
		provider := &uiAuthProvider{app: l.app, tab: l.tab, s: l.s}
		password, passphrase, err := openSessionSecrets(l.s)
		if err != nil {
			l.dialErr = err
			return
		}
		// With "remember password" off, a stored secret must not be used
		// silently either — the user expects to be asked every time.
		if !l.app.Config.Get().RememberPassword {
			password, passphrase = "", ""
		}
		provider.password = password
		provider.passphrase = passphrase

		keep := time.Duration(l.s.KeepAliveSec) * time.Second
		if keep == 0 {
			keep = 30 * time.Second
		}
		c, derr := sshx.Dial(context.Background(), sshx.ConnectOptions{
			Session:      l.s,
			TerminalType: l.s.TerminalType,
			Cols:         l.cols,
			Rows:         l.rows,
			KeepAlive:    keep,
		}, provider, l.app.KnownHostsPath)
		if derr != nil {
			l.dialErr = derr
			return
		}
		l.mu.Lock()
		l.client = c
		l.mu.Unlock()
		// Persist anything typed at the inline prompt so the next launch can
		// connect without asking again.
		l.savedPassword = l.app.rememberCredentials(l.s, provider.password, provider.passphrase)
		// Remember the client on the tab so SFTP uploads reuse this connection.
		l.tab.mu.Lock()
		l.tab.sshClient = c
		l.tab.mu.Unlock()

		// Auto-start forwarding rules.
		errs := c.StartAutoForwards()
		if len(errs) > 0 {
			l.tab.mu.Lock()
			for _, e := range errs {
				l.tab.forwards = append(l.tab.forwards, "失败: "+e.Error())
			}
			l.tab.mu.Unlock()
		} else {
			for _, f := range l.s.Forwards {
				if f.Auto {
					l.tab.mu.Lock()
					l.tab.forwards = append(l.tab.forwards, fmt.Sprintf("%s %s:%d → %s:%d",
						f.Kind, f.BindHost, f.BindPort, f.DestHost, f.DestPort))
					l.tab.mu.Unlock()
				}
			}
		}
	})
	return l.dialErr
}

// rememberCredentials writes a successfully used password/passphrase back to
// the saved session so the next connection can authenticate unattended.
// Only stored sessions are touched; ad-hoc quick connects have no record.
func (a *App) rememberCredentials(s *session.Session, password, passphrase string) (savedPassword bool) {
	if s == nil || s.ID == "" || (password == "" && passphrase == "") {
		return false
	}
	if !a.Config.Get().RememberPassword {
		return false
	}
	cur, ok := a.Sessions.Get(s.ID)
	if !ok {
		return false
	}
	changed := false
	if password != "" {
		old, err := secret.Open(cur.Password)
		if err != nil || old != password {
			sealed, serr := secret.Seal(password)
			if serr != nil {
				return false
			}
			cur.Password = sealed
			changed, savedPassword = true, true
		}
	}
	if passphrase != "" {
		old, err := secret.Open(cur.Passphrase)
		if err != nil || old != passphrase {
			sealed, serr := secret.Seal(passphrase)
			if serr != nil {
				return savedPassword
			}
			cur.Passphrase = sealed
			changed = true
		}
	}
	if !changed {
		return false
	}
	if _, err := a.Sessions.Update(cur); err != nil {
		log.Printf("保存会话密码失败: %v", err)
		return false
	}
	// Keep the in-memory copy the tab dials from consistent with what was saved.
	s.Password = cur.Password
	s.Passphrase = cur.Passphrase
	return savedPassword
}

// runTab attaches a WebSocket to a tab and pumps data both ways.
func (a *App) runTab(tab *Tab, ws *wsConn) {
	sink := newWSSink(ws)

	// Register the sink on the tab BEFORE dialing: the SSH handshake may need
	// to prompt for a password or host key, and promptUser sends through the
	// tab's bridge/sink.
	tab.mu.Lock()
	tab.sink = sink
	tab.mu.Unlock()

	// If this tab needs an interactive handshake, do it before pumping.
	if ls, ok := tab.device.(*lazySSH); ok {
		sink.Send(term.Message{Type: term.FrameInfo, Msg: "正在连接 " + ls.s.Host + "…"})
		if err := ls.dial(); err != nil {
			sink.Send(term.Message{Type: term.FrameError, Msg: err.Error()})
			sink.Send(term.Message{Type: term.FrameExit})
			ws.Close()
			a.closeTab(tab)
			return
		}
			sink.Send(term.Message{Type: term.FrameInfo, Msg: "已连接"})
			if ls.savedPassword {
				sink.Send(term.Message{Type: term.FrameInfo, Msg: "密码已保存，下次直接连接"})
			}
		// Record the use only after a real connection succeeded, so the tree's
		// recency ordering reflects hosts that actually worked.
		if ls.s.ID != "" {
			_ = a.Sessions.Touch(ls.s.ID)
		}
		tab.mu.Lock()
		fwds := append([]string(nil), tab.forwards...)
		tab.mu.Unlock()
		if len(fwds) > 0 {
			sink.Send(term.Message{Type: term.FrameFwd, Msg: strings.Join(fwds, "\n")})
		}
	}

	bridge := term.NewBridge(tab.device, tab.device, sink)
	tab.mu.Lock()
	tab.bridge = bridge
	tab.mu.Unlock()

	// Attach keyword highlighting and session logging.
	cfg := a.Config.Get()
	if hl, errs := term.NewHighlighter(cfg.HighlightRules); hl.RuleCount() > 0 && len(errs) == 0 {
		bridge.Transform(hl.Apply)
	}
	if cfg.LogAuto {
		dir := cfg.LogDir
		if dir == "" {
			dir = a.LogDir
		}
		if lw, err := term.NewLogWriter(dir, tab.Title, cfg.LogTimestamp); err == nil {
			tab.log = lw
			bridge.SetOutputHook(func(b []byte) { _, _ = lw.Write(b) })
		}
	}

	bridge.Start()

	// Client -> terminal.
	go func() {
		defer sink.close()
		for {
			op, payload, err := ws.readFrame()
			if err != nil {
				return
			}
			switch op {
			case opText:
				var msg struct {
					T string `json:"t"`
					D string `json:"d"`
					Cols int  `json:"cols"`
					Rows int  `json:"rows"`
				}
				if json.Unmarshal(payload, &msg) != nil {
					continue
				}
				switch msg.T {
				case "in":
					data, derr := base64.StdEncoding.DecodeString(msg.D)
					if derr == nil && len(data) > 0 {
						_, _ = tab.device.Write(data)
					}
				case "resize":
					if rs, ok := tab.device.(resizable); ok {
						_ = rs.Resize(msg.Cols, msg.Rows)
					}
				case "ping":
					_ = ws.WriteText([]byte(`{"t":"pong"}`))
				}
			case opBinary:
				// Binary frames carry raw keystrokes for minimal latency.
				_, _ = tab.device.Write(payload)
			case opPing:
				_ = ws.writeFrame(opPong, payload)
			case opClose:
				a.closeTab(tab)
				return
			}
		}
	}()

	// Terminal -> client; exits when the bridge reports end of stream.
	done := make(chan struct{})
	go func() {
		bridge.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-sink.Closed():
	case <-tab.closeCh:
	}

	if tab.log != nil {
		_ = tab.log.Close()
	}
	ws.Close()
}

// closeTab tears down a tab and removes it from the registry.
func (a *App) closeTab(tab *Tab) {
	tab.mu.Lock()
	if tab.closed {
		tab.mu.Unlock()
		return
	}
	tab.closed = true
	tab.mu.Unlock()

	if tab.device != nil {
		_ = tab.device.Close()
	}
	if tab.log != nil {
		_ = tab.log.Close()
	}
	close(tab.closeCh)

	a.mu.Lock()
	delete(a.tabs, tab.ID)
	a.mu.Unlock()
}

// uiAuthProvider implements sshx.AuthProvider using UI prompts.
type uiAuthProvider struct {
	app        *App
	tab        *Tab
	s          *session.Session
	password   string
	passphrase string
	// attempts counts how many times we have asked for a password, so the UI
	// can show "密码错误，请重新输入" on the second and later prompts.
	attempts int
}

// ResetSecret clears cached credentials so the next Password() call prompts the
// user again. Called by the SSH layer after the server rejects an attempt.
func (p *uiAuthProvider) ResetSecret() {
	p.password = ""
	p.passphrase = ""
	p.attempts++
}

func (p *uiAuthProvider) Password(ctx context.Context, s *session.Session) (string, error) {
	if p.password != "" {
		return p.password, nil
	}
	// The prompt is rendered inline in the terminal; the reply arrives through
	// the same channel as before, so no dialog is involved.
	label := fmt.Sprintf("%s@%s 的密码", s.Username, s.Host)
	if p.attempts > 0 {
		label = "密码错误，请重新输入"
	}
	ans, _, err := p.app.promptUser(p.tab, promptReq{
		Kind:        "password",
		Instruction: label,
	})
	if err != nil {
		return "", err
	}
	if len(ans) == 0 || ans[0] == "" {
		return "", errors.New("未提供密码")
	}
	p.password = ans[0]
	return ans[0], nil
}

func (p *uiAuthProvider) Passphrase(ctx context.Context, s *session.Session) (string, error) {
	if p.passphrase != "" {
		return p.passphrase, nil
	}
	ans, _, err := p.app.promptUser(p.tab, promptReq{
		Kind:        "passphrase",
		Instruction: func() string {
			if p.attempts > 0 {
				return "口令错误，请重新输入"
			}
			return fmt.Sprintf("私钥 %s 的口令", filepath.Base(s.KeyPath))
		}(),
	})
	if err != nil {
		return "", err
	}
	if len(ans) == 0 || ans[0] == "" {
		return "", errors.New("未提供私钥口令")
	}
	p.passphrase = ans[0]
	return ans[0], nil
}

func (p *uiAuthProvider) KeyboardInteractive(ctx context.Context, name, instruction string, questions []string, echos []bool) ([]string, error) {
	// Most sshd configs drive password auth through keyboard-interactive. If we
	// already hold a password (saved or typed once), answer a single masked
	// question with it instead of prompting again — otherwise a saved password
	// would still require the user to retype it on every connection.
	if len(questions) == 1 && !echos[0] && p.password != "" {
		return []string{p.password}, nil
	}
	ans, _, err := p.app.promptUser(p.tab, promptReq{
		Kind: "keyboard", Instruction: instruction, Questions: questions, Echo: echos,
	})
	if err != nil {
		return nil, err
	}
	if len(ans) != len(questions) {
		return nil, errors.New("回答数量不匹配")
	}
	// Cache a single-answer password prompt for retries.
	if len(ans) == 1 && len(questions) == 1 && !echos[0] {
		p.password = ans[0]
	}
	return ans, nil
}

func (p *uiAuthProvider) HostKeyDecision(ctx context.Context, host string, key sshPublicKey, known bool, changed bool) error {
	_, accept, err := p.app.promptUser(p.tab, promptReq{
		Kind:        "hostkey",
		Host:        host,
		KeyType:     key.Type(),
		Fingerprint: sshFingerprint(key),
		Known:       known,
		Changed:     changed,
	})
	if err != nil {
		return err
	}
	if !accept {
		return errors.New("用户拒绝了主机密钥")
	}
	return nil
}

// promptUser sends a prompt frame and waits for /api/prompt. The answers are
// returned verbatim; the accept flag is only meaningful for host-key prompts.
func (a *App) promptUser(tab *Tab, req promptReq) ([]string, bool, error) {
	ch := make(chan promptAnswer, 1)
	a.promptMu.Lock()
	a.prompts[tab.ID] = ch
	a.promptKind[tab.ID] = req.Kind
	a.promptMu.Unlock()
	defer func() {
		a.promptMu.Lock()
		delete(a.prompts, tab.ID)
		delete(a.promptKind, tab.ID)
		a.promptMu.Unlock()
	}()

	a.promptMu.Lock()
	a.promptSeq++
	req.Seq = a.promptSeq
	a.promptMu.Unlock()
	payload, _ := json.Marshal(req)
	tab.mu.Lock()
	bridge := tab.bridge
	sink := tab.sink
	tab.mu.Unlock()
	if bridge == nil && sink == nil {
		// No terminal is attached yet, so no one can answer. Fail fast instead
		// of blocking for minutes — the caller will retry once a WebSocket is
		// connected.
		return nil, false, errors.New("需要交互式输入，但当前没有已连接的终端")
	}
	if bridge != nil {
		bridge.SendToClient(term.Message{Type: "prompt", Msg: string(payload)})
	} else if sink != nil {
		sink.Send(term.Message{Type: "prompt", Msg: string(payload)})
	}
	select {
	case ans := <-ch:
		if ans.err != nil {
			return nil, false, ans.err
		}
		return ans.answers, ans.accept, nil
	case <-time.After(5 * time.Minute):
		return nil, false, errors.New("等待输入超时")
	}
}

type promptAnswer struct {
	answers []string
	accept  bool
	err     error
}

// pendingPromptKind reports what a tab is waiting for, or "" when idle.
func (a *App) pendingPromptKind(tabID string) string {
	a.promptMu.Lock()
	defer a.promptMu.Unlock()
	return a.promptKind[tabID]
}

// answerPrompt hands the user's answers to the waiting authentication call.
func (a *App) answerPrompt(tabID string, answers []string, accept bool) error {
	a.promptMu.Lock()
	ch, ok := a.prompts[tabID]
	a.promptMu.Unlock()
	if !ok {
		return errors.New("没有待处理的提示")
	}
	// answers must reach the auth provider EXACTLY as typed. "accept" is a
	// separate signal used only by the host-key prompt.
	ch <- promptAnswer{answers: answers, accept: accept}
	return nil
}

// startLocalTab opens a local shell in a ConPTY.
func (a *App) startLocalTab(shellID string, cols, rows int, cfg config.Settings) (*Tab, error) {
	var target shellx.Shell
	for _, sh := range shellx.Available() {
		if sh.ID == shellID {
			target = sh
			break
		}
	}
	if target.Exe == "" {
		return nil, fmt.Errorf("未找到本地 shell: %s", shellID)
	}
	if cols <= 0 {
		cols = 120
	}
	if rows <= 0 {
		rows = 32
	}
	pt, err := shellx.Start(target.Exe, target.Args, cols, rows)
	if err != nil {
		return nil, err
	}
	tab := &Tab{
		ID:       NewToken()[:12],
		Title:    target.Name,
		Proto:    session.ProtoLocal,
		Created:  time.Now(),
		ConnInfo: connInfo{Protocol: "local"},
		device:   pt,
		closeCh:  make(chan struct{}),
	}
	a.mu.Lock()
	a.tabs[tab.ID] = tab
	a.mu.Unlock()
	return tab, nil
}

// availableShells exposes local shell choices to the UI.
func availableShells() []shellx.Shell { return shellx.Available() }

var _ = io.EOF
var _ = os.Getenv
var _ = filepath.Join
var _ = strconv.Itoa
var _ = keys.DefaultDir
var _ = secret.Seal
