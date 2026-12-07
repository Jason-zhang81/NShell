package zmodem

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestUploadAgainstRealReceiver starts an external ZMODEM receiver binary,
// connects to it over TCP, and pushes a file through zmodem.Send.
//
// This is the closest we can get to a real `rz` on this machine: the receiver
// is a separate process speaking the same wire protocol, so any framing, CRC or
// escaping mistake would make it fail.
func TestUploadAgainstRealReceiver(t *testing.T) {
	recvBin := os.Getenv("ZMODEM_RECV_BIN")
	if recvBin == "" {
		t.Skip("设置 ZMODEM_RECV_BIN 指向接收端可执行文件后运行")
	}

	srcDir := t.TempDir()
	dstDir := t.TempDir()

	// Content that exercises escaping: ZDLE, control bytes, high bytes, UTF-8.
	content := bytes.Repeat([]byte("0123456789abcdef"), 400) // 6400 bytes
	content = append(content, 0x18, 0x0D, 0x11, 0x13, 0x7F, 0xFF, 0x00)
	content = append(content, []byte("中文测试内容\n")...)

	name := "upload_probe.txt"
	srcPath := filepath.Join(srcDir, name)
	if err := os.WriteFile(srcPath, content, 0o644); err != nil {
		t.Fatal(err)
	}

	// Pick a free port for the receiver.
	tmpLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := tmpLn.Addr().String()
	tmpLn.Close()

	cmd := exec.Command(recvBin, "-addr", addr, "-out", dstDir)
	var outBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &outBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("启动接收端失败: %v", err)
	}
	defer func() { _ = cmd.Process.Kill() }()

	// Wait for the receiver to listen.
	var conn net.Conn
	for i := 0; i < 50; i++ {
		time.Sleep(100 * time.Millisecond)
		conn, err = net.DialTimeout("tcp", addr, 500*time.Millisecond)
		if err == nil {
			break
		}
	}
	if conn == nil {
		t.Fatalf("无法连接接收端 %s", addr)
	}
	defer conn.Close()

	// Send the file. zmodem.Send writes to conn and reads replies from conn.
	done := make(chan error, 1)
	go func() {
		done <- Send(conn, conn, []string{srcPath}, nil)
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("发送失败: %v\n接收端输出:\n%s", err, outBuf.String())
		}
	case <-time.After(40 * time.Second):
		t.Fatalf("发送超时\n接收端输出:\n%s", outBuf.String())
	}

	// Give the receiver a moment to flush the file.
	time.Sleep(500 * time.Millisecond)

	recvPath := filepath.Join(dstDir, name)
	got, err := os.ReadFile(recvPath)
	if err != nil {
		t.Fatalf("接收端没有写出文件: %v\n接收端输出:\n%s", err, outBuf.String())
	}
	if !bytes.Equal(got, content) {
		t.Fatalf("内容不一致: 发送 %d 字节, 收到 %d 字节", len(content), len(got))
	}
	t.Logf("成功传输 %d 字节，接收端输出:\n%s", len(content), outBuf.String())

	_ = io.EOF
	_ = fmt.Sprint
}
