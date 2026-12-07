package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// runningInstanceURL returns the URL of a healthy NShell already using this
// data directory, or "" when none is running.
//
// The check reads data/server-url.txt and probes /api/meta with the stored
// token. Returning the existing URL lets a second launch focus the running
// instance instead of starting another server on a different port.
func runningInstanceURL(dataDir string) string {
	raw, err := os.ReadFile(filepath.Join(dataDir, "server-url.txt"))
	if err != nil {
		return ""
	}
	url := strings.TrimSpace(string(raw))
	if url == "" {
		return ""
	}
	// Quick liveness probe: any 2xx from /api/meta means the app is up. The
	// endpoint requires a token, so also accept 401 as "alive, wrong token".
	idx := strings.Index(url, "/?token=")
	if idx < 0 {
		return ""
	}
	base := url[:idx]
	token := url[idx+len("/?token="):]

	client := &http.Client{Timeout: 1200 * time.Millisecond}
	resp, err := client.Get(base + "/api/meta?token=" + token)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusUnauthorized {
		return url
	}
	return ""
}
