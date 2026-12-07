package shellx

import (
	"strings"
	"testing"
	"time"
)

// TestConPTYStartsAndEchoes verifies the pseudo console launches a shell and
// that output reaches us. This exercises the STARTUPINFOEX attribute plumbing,
// which is the fragile part of ConPTY.
func TestConPTYStartsAndEchoes(t *testing.T) {
	shells := Available()
	if len(shells) == 0 {
		t.Skip("没有可用的本地 shell")
	}
	var cmd Shell
	for _, s := range shells {
		if s.ID == "cmd" {
			cmd = s
			break
		}
	}
	if cmd.Exe == "" {
		cmd = shells[0]
	}

	pt, err := Start(cmd.Exe, cmd.Args, 100, 30)
	if err != nil {
		t.Fatalf("Start(%s): %v", cmd.Exe, err)
	}
	defer pt.Close()

	// Ask the shell to print a marker.
	if _, err := pt.Write([]byte("echo NSHELL_CONPTY_OK\r\n")); err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	deadline := time.Now().Add(8 * time.Second)
	var sb strings.Builder
	buf := make([]byte, 4096)
	for time.Now().Before(deadline) {
		n, err := pt.Read(buf)
		if n > 0 {
			sb.Write(buf[:n])
			if strings.Contains(sb.String(), "NSHELL_CONPTY_OK") {
				break
			}
		}
		if err != nil {
			break
		}
	}
	if !strings.Contains(sb.String(), "NSHELL_CONPTY_OK") {
		t.Fatalf("没有看到命令输出，收到: %q", sb.String())
	}
	t.Logf("收到 %d 字节输出", sb.Len())

	// Resize must not error.
	if err := pt.Resize(132, 40); err != nil {
		t.Fatalf("Resize: %v", err)
	}
}
