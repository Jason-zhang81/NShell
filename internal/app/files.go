// Local file resolution for drag-and-drop uploads.
//
// A browser drag event exposes only the file NAME, never the absolute path.
// We therefore resolve a name against the user's home directory and the
// current working directory of the terminal, which covers the common case of
// dragging a file from Explorer onto the window.
package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// fileCandidate is one resolved path option.
type fileCandidate struct {
	Path string `json:"path"`
	Name string `json:"name"`
	Size int64  `json:"size"`
}

// resolveSearchRoots returns directories worth searching for a dropped file.
func resolveSearchRoots() []string {
	var roots []string
	if home, err := os.UserHomeDir(); err == nil {
		roots = append(roots,
			filepath.Join(home, "Desktop"),
			filepath.Join(home, "Downloads"),
			filepath.Join(home, "Documents"),
			home,
		)
	}
	if wd, err := os.Getwd(); err == nil {
		roots = append(roots, wd)
	}
	return roots
}

// findByName looks for files with the given names under the search roots.
// Only the top two levels are scanned so a huge home directory stays fast.
func findByName(names []string) []fileCandidate {
	want := map[string]bool{}
	for _, n := range names {
		want[strings.ToLower(filepath.Base(n))] = true
	}
	var out []fileCandidate
	seen := map[string]bool{}
	for _, root := range resolveSearchRoots() {
		if _, err := os.Stat(root); err != nil {
			continue
		}
		for depth := 0; depth < 2; depth++ {
			walkDepth(root, depth, func(path string, info os.FileInfo) {
				if info.IsDir() {
					return
				}
				if !want[strings.ToLower(info.Name())] {
					return
				}
				if seen[path] {
					return
				}
				seen[path] = true
				out = append(out, fileCandidate{Path: path, Name: info.Name(), Size: info.Size()})
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// walkDepth visits entries at exactly the given depth below root.
func walkDepth(root string, depth int, fn func(string, os.FileInfo)) {
	if depth == 0 {
		entries, err := os.ReadDir(root)
		if err != nil {
			return
		}
		for _, e := range entries {
			info, err := e.Info()
			if err != nil {
				continue
			}
			fn(filepath.Join(root, e.Name()), info)
		}
		return
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		walkDepth(filepath.Join(root, e.Name()), depth-1, fn)
	}
}

// saveUploaded copies a multipart upload into the session staging directory
// and returns the absolute paths. Browsers cannot reveal a dragged file's
// real path, so the only reliable route is to transfer its bytes and stage a
// temporary copy for ZMODEM to send.
func (a *App) saveUploaded(r *http.Request) ([]string, func(), error) {
	if err := r.ParseMultipartForm(64 << 20); err != nil { // 64 MiB in memory, rest on disk
		return nil, nil, fmt.Errorf("解析上传失败: %w", err)
	}
	dir := filepath.Join(a.DataDir, "uploads")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, nil, err
	}

	var paths []string
	cleanup := func() {
		for _, p := range paths {
			_ = os.Remove(p)
		}
	}

	files := r.MultipartForm.File["files"]
	if len(files) == 0 {
		return nil, cleanup, errors.New("没有收到文件")
	}
	for _, fh := range files {
		src, err := fh.Open()
		if err != nil {
			cleanup()
			return nil, cleanup, err
		}
		// Keep only the base name; strip any path separators a client sends.
		name := filepath.Base(fh.Filename)
		if name == "" || name == "." || name == string(filepath.Separator) {
			src.Close()
			cleanup()
			return nil, cleanup, errors.New("文件名无效")
		}
		dstPath := filepath.Join(dir, name)
		dst, err := os.Create(dstPath)
		if err != nil {
			src.Close()
			cleanup()
			return nil, cleanup, err
		}
		_, cpErr := io.Copy(dst, src)
		src.Close()
		if cerr := dst.Close(); cerr != nil && cpErr == nil {
			cpErr = cerr
		}
		if cpErr != nil {
			cleanup()
			return nil, cleanup, fmt.Errorf("写入 %s 失败: %w", name, cpErr)
		}
		paths = append(paths, dstPath)
	}
	return paths, cleanup, nil
}

// registerFileResolveRoutes installs the drag-and-drop helpers.
func (a *App) registerFileResolveRoutes(mux *http.ServeMux) {
	// POST /api/files/resolve {"names": ["a.txt"]} -> candidate absolute paths
	mux.HandleFunc("/api/files/resolve", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fail(w, 405, "方法不允许")
			return
		}
		var body struct {
			Names []string `json:"names"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			fail(w, 400, "参数错误: %v", err)
			return
		}
		if len(body.Names) == 0 {
			fail(w, 400, "缺少文件名")
			return
		}
		candidates := findByName(body.Names)
		writeJSON(w, 200, map[string]any{
			"candidates": candidates,
			"roots":      resolveSearchRoots(),
		})
	})

	// GET /api/files/stat?path=... -> confirm a path is a regular file
	mux.HandleFunc("/api/files/stat", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("path")
		if p == "" {
			fail(w, 400, "缺少 path")
			return
		}
		st, err := os.Stat(p)
		if err != nil {
			fail(w, 404, "文件不存在: %v", err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"path":  p,
			"name":  filepath.Base(p),
			"size":  st.Size(),
			"isDir": st.IsDir(),
		})
	})
}
