// Package keys generates and imports SSH key pairs and manages known_hosts.
package keys

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/ssh"
)

// Info describes an existing key file.
type Info struct {
	Path        string `json:"path"`
	Name        string `json:"name"`
	Type        string `json:"type"`
	Fingerprint string `json:"fingerprint"`
	HasPass     bool   `json:"hasPassphrase"`
	PublicLine  string `json:"publicLine"`
	Comment     string `json:"comment"`
}

// GenerateOptions configures key generation.
type GenerateOptions struct {
	Dir         string
	Name        string
	Type        string // ed25519 | rsa
	Bits        int    // RSA only
	Passphrase  string
	Comment     string
}

// Generate creates a new key pair and writes the private key plus .pub file.
func Generate(opt GenerateOptions) (*Info, error) {
	if opt.Name == "" {
		opt.Name = "id_nshell"
	}
	if opt.Type == "" {
		opt.Type = "ed25519"
	}
	if err := os.MkdirAll(opt.Dir, 0o700); err != nil {
		return nil, err
	}
	privPath := filepath.Join(opt.Dir, opt.Name)
	pubPath := privPath + ".pub"
	if _, err := os.Stat(privPath); err == nil {
		return nil, fmt.Errorf("密钥文件已存在: %s", privPath)
	}

	var signer ssh.Signer
	var privPEM []byte
	var err error
	var privKey any // crypto.PrivateKey, for OpenSSH marshaling

	switch opt.Type {
	case "rsa":
		bits := opt.Bits
		if bits < 2048 {
			bits = 3072
		}
		var rk *rsa.PrivateKey
		rk, err = rsa.GenerateKey(rand.Reader, bits)
		if err != nil {
			return nil, err
		}
		privKey = rk
		signer, err = ssh.NewSignerFromKey(rk)
		if err != nil {
			return nil, err
		}
	default: // ed25519
		_, priv, gerr := ed25519.GenerateKey(rand.Reader)
		if gerr != nil {
			return nil, gerr
		}
		privKey = priv
		signer, err = ssh.NewSignerFromKey(priv)
		if err != nil {
			return nil, err
		}
	}
	if err != nil {
		return nil, err
	}

	// Let x/crypto produce a correct OpenSSH container; hand-rolling the
	// openssh-key-v1 layout is easy to get subtly wrong.
	comment := opt.Comment
	if comment == "" {
		comment = "nshell"
	}
	var block *pem.Block
	if opt.Passphrase != "" {
		block, err = ssh.MarshalPrivateKeyWithPassphrase(privKey, comment, []byte(opt.Passphrase))
	} else {
		block, err = ssh.MarshalPrivateKey(privKey, comment)
	}
	if err != nil {
		return nil, fmt.Errorf("序列化私钥失败: %w", err)
	}
	privPEM = pem.EncodeToMemory(block)

	if err := os.WriteFile(privPath, privPEM, 0o600); err != nil {
		return nil, err
	}

	pub := ssh.MarshalAuthorizedKey(signer.PublicKey())
	pubLine := strings.TrimSpace(string(pub)) + " " + comment + "\n"
	if err := os.WriteFile(pubPath, []byte(pubLine), 0o644); err != nil {
		return nil, err
	}

	return &Info{
		Path:        privPath,
		Name:        opt.Name,
		Type:        signer.PublicKey().Type(),
		Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()),
		HasPass:     opt.Passphrase != "",
		PublicLine:  strings.TrimSpace(pubLine),
		Comment:     comment,
	}, nil
}

// Inspect reads a private key and reports its metadata.
func Inspect(path string) (*Info, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey(raw)
	hasPass := false
	if err != nil {
		if _, ok := err.(*ssh.PassphraseMissingError); ok {
			hasPass = true
			// Derive the public key from the .pub sidecar when present.
			pubRaw, perr := os.ReadFile(path + ".pub")
			if perr == nil {
				if pk, _, _, _, perr := ssh.ParseAuthorizedKey(pubRaw); perr == nil {
					return &Info{
						Path:        path,
						Name:        filepath.Base(path),
						Type:        pk.Type(),
						Fingerprint: ssh.FingerprintSHA256(pk),
						HasPass:     true,
						PublicLine:  strings.TrimSpace(string(pubRaw)),
					}, nil
				}
			}
			return &Info{Path: path, Name: filepath.Base(path), HasPass: true}, nil
		}
		return nil, err
	}
	return &Info{
		Path:        path,
		Name:        filepath.Base(path),
		Type:        signer.PublicKey().Type(),
		Fingerprint: ssh.FingerprintSHA256(signer.PublicKey()),
		HasPass:     hasPass,
		PublicLine:  strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey()))),
	}, nil
}

// ListDir returns metadata for key-looking files in a directory.
// ListDir returns metadata for SSH private keys in a directory.
//
// Rather than guessing from file names (which breaks for user-chosen names
// like "prod-key"), we look at the content: any file that parses as an SSH
// private key — or carries the PEM/OPENSSH header — is listed.
func ListDir(dir string) []Info {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []Info
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".pub") || lower == "known_hosts" ||
			lower == "known_hosts.old" || lower == "config" || lower == "authorized_keys" {
			continue
		}
		full := filepath.Join(dir, name)

		info, err := Inspect(full)
		if err == nil {
			out = append(out, *info)
			continue
		}
		// Not parsed: only report it when it looks like a key container, so
		// unrelated files don't clutter the list.
		if looksLikePrivateKey(full) {
			out = append(out, Info{Path: full, Name: name})
		}
	}
	return out
}

// looksLikePrivateKey peeks at the first bytes for a key header. Encrypted
// Xshell .pri files and PPK files also qualify so the user can see them and
// learn they need conversion.
func looksLikePrivateKey(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 64)
	n, _ := f.Read(buf)
	head := strings.ToUpper(string(buf[:n]))
	switch {
	case strings.Contains(head, "PRIVATE KEY-----"),
		strings.Contains(head, "BEGIN SSH2 ENCRYPTED PRIVATE KEY"),
		strings.Contains(head, "PUTTY-USER-KEY"),
		strings.Contains(head, "BEGIN NETSARANG PRIVATE KEY"):
		return true
	}
	return false
}

// DefaultDir is ~/.ssh.
func DefaultDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".ssh"
	}
	return filepath.Join(home, ".ssh")
}
