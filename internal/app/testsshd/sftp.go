package main

import (
	"io"
	"log"
	"os"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// sftpRoot is the directory exposed by the test server's SFTP subsystem.
var sftpRoot = ""

// serveSFTPRW handles "subsystem sftp" requests, giving the client read/write
// access to sftpRoot. This lets the drag-and-drop upload be verified end to end
// without needing a real Linux host with openssh-sftp-server.
func serveSFTPRW(ch ssh.Channel, req *ssh.Request) {
	req.Reply(true, nil)

	root := sftpRoot
	if root == "" {
		root = os.TempDir()
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		log.Printf("sftp root: %v", err)
		ch.Close()
		return
	}

	server, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(root))
	if err != nil {
		log.Printf("sftp server: %v", err)
		ch.Close()
		return
	}
	defer server.Close()
	if err := server.Serve(); err != nil && err != io.EOF {
		log.Printf("sftp serve: %v", err)
	}
}
