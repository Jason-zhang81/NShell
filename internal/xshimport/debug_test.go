package xshimport

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDebugPaths(t *testing.T) {
	home, _ := os.UserHomeDir()
	t.Logf("UserHomeDir=%q", home)
	t.Logf("OneDrive=%q", os.Getenv("OneDrive"))
	for i, d := range DefaultSessionsDirs() {
		n := 0
		_ = filepath.WalkDir(d, func(p string, e os.DirEntry, err error) error {
			if err == nil && !e.IsDir() && filepath.Ext(p) == ".xsh" {
				n++
			}
			return nil
		})
		t.Logf("dirs[%d]=%q xsh=%d", i, d, n)
	}
}
