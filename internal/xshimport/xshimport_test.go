package xshimport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// realSessionsDir returns every Xshell session root present on this machine.
func realSessionsDirs(t *testing.T) []string {
	t.Helper()
	dirs := DefaultSessionsDirs()
	if len(dirs) == 0 {
		t.Skip("本机未安装 Xshell 或找不到 Sessions 目录")
	}
	return dirs
}

func TestImportRealSessions(t *testing.T) {
	dirs := realSessionsDirs(t)
	totalSessions, totalSkipped := 0, 0
	for _, root := range dirs {
		root := root
		t.Run(filepath.Base(filepath.Dir(root)), func(t *testing.T) {
			res, err := ImportDir(root)
			if err != nil {
				t.Fatalf("ImportDir(%s): %v", root, err)
			}
			if len(res.Sessions) == 0 {
				t.Fatalf("未解析出任何会话: %s", root)
			}
			t.Logf("解析成功 %d 个会话，跳过 %d 个，错误 %d 个 (%s)",
				len(res.Sessions), len(res.Skipped), len(res.Errors), root)

			ssh, telnet, serial := 0, 0, 0
			groups := map[string]bool{}
			noHost := 0
			for _, p := range res.Sessions {
				s := p.Session
				if s.Host == "" && s.Protocol != "serial" && s.Protocol != "local" {
					noHost++
				}
				switch s.Protocol {
				case "ssh":
					ssh++
				case "telnet":
					telnet++
				case "serial":
					serial++
				}
				groups[s.Group] = true
				if s.Protocol == "ssh" && s.Port == 0 {
					t.Errorf("%s: SSH 会话端口为 0", p.Path)
				}
				if s.Protocol == "ssh" && s.Host == "" {
					t.Logf("无主机名: %s", p.Path)
				}
			}
			t.Logf("SSH=%d Telnet=%d Serial=%d 分组数=%d 无主机名=%d", ssh, telnet, serial, len(groups), noHost)

			for _, sk := range res.Skipped {
				base := strings.ToLower(filepath.Base(sk.Path))
				if !strings.HasSuffix(base, ".xsh") {
					continue
				}
				// Non-terminal protocols (SFTP/FTP/RLOGIN) are intentionally
				// out of scope and must be reported, not imported.
				if strings.Contains(sk.Reason, "不支持或非终端协议") {
					t.Logf("按设计跳过非终端协议: %s (%s)", sk.Path, sk.Reason)
					continue
				}
				// Templates and host-less stubs are not real connections.
				if strings.Contains(sk.Reason, "默认模板") || strings.Contains(sk.Reason, "没有主机地址") {
					t.Logf("按设计跳过空会话: %s (%s)", sk.Path, sk.Reason)
					continue
				}
				t.Errorf("疑似会话被跳过: %s (%s)", sk.Path, sk.Reason)
			}

			totalSessions += len(res.Sessions)
			totalSkipped += len(res.Skipped)

			// Every .xsh on disk must be either imported or explicitly
			// reported as skipped — nothing may be silently dropped.
			onDisk := 0
			_ = filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
				if err == nil && !e.IsDir() && strings.EqualFold(filepath.Ext(p), ".xsh") {
					onDisk++
				}
				return nil
			})
			xshSkipped := 0
			for _, sk := range res.Skipped {
				if strings.EqualFold(filepath.Ext(sk.Path), ".xsh") {
					xshSkipped++
				}
			}
			if onDisk != len(res.Sessions)+xshSkipped {
				t.Errorf("磁盘上有 %d 个 .xsh，但导入 %d + 跳过 %d = %d 个，有文件被静默丢弃",
					onDisk, len(res.Sessions), xshSkipped, len(res.Sessions)+xshSkipped)
			}
		})
	}
	t.Logf("合计: %d 个会话, %d 个跳过, %d 个目录", totalSessions, totalSkipped, len(dirs))
}

func TestParseSampleDefaults(t *testing.T) {
	dirs := realSessionsDirs(t)
	var sample string
	for _, root := range dirs {
		_ = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || sample != "" {
				return nil
			}
			if strings.HasSuffix(strings.ToLower(path), ".xsh") {
				sample = path
			}
			return nil
		})
		if sample != "" {
			break
		}
	}
	if sample == "" {
		t.Skip("没有 .xsh 样本")
	}
	p, err := ParseFile(sample, "测试/子组")
	if err != nil {
		t.Fatalf("ParseFile(%s): %v", sample, err)
	}
	if p.Session.Host == "" {
		t.Errorf("%s: Host 为空", sample)
	}
	if p.Session.Protocol != "ssh" {
		t.Errorf("%s: 期望 ssh，得到 %s", sample, p.Session.Protocol)
	}
	if p.Session.Group != "测试/子组" {
		t.Errorf("分组未保留: %q", p.Session.Group)
	}
}

func TestDecodeEncodings(t *testing.T) {
	plain := "[CONNECTION]\r\nHost=1.2.3.4\r\nPort=22\r\n"
	cases := []struct {
		name string
		raw  []byte
	}{
		{"ascii", []byte(plain)},
		{"utf8-bom", append([]byte{0xEF, 0xBB, 0xBF}, []byte(plain)...)},
		{"utf16le-bom", encodeUTF16LE(plain, true)},
		{"utf16le-nobom", encodeUTF16LE(plain, false)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := decodeFile(c.raw)
			if got != plain {
				t.Fatalf("解码结果不符:\n want %q\n  got %q", plain, got)
			}
			doc := parseINI(got)
			if doc.get("CONNECTION", "Host") != "1.2.3.4" {
				t.Errorf("Host 解析错误: %q", doc.get("CONNECTION", "Host"))
			}
		})
	}
}

func encodeUTF16LE(s string, bom bool) []byte {
	var out []byte
	if bom {
		out = append(out, 0xFF, 0xFE)
	}
	for _, r := range s {
		out = append(out, byte(r), byte(r>>8))
	}
	return out
}

func TestParseINICaseInsensitive(t *testing.T) {
	doc := parseINI("[CONNECTION]\nhost=example.com\nPORT=2222\n")
	if doc.get("CONNECTION", "HOST") != "example.com" {
		t.Errorf("键名应大小写不敏感")
	}
	if doc.get("CONNECTION", "Port") != "2222" {
		t.Errorf("Port 解析错误")
	}
}
