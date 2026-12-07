package sshx

import (
	"errors"
	"os"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

// agentSocket returns the Windows OpenSSH agent named pipe, honouring an
// explicit override.
func agentSocket(override string) string {
	if override != "" {
		return override
	}
	if v := os.Getenv("SSH_AUTH_SOCK"); v != "" {
		return v
	}
	// Windows OpenSSH agent default pipe.
	return `\\.\pipe\openssh-ssh-agent`
}

// agentAuth connects to the Windows OpenSSH agent named pipe.
func agentAuth(socket string) (ssh.AuthMethod, error) {
	conn, err := dialNamedPipe(socket)
	if err != nil {
		return nil, err
	}
	ag := agent.NewClient(conn)
	signers, err := ag.Signers()
	if err != nil {
		conn.Close()
		return nil, err
	}
	if len(signers) == 0 {
		conn.Close()
		return nil, errors.New("SSH Agent 中没有可用密钥")
	}
	return ssh.PublicKeys(signers...), nil
}
