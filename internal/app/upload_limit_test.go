package app

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// newUploadRequest builds a multipart request carrying n small files.
func newUploadRequest(t *testing.T, n int, size int) *http.Request {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for i := 0; i < n; i++ {
		fw, err := w.CreateFormFile("files", "f"+string(rune('a'+i%26))+".txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(bytes.Repeat([]byte("x"), size)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/upload/files", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())
	return req
}

// TestUploadRejectsTooManyFiles proves the per-request file-count cap.
func TestUploadRejectsTooManyFiles(t *testing.T) {
	a := &App{DataDir: t.TempDir()}
	req := newUploadRequest(t, maxUploadFiles+1, 1)
	rec := httptest.NewRecorder()

	paths, cleanup, err := a.saveUploaded(rec, req)
	if cleanup != nil {
		defer cleanup()
	}
	if err == nil {
		t.Fatalf("超过 %d 个文件应被拒绝，实际放行 %d 个", maxUploadFiles, len(paths))
	}
	if !isTooLarge(err) {
		t.Errorf("应返回 errUploadTooLarge，实际: %v", err)
	}
}

// TestUploadAcceptsUpToTheCap makes sure the limit does not reject normal use.
func TestUploadAcceptsUpToTheCap(t *testing.T) {
	a := &App{DataDir: t.TempDir()}
	req := newUploadRequest(t, maxUploadFiles, 16)
	rec := httptest.NewRecorder()

	paths, cleanup, err := a.saveUploaded(rec, req)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		t.Fatalf("%d 个文件应被接受，实际失败: %v", maxUploadFiles, err)
	}
	if len(paths) != maxUploadFiles {
		t.Errorf("应暂存 %d 个文件，实际 %d", maxUploadFiles, len(paths))
	}
	for _, p := range paths {
		if _, statErr := os.Stat(p); statErr != nil {
			t.Errorf("暂存文件不存在: %s", p)
		}
	}
}

// TestUploadRejectsPathEscape proves the filename is reduced to its base name,
// so a client cannot write outside the staging directory.
func TestUploadRejectsPathEscape(t *testing.T) {
	a := &App{DataDir: t.TempDir()}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	fw, err := w.CreateFormFile("files", "../../escape.txt")
	if err != nil {
		t.Fatal(err)
	}
	fw.Write([]byte("payload"))
	w.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/upload/files", &body)
	req.Header.Set("Content-Type", w.FormDataContentType())

	paths, cleanup, err := a.saveUploaded(httptest.NewRecorder(), req)
	if cleanup != nil {
		defer cleanup()
	}
	if err != nil {
		t.Fatalf("上传失败: %v", err)
	}
	if len(paths) != 1 {
		t.Fatalf("应暂存 1 个文件，实际 %d", len(paths))
	}
	wantDir := a.DataDir
	if !containsPath(wantDir, paths[0]) {
		t.Errorf("文件落到了暂存目录之外: %s", paths[0])
	}
	if filepath.Base(paths[0]) != "escape.txt" {
		t.Errorf("文件名应被截断为 escape.txt，实际 %s", filepath.Base(paths[0]))
	}
}

// isTooLarge reports whether err wraps errUploadTooLarge.
func isTooLarge(err error) bool {
	for err != nil {
		if err == errUploadTooLarge {
			return true
		}
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}
