package main

import (
	_ "embed"
	"errors"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/jchv/go-webview2"
)

// runWindow opens a native window hosting the local UI via WebView2.
func runWindow(url, title string) (err error) {
	if runtime.GOOS != "windows" {
		return errors.New("内嵌窗口仅在 Windows 上可用")
	}
	// A panic inside the WebView2 binding must not kill the app when a
	// fallback to the browser is available.
	defer func() {
		if r := recover(); r != nil {
			err = errors.New("WebView2 运行时不可用")
		}
	}()

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     false,
		AutoFocus: true,
		WindowOptions: webview2.WindowOptions{
			Title:  title,
			Width:  1280,
			Height: 800,
			IconId: 0,
			Center: true,
		},
	})
	if w == nil {
		return errors.New("WebView2 运行时不可用")
	}
	defer w.Destroy()

	w.SetSize(1280, 800, webview2.HintNone)

	// Apply the embedded icon once the native window exists. webview2 exposes
	// the HWND, and setting WM_SETICON covers both title bar and taskbar.
	if hwnd := uintptr(w.Window()); hwnd != 0 {
		setWindowIcon(hwnd)
	}

	w.Navigate(url)
	w.Run()
	return nil
}

var _ = syscall.NewLazyDLL
var _ = unsafe.Pointer(nil)
