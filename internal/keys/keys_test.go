package keys

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestGenerateEd25519(t *testing.T) {
	dir := t.TempDir()
	info, err := Generate(GenerateOptions{Dir: dir, Name: "id_test", Type: "ed25519"})
	if err != nil {
		t.Fatal(err)
	}
	if info.Type != "ssh-ed25519" {
		t.Errorf("类型不对: %s", info.Type)
	}
	if !strings.HasPrefix(info.Fingerprint, "SHA256:") {
		t.Errorf("指纹格式不对: %s", info.Fingerprint)
	}

	// The generated private key must parse as an OpenSSH key.
	raw, err := os.ReadFile(info.Path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "BEGIN OPENSSH PRIVATE KEY") {
		t.Errorf("不是 OpenSSH 格式:\n%s", raw)
	}
	signer, err := ssh.ParsePrivateKey(raw)
	if err != nil {
		t.Fatalf("解析私钥失败: %v", err)
	}
	if ssh.FingerprintSHA256(signer.PublicKey()) != info.Fingerprint {
		t.Errorf("指纹不一致")
	}

	// The .pub sidecar must exist and match.
	pub, err := os.ReadFile(info.Path + ".pub")
	if err != nil {
		t.Fatal(err)
	}
	pk, _, _, _, err := ssh.ParseAuthorizedKey(pub)
	if err != nil {
		t.Fatalf("解析公钥失败: %v", err)
	}
	if ssh.FingerprintSHA256(pk) != info.Fingerprint {
		t.Errorf("公钥指纹与私钥不一致")
	}
}

func TestGenerateRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(GenerateOptions{Dir: dir, Name: "k1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(GenerateOptions{Dir: dir, Name: "k1"}); err == nil {
		t.Fatal("同名密钥应拒绝覆盖")
	}
}

func TestGenerateEncryptedEd25519(t *testing.T) {
	dir := t.TempDir()
	info, err := Generate(GenerateOptions{Dir: dir, Name: "enc", Type: "ed25519", Passphrase: "secret123"})
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasPass {
		t.Error("应标记为有口令")
	}
	raw, _ := os.ReadFile(info.Path)
	if _, err := ssh.ParsePrivateKey(raw); err == nil {
		t.Error("加密私钥不应能直接解析")
	} else if _, ok := err.(*ssh.PassphraseMissingError); !ok {
		t.Logf("解析返回的错误类型: %T %v", err, err)
	}
	// With the passphrase it must parse.
	if _, err := ssh.ParsePrivateKeyWithPassphrase(raw, []byte("secret123")); err != nil {
		t.Errorf("用正确口令解析失败: %v", err)
	}
}

func TestListDir(t *testing.T) {
	dir := t.TempDir()
	if _, err := Generate(GenerateOptions{Dir: dir, Name: "id_a"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Generate(GenerateOptions{Dir: dir, Name: "id_b", Type: "rsa", Bits: 2048}); err != nil {
		t.Fatal(err)
	}
	// A non-key file must be ignored.
	_ = os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o644)

	list := ListDir(dir)
	if len(list) != 2 {
		t.Fatalf("应列出 2 个密钥，实际 %d: %+v", len(list), list)
	}
}
