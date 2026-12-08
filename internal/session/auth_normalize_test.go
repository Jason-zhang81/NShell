package session

import "testing"

// TestNormalizeDropsKeyMaterialForPasswordAuth guards the fix for a real bug:
// an imported .xsh keeps its KeyPath, and switching the session to password
// auth left that path in place. The SSH layer then tried to parse the key and
// failed with "解析私钥失败 ... no key found" instead of using the password.
func TestNormalizeDropsKeyMaterialForPasswordAuth(t *testing.T) {
	cases := []struct {
		name         string
		authType     string
		keyPath      string
		wantKeyPath  string
		wantAuthType string
	}{
		{
			name:         "密码认证时清空私钥路径",
			authType:     AuthPassword,
			keyPath:      `C:\NetSarang\SECSH\UserKeys\ksyun-non-core.pri`,
			wantKeyPath:  "",
			wantAuthType: AuthPassword,
		},
		{
			name:         "agent 认证时也清空",
			authType:     AuthAgent,
			keyPath:      `~/.ssh/id_rsa`,
			wantKeyPath:  "",
			wantAuthType: AuthAgent,
		},
		{
			name:         "key 认证保留私钥路径",
			authType:     AuthKey,
			keyPath:      `~/.ssh/id_ed25519`,
			wantKeyPath:  `~/.ssh/id_ed25519`,
			wantAuthType: AuthKey,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := Session{AuthType: c.authType, KeyPath: c.keyPath, Protocol: ProtoSSH}
			s.Normalize()
			if s.KeyPath != c.wantKeyPath {
				t.Errorf("keyPath = %q，期望 %q", s.KeyPath, c.wantKeyPath)
			}
			if s.AuthType != c.wantAuthType {
				t.Errorf("authType = %q，期望 %q", s.AuthType, c.wantAuthType)
			}
		})
	}
}

// TestNormalizeClearsPassphraseForPasswordAuth makes sure a key passphrase does
// not linger after switching away from key auth.
func TestNormalizeClearsPassphraseForPasswordAuth(t *testing.T) {
	s := Session{
		Protocol:   ProtoSSH,
		AuthType:   AuthPassword,
		KeyPath:    `C:\some\key.pri`,
		Passphrase: "dpapi:whatever",
	}
	s.Normalize()
	if s.KeyPath != "" || s.Passphrase != "" {
		t.Errorf("切换到密码后应清空私钥与口令，实际 keyPath=%q passphrase=%q", s.KeyPath, s.Passphrase)
	}
}
