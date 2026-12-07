// NShell is a portable SSH/Telnet/serial terminal for Windows.
package main

import (
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"nshell/internal/app"
)

//go:embed all:web
var webAssets embed.FS

// Version is stamped at build time with -X main.Version=...
var Version = "1.0"

func main() {
	var (
		dataDirFlag = flag.String("data", "", "数据目录（默认为 exe 同级的 data 目录）")
		noWindow    = flag.Bool("browser", false, "用默认浏览器打开而不是内嵌窗口")
		headless    = flag.Bool("headless", false, "只启动本地服务，不打开任何界面（用于脚本导入）")
		noOpen      = flag.Bool("no-open", false, "只启动服务，不打开任何窗口或浏览器（部署/测试用）")
		portFlag    = flag.Int("port", 18777, "监听端口（固定值让浏览器标签在重启后仍然有效）")
	)
	flag.Parse()

	// Make console output UTF-8 so Chinese log lines aren't mojibake when a
	// terminal captures stdout on a GBK code page.
	prepareConsole()
	log.SetFlags(log.LstdFlags)

	dataDir, err := resolveDataDir(*dataDirFlag)
	if err != nil {
		fatal("无法准备数据目录: %v", err)
	}

	// Single-instance guard: if a healthy instance already serves this data
	// dir, reuse it instead of starting a second one on a different port
	// (which would orphan the browser tab the user already has open).
	if existing := runningInstanceURL(dataDir); existing != "" {
		log.Printf("已有实例在运行: %s", existing)
		if *noOpen || *headless {
			// Nothing to do: the existing instance already serves requests.
			return
		}
		if *noWindow {
			_ = openBrowser(existing)
			return
		}
		if err := runWindow(existing, "NShell"); err != nil {
			_ = openBrowser(existing)
		}
		return
	}

	a, err := app.New(dataDir)
	if err != nil {
		fatal("初始化失败: %v", err)
	}
	a.Version = Version

	sub, err := fs.Sub(webAssets, "web")
	if err != nil {
		fatal("读取内嵌资源失败: %v", err)
	}
	if err := a.StartServer(sub, *portFlag); err != nil {
		fatal("启动本地服务失败: %v", err)
	}

	defer a.Shutdown()

	url := a.URL()
	log.Printf("NShell %s 已启动: %s", Version, url)
	log.Printf("数据目录: %s", dataDir)

	// Always publish the live URL so the user (or a script) can find the
	// running instance. A windowsgui build has no console to print it to.
	// The file is DPAPI-sealed because the URL carries the auth token.
	if werr := app.WriteServerURL(dataDir, url); werr != nil {
		log.Printf("写入 URL 文件失败: %v", werr)
	}
	urlFile := filepath.Join(dataDir, "server-url.txt")

	if *headless || *noOpen {
		log.Printf("服务已启动，界面未打开。地址见 %s", urlFile)
		select {}
	}

	if *noWindow {
		if err := openBrowser(url); err != nil {
			fatal("打开浏览器失败: %v（请手动访问 %s）", err, url)
		}
		select {}
	}

	// Prefer an embedded WebView2 window; fall back to the default browser
	// when the runtime is unavailable.
	if err := runWindow(url, "NShell"); err != nil {
		log.Printf("内嵌窗口不可用（%v），改用浏览器打开", err)
		if err := openBrowser(url); err != nil {
			fatal("打开浏览器失败: %v（请手动访问 %s）", err, url)
		}
	}
}

// resolveDataDir picks the portable data directory.
//
// Order: explicit flag, then <exe dir>/data for portability, then a per-user
// fallback when the exe directory is read-only (e.g. running from Program
// Files).
func resolveDataDir(explicit string) (string, error) {
	if explicit != "" {
		return filepath.Abs(explicit)
	}
	exe, err := os.Executable()
	if err == nil {
		dir := filepath.Join(filepath.Dir(exe), "data")
		if err := os.MkdirAll(dir, 0o755); err == nil {
			// Verify we can actually write there.
			probe := filepath.Join(dir, ".write-test")
			if ferr := os.WriteFile(probe, []byte("ok"), 0o600); ferr == nil {
				os.Remove(probe)
				return dir, nil
			}
		}
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(base, "NShell")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	return dir, nil
}

func openBrowser(url string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

func fatal(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	// Use a message box so a windowsgui build doesn't fail silently.
	showMessageBox("NShell", msg)
	log.Print(msg)
	os.Exit(1)
}

// showMessageBox displays a native error dialog.
func showMessageBox(title, text string) {
	if runtime.GOOS != "windows" {
		return
	}
	user32 := syscall.NewLazyDLL("user32.dll")
	proc := user32.NewProc("MessageBoxW")
	t, _ := syscall.UTF16PtrFromString(text)
	c, _ := syscall.UTF16PtrFromString(title)
	const mbIconError = 0x10
	proc.Call(0, uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)), mbIconError)
}
