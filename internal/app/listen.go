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
// The token lives in <dataDir>/token.txt with owner-only permissions.
func loadOrCreateToken(dataDir string) string {
	path := filepath.Join(dataDir, "token.txt")
	if raw, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(raw))
		if len(tok) >= 16 {
			return tok
		}
	}
	tok := NewToken()
	_ = os.WriteFile(path, []byte(tok+"\n"), 0o600)
	return tok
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
