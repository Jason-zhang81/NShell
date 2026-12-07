package app

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"nshell/internal/secret"
)

// defaultPort is the fixed port the app prefers. A stable port plus a stable
// token means the browser tab keeps working across restarts instead of going
// dead every time the process is restarted.
const defaultPort = 18777

// NewToken creates a fresh random session token.
func NewToken() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("t%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

// loadOrCreateToken reuses a persisted token so bookmarked URLs stay valid.
// The token is DPAPI-sealed at rest: another process on the same machine can
// read the file but not recover the token from it.
func loadOrCreateToken(dataDir string) string {
	path := filepath.Join(dataDir, "token.txt")
	if raw, err := os.ReadFile(path); err == nil {
		text := strings.TrimSpace(string(raw))
		if tok := decodeToken(text); len(tok) >= 16 {
			// Upgrade a legacy plaintext file in place so the next launch
			// finds a sealed token. The token value is unchanged, so an open
			// browser tab keeps working.
			if !strings.HasPrefix(text, "dpapi:") {
				_ = os.WriteFile(path, []byte(encodeToken(tok)+"\n"), 0o600)
			}
			return tok
		}
	}
	tok := NewToken()
	_ = os.WriteFile(path, []byte(encodeToken(tok)+"\n"), 0o600)
	return tok
}

// encodeToken seals a token for storage. A legacy plaintext value (from an
// older build) is returned as-is so an upgrade keeps the existing browser tab
// working; the next write seals it.
func encodeToken(tok string) string {
	sealed, err := secret.Seal(tok)
	if err != nil || sealed == "" {
		return tok
	}
	return sealed
}

// decodeToken accepts both the sealed form and a legacy plaintext token.
func decodeToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "dpapi:") {
		plain, err := secret.Open(raw)
		if err != nil {
			return ""
		}
		return plain
	}
	return raw
}

// ReadToken returns the stored token for a data directory, or "" when there is
// none. main uses it to probe an already-running instance before the App is
// constructed.
func ReadToken(dataDir string) string {
	raw, err := os.ReadFile(filepath.Join(dataDir, "token.txt"))
	if err != nil {
		return ""
	}
	return decodeToken(string(raw))
}

// WriteServerURL publishes the live URL so a user or script can find the
// running instance. The URL embeds the token, so the file is DPAPI-sealed: it
// stays readable by this Windows account and unreadable to anything else.
func WriteServerURL(dataDir, url string) error {
	sealed, err := secret.Seal(url)
	if err != nil || sealed == "" {
		sealed = url // sealing failed: keep the app usable
	}
	return os.WriteFile(filepath.Join(dataDir, "server-url.txt"), []byte(sealed+"\n"), 0o600)
}

// ReadServerURL returns the published URL, transparently handling files
// written by older builds in plaintext.
func ReadServerURL(dataDir string) string {
	raw, err := os.ReadFile(filepath.Join(dataDir, "server-url.txt"))
	if err != nil {
		return ""
	}
	val := strings.TrimSpace(string(raw))
	if strings.HasPrefix(val, "dpapi:") {
		plain, derr := secret.Open(val)
		if derr != nil {
			return ""
		}
		return strings.TrimSpace(plain)
	}
	return val
}

// listenLocal binds the preferred port, falling back to the next few ports and
// finally to an ephemeral port if all are taken.
func listenLocal(preferred int) (net.Listener, error) {
	for p := preferred; p < preferred+20; p++ {
		if ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(p)); err == nil {
			return ln, nil
		}
	}
	return net.Listen("tcp", "127.0.0.1:0")
}
