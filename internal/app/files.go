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
	"mime/multipart"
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

// Upload limits. A single request may carry at most maxUploadFiles files and
// maxUploadBytes in total; the disk must also keep a safety margin of free
// space so a huge upload cannot fill the volume.
const (
	maxUploadFiles = 64
	maxUploadBytes = 2 << 30 // 2 GiB
	// diskReserveBytes is the free space we refuse to consume.
	diskReserveBytes = 512 << 20 // 512 MiB
)

// errUploadTooLarge is returned when a request exceeds the limits above.
var errUploadTooLarge = errors.New("上传超过大小限制")

// saveUploaded copies a multipart upload into the session staging directory
// and returns the absolute paths. Browsers cannot reveal a dragged file's
// real path, so the only reliable route is to transfer its bytes and stage a
// temporary copy for ZMODEM to send.
func (a *App) saveUploaded(w http.ResponseWriter, r *http.Request) ([]string, func(), error) {
	// Cap what we accept before parsing: the multipart reader keeps this much
	// in memory and spills the rest to a temp file, so an unbounded body could
	// exhaust the disk during parsing alone.
	r.Body = http.MaxBytesReader(w, r.Body, maxUploadBytes+maxMultipartOverhead)
	if err := r.ParseMultipartForm(8 << 20); err != nil { // 8 MiB in memory, rest on disk
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, nil, errUploadTooLarge
		}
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
	if len(files) > maxUploadFiles {
		return nil, cleanup, fmt.Errorf("%w：一次最多 %d 个文件", errUploadTooLarge, maxUploadFiles)
	}

	if err := ensureDiskSpace(dir, maxUploadBytesTotal(files)+diskReserveBytes); err != nil {
		return nil, cleanup, err
	}

	for _, fh := range files {
		if fh.Size > maxUploadBytes {
			cleanup()
			return nil, cleanup, fmt.Errorf("%w：单个文件最大 %d GiB", errUploadTooLarge, maxUploadBytes>>30)
		}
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
		// Limit the copy as well: multipart headers can lie about Size.
		n, cpErr := io.Copy(dst, io.LimitReader(src, maxUploadBytes+1))
		src.Close()
		if cerr := dst.Close(); cerr != nil && cpErr == nil {
			cpErr = cerr
		}
		if cpErr != nil {
			cleanup()
			return nil, cleanup, fmt.Errorf("写入 %s 失败: %w", name, cpErr)
		}
		if n > maxUploadBytes {
			cleanup()
			return nil, cleanup, fmt.Errorf("%w：单个文件最大 %d GiB", errUploadTooLarge, maxUploadBytes>>30)
		}
		paths = append(paths, dstPath)
	}
	return paths, cleanup, nil
}

// maxMultipartOverhead is the slack allowed on top of the payload for MIME
// boundaries and part headers.
const maxMultipartOverhead = 1 << 20

// maxUploadBytesTotal sums the declared sizes of the parts.
func maxUploadBytesTotal(files []*multipart.FileHeader) int64 {
	var total int64
	for _, fh := range files {
		total += fh.Size
	}
	return total
}

// ensureDiskSpace fails when the volume holding dir has less than need free.
// It is a best-effort guard: the check races with other writers, but it stops
// the obvious "drag a 500 GB file onto the window" case.
func ensureDiskSpace(dir string, need int64) error {
	free, err := freeDiskSpace(dir)
	if err != nil {
		return nil // platform without the helper: skip the check
	}
	if free < uint64(need) {
		return fmt.Errorf("%w：磁盘剩余空间不足（需要 %d MiB，可用 %d MiB）",
			errUploadTooLarge, need>>20, free>>20)
	}
	return nil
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
