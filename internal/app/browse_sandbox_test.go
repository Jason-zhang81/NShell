package app

import (
	"os"
	"path/filepath"
	"testing"
)

// TestResolveBrowsePathAllowsHome confirms normal use keeps working.
func TestResolveBrowsePathAllowsHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	dataDir := t.TempDir()

	got, err := resolveBrowsePath("", dataDir)
	if err != nil {
		t.Fatalf("默认路径应解析到用户目录，实际失败: %v", err)
	}
	if !containsPath(home, got) {
		t.Errorf("默认路径应在用户目录内，实际 %s", got)
	}

	sub := filepath.Join(home, "AppData")
	if _, statErr := os.Stat(sub); statErr == nil {
		if _, err := resolveBrowsePath(sub, dataDir); err != nil {
			t.Errorf("用户目录的子目录应被允许，实际: %v", err)
		}
	}

	if _, err := resolveBrowsePath(dataDir, dataDir); err != nil {
		t.Errorf("应用数据目录应被允许，实际: %v", err)
	}
}

// TestResolveBrowsePathRejectsEscapes covers the ways a caller could reach
// outside the allowlist.
func TestResolveBrowsePathRejectsEscapes(t *testing.T) {
	dataDir := t.TempDir()
	root := filepath.VolumeName(dataDir) + string(filepath.Separator)

	// Build a path that is definitely outside the user profile: the parent of
	// the profile directory (usually C:\Users).
	home, homeErr := os.UserHomeDir()
	var outside string
	if homeErr == nil && home != "" {
		outside = filepath.Dir(filepath.Dir(home)) // C:\Users\<user> -> C:\Users -> C:\
	}
	if outside == "" {
		outside = root
	}

	cases := []struct {
		name string
		path string
	}{
		{"系统根目录", root},
		{"Windows 目录", filepath.Join(root, "Windows")},
		{"相对路径", "relative/path"},
		{"仅文件名", "secrets.txt"},
		{"用户目录之外的上级", outside},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if _, err := resolveBrowsePath(c.path, dataDir); err == nil {
				t.Errorf("%q 应被拒绝，实际放行", c.path)
			}
		})
	}
}

// TestContainsPathPrefixTrap makes sure a sibling directory sharing a name
// prefix is not treated as a child.
func TestContainsPathPrefixTrap(t *testing.T) {
	root := `C:\Users\bob`
	if containsPath(root, `C:\Users\bob2\file.txt`) {
		t.Error("前缀相同的兄弟目录不应被认为是子目录")
	}
	if !containsPath(root, `C:\Users\bob\file.txt`) {
		t.Error("真正的子目录应被识别")
	}
	if !containsPath(root, root) {
		t.Error("根目录自身应被识别")
	}
	// Case-insensitive on Windows paths.
	if !containsPath(`C:\Users\Bob`, `c:\users\bob\x`) {
		t.Error("Windows 路径应忽略大小写")
	}
}
