package app

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/pkg/sftp"

	"nshell/internal/term"
)

// uploadViaSFTP copies local files to the remote host over the tab's existing
// authenticated SSH connection. Unlike ZMODEM it needs no `rz` on the server and
// unlike scp it works with password authentication, because it rides the
// connection that is already up.
//
// remoteDir is resolved relative to the server; an empty value means the
// remote home directory.
func (a *App) uploadViaSFTP(tab *Tab, paths []string, remoteDir string) error {
	tab.mu.Lock()
	sc := tab.sshClient
	tab.mu.Unlock()
	if sc == nil {
		return fmt.Errorf("SSH 连接尚未建立")
	}
	conn := sc.Conn()
	if conn == nil {
		return fmt.Errorf("SSH 连接已失效")
	}

	client, err := sftp.NewClient(conn)
	if err != nil {
		return fmt.Errorf("打开 SFTP 会话失败: %w", err)
	}
	defer client.Close()

	dir := remoteDir
	if dir == "" || dir == "." {
		if wd, werr := client.Getwd(); werr == nil {
			dir = wd
		} else {
			dir = "."
		}
	}
	dir = strings.ReplaceAll(dir, "\\", "/")

	for _, local := range paths {
		name := filepath.Base(local)
		remote := path.Join(dir, name)

		if tab.bridge != nil {
			tab.bridge.SendToClient(term.Message{
				Type: term.FrameInfo,
				Msg:  fmt.Sprintf("SFTP 上传 %s → %s", name, remote),
			})
		}

		src, oerr := os.Open(local)
		if oerr != nil {
			return fmt.Errorf("打开 %s 失败: %w", name, oerr)
		}
		dst, cerr := client.Create(remote)
		if cerr != nil {
			src.Close()
			return fmt.Errorf("创建远端文件 %s 失败: %w", remote, cerr)
		}
		n, cpErr := dst.ReadFrom(src)
		src.Close()
		dst.Close()
		if cpErr != nil {
			return fmt.Errorf("传输 %s 失败: %w", name, cpErr)
		}

		if tab.bridge != nil {
			tab.bridge.SendToClient(term.Message{
				Type: term.FrameInfo,
				Msg:  fmt.Sprintf("已上传 %s (%d 字节)", name, n),
			})
		}
	}
	return nil
}
