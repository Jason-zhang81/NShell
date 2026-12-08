// Package app wires the HTTP API, WebSocket terminals and the desktop window.
package app

import (
	"context"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"nshell/internal/config"
	"nshell/internal/session"
	"nshell/internal/term"
)

// App holds shared server state.
type App struct {
	DataDir  string
	Sessions *session.Store
	Config   *config.Manager

	Token string
	Addr  string

	mu   sync.Mutex
	tabs map[string]*Tab

	// Interactive prompts (password, host key) keyed by tab ID.
	promptMu sync.Mutex
	prompts  map[string]chan promptAnswer
	// promptKind records what each pending prompt is asking for, so the UI can
	// route quick-bar input to the right place.
	promptKind map[string]string
	// promptSeq numbers prompts so the UI distinguishes a retry from a repeat.
	promptSeq int64

	KnownHostsPath string

	LogDir string

	// Version shown in the UI.
	Version string
}

// Tab is one live terminal.
type Tab struct {
	ID      string
	Title   string
	Proto   session.Protocol
	Created time.Time

	// ConnInfo describes where this tab points, for the status bar.
	ConnInfo connInfo `json:"connInfo"`

	device device
	// sshClient is kept so SFTP uploads can reuse the authenticated connection.
	sshClient interface{ Conn() *ssh.Client }
	bridge *term.Bridge
	sink   term.Sink
	log    *term.LogWriter

	mu       sync.Mutex
	closed   bool
	forwards []string
	// zmodemBusy guards against overlapping ZMODEM transfers on one terminal.
	zmodemBusy bool

	closeCh chan struct{}
}

// connInfo is the displayable connection target.
type connInfo struct {
	Protocol   string `json:"protocol"`
	Host       string `json:"host,omitempty"`
	Port       int    `json:"port,omitempty"`
	Username   string `json:"username,omitempty"`
	SerialPort string `json:"serialPort,omitempty"`
}

// device is the common terminal transport surface implemented by SSH, Telnet,
// serial and local-shell connections.
type device interface {
	Read([]byte) (int, error)
	Write([]byte) (int, error)
	Close() error
}

// resizable is implemented by transports that track window dimensions.
type resizable interface {
	Resize(cols, rows int) error
}

// New prepares the data directory and loads persisted state.
func New(dataDir string) (*App, error) {
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, err
	}
	store, err := session.NewStore(dataDir)
	if err != nil {
		return nil, err
	}
	cfg, err := config.New(dataDir)
	if err != nil {
		return nil, err
	}
	a := &App{
		DataDir:        dataDir,
		Sessions:       store,
		Config:         cfg,
		tabs:           map[string]*Tab{},
		prompts:        map[string]chan promptAnswer{},
		promptKind:     map[string]string{},
		KnownHostsPath: filepath.Join(dataDir, "known_hosts"),
		LogDir:         filepath.Join(dataDir, "logs"),
		Version:        "1.1",
	}
	return a, nil
}

// StartServer binds a loopback listener and serves the UI.
//
// The token is persisted and the port is fixed so the URL is stable across
// restarts — a browser tab opened once keeps working.
func (a *App) StartServer(webFS fs.FS, preferredPort int) error {
	a.Token = loadOrCreateToken(a.DataDir)

	ln, err := listenLocal(preferredPort)
	if err != nil {
		return err
	}
	a.Addr = ln.Addr().String()

	mux := http.NewServeMux()
	a.registerRoutes(mux, http.FS(webFS))

	// Cache-busting: the UI is a single page that loads a few local assets.
	// WebView2 can keep an old app.css/app.js across restarts even with
	// no-store, which made CSS fixes appear to do nothing. Rewrite the asset
	// references in index.html to carry a per-process build id so each launch
	// fetches fresh files.
	bust := buildID()
	mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "" || path == "/" || strings.HasSuffix(path, "/index.html") {
			raw, err := fs.ReadFile(webFS, "index.html")
			if err != nil {
				http.Error(w, "缺少 index.html", 500)
				return
			}
			page := strings.ReplaceAll(string(raw), `"/css/app.css"`, `"/css/app.css?v=`+bust+`"`)
			page = strings.ReplaceAll(page, `"/js/app.js"`, `"/js/app.js?v=`+bust+`"`)
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(page))
			return
		}
		http.FileServer(http.FS(webFS)).ServeHTTP(w, r)
	}))

	srv := &http.Server{
		Handler:           securityHeaders(noCache(a.authMiddleware(mux))),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("HTTP 服务退出: %v", err)
		}
	}()
	return nil
}

// URL returns the loopback URL including the auth token.
func (a *App) URL() string {
	return "http://" + a.Addr + "/?token=" + a.Token
}

// buildID returns a value that changes on every process start. It is appended
// to asset URLs so a restarted binary never serves a stale cached file.
func buildID() string {
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

// tokenEqual compares the supplied token with the real one in constant time so
// that response timing cannot be used to recover it byte by byte.
func tokenEqual(supplied, real string) bool {
	if supplied == "" || real == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(supplied), []byte(real)) == 1
}

// authMiddleware requires the token on API and WebSocket routes. Static
// assets are served without a token because the page load itself cannot set
// headers; the token gates every state-changing endpoint instead.
func (a *App) authMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/ws/") {
			tok := r.URL.Query().Get("token")
			if tok == "" {
				tok = r.Header.Get("X-Token")
			}
			if !tokenEqual(tok, a.Token) {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			// Reject cross-origin requests outright: the only legitimate
			// client is the embedded page.
			if origin := r.Header.Get("Origin"); origin != "" {
				if !strings.Contains(origin, a.Addr) {
					http.Error(w, "forbidden origin", http.StatusForbidden)
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// securityHeaders applies a restrictive policy to every response.
//
// Everything the page needs is served from this origin, so the policy can be
// tight: no remote scripts, no inline scripts, no framing. 'unsafe-inline' is
// allowed for styles only because xterm.js and the settings panel set element
// styles at runtime; script-src stays strict.
func securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; " +
		"script-src 'self'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; " +
		"font-src 'self' data:; " +
		"connect-src 'self' ws://127.0.0.1:* ws://localhost:*; " +
		"object-src 'none'; " +
		"base-uri 'none'; " +
		"form-action 'none'; " +
		"frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", csp)
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		next.ServeHTTP(w, r)
	})
}

func noCache(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		next.ServeHTTP(w, r)
	})
}

// writeJSON sends a JSON response.
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// apiError is the standard error body.
type apiError struct {
	Error string `json:"error"`
}

func fail(w http.ResponseWriter, code int, format string, args ...any) {
	writeJSON(w, code, apiError{Error: fmt.Sprintf(format, args...)})
}

// Shutdown closes every live tab.
func (a *App) Shutdown() {
	a.mu.Lock()
	tabs := make([]*Tab, 0, len(a.tabs))
	for _, t := range a.tabs {
		tabs = append(tabs, t)
	}
	a.mu.Unlock()
	for _, t := range tabs {
		a.closeTab(t)
	}
}

// mustB64 decodes base64 terminal input from the browser.
func mustB64(s string) ([]byte, error) {
	return base64.StdEncoding.DecodeString(s)
}

var errTabNotFound = errors.New("终端不存在")

var _ = context.Background
