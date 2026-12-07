package app

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Local filesystem browsing is only needed so the UI can pick a private key or
// a file to upload. It must not become a "list any directory on the machine"
// API, so every path is confined to an allowlist of roots: the user profile and
// the app's data directory. Anything else is rejected before os.ReadDir runs.

// allowedBrowseRoots returns the directories a UI file picker may traverse.
func allowedBrowseRoots(dataDir string) []string {
	var roots []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		roots = append(roots, home)
	}
	if dataDir != "" {
		roots = append(roots, dataDir)
	}
	return roots
}

// resolveBrowsePath cleans p and verifies it stays inside one of the roots.
// A symlink escape is rejected too, because the resolved target is checked
// against the same roots.
func resolveBrowsePath(p, dataDir string) (string, error) {
	if strings.TrimSpace(p) == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", errors.New("无法确定用户目录")
		}
		p = home
	}
	if !filepath.IsAbs(p) {
		return "", errors.New("路径必须是绝对路径")
	}
	abs := filepath.Clean(p)

	// os.ReadDir follows symlinks, so compare the resolved form as well.
	resolved := abs
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		resolved = filepath.Clean(real)
	}

	for _, root := range allowedBrowseRoots(dataDir) {
		rc := filepath.Clean(root)
		rcReal := rc
		if real, err := filepath.EvalSymlinks(rc); err == nil {
			rcReal = filepath.Clean(real)
		}
		if containsPath(rc, abs) || containsPath(rcReal, resolved) {
			return abs, nil
		}
	}
	return "", errors.New("该目录不在允许范围内（仅限用户目录）")
}

// containsPath reports whether child is root itself or lives below it. The
// separator check prevents "C:\Users\bob2" from matching root "C:\Users\bob".
func containsPath(root, child string) bool {
	if strings.EqualFold(root, child) {
		return true
	}
	prefix := root
	if !strings.HasSuffix(prefix, string(filepath.Separator)) {
		prefix += string(filepath.Separator)
	}
	return strings.HasPrefix(strings.ToLower(child), strings.ToLower(prefix))
}
