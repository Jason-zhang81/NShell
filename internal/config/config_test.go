package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDefaultsAreUsable(t *testing.T) {
	d := Defaults()
	if d.FontSize < 9 || d.FontSize > 32 {
		t.Errorf("字号超出合理范围: %d", d.FontSize)
	}
	if d.Scrollback < 500 {
		t.Errorf("回滚行数过小: %d", d.Scrollback)
	}
	if len(d.HighlightRules) == 0 {
		t.Error("应有默认高亮规则")
	}
	if len(d.QuickCommands) == 0 {
		t.Error("应有默认快速命令")
	}
	// Every default rule must have a usable regex.
	for _, r := range d.HighlightRules {
		if r.Pattern == "" {
			t.Errorf("规则 %q 没有正则", r.Name)
		}
	}
}

func TestManagerPersists(t *testing.T) {
	dir := t.TempDir()
	m, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Get()
	s.FontSize = 18
	s.ColorScheme = "dracula"
	s.CopyOnSelect = false
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}

	m2, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := m2.Get()
	if got.FontSize != 18 || got.ColorScheme != "dracula" || got.CopyOnSelect {
		t.Fatalf("设置未正确持久化: %+v", got)
	}
}

func TestSaveClampsInvalidValues(t *testing.T) {
	m, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := m.Get()
	s.FontSize = 999
	s.Scrollback = 1
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}
	got := m.Get()
	if got.FontSize == 999 {
		t.Error("超大字号应被夹紧")
	}
	if got.Scrollback == 1 {
		t.Error("过小回滚行数应被夹紧")
	}
}

// TestQuickCommandShortcutsPersist verifies shortcut bindings survive a
// save/reload cycle, which is what the Ctrl+F1..F12 feature depends on.
func TestQuickCommandShortcutsPersist(t *testing.T) {
	dir := t.TempDir()
	m, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := m.Get()
	s.QuickCommands = []QuickCommand{
		{ID: "a", Name: "su", Command: "su -", Shortcut: "F1"},
		{ID: "b", Name: "logs", Command: "tail -f /var/log/syslog", Shortcut: "F2"},
		{ID: "c", Name: "no-key", Command: "uptime"},
	}
	if err := m.Save(s); err != nil {
		t.Fatal(err)
	}

	m2, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := m2.Get().QuickCommands
	if len(got) != 3 {
		t.Fatalf("应有 3 条命令，实际 %d", len(got))
	}
	if got[0].Shortcut != "F1" || got[0].Command != "su -" {
		t.Errorf("第一条规定不符: %+v", got[0])
	}
	if got[1].Shortcut != "F2" {
		t.Errorf("第二条规定不符: %+v", got[1])
	}
	if got[2].Shortcut != "" {
		t.Errorf("第三条不应有快捷键: %+v", got[2])
	}
}

// TestQuickCommandNewlineDefault checks the default newline behaviour and the
// explicit override used for partial-input snippets.
func TestQuickCommandNewlineDefault(t *testing.T) {
	q := QuickCommand{Command: "ls"}
	if !q.Newline() {
		t.Error("默认应在命令后回车")
	}
	off := false
	q.SendNewline = &off
	if q.Newline() {
		t.Error("显式关闭后不应回车")
	}
	on := true
	q.SendNewline = &on
	if !q.Newline() {
		t.Error("显式开启后应回车")
	}
}

func TestDefaultsHaveShortcuts(t *testing.T) {
	d := Defaults()
	if len(d.QuickCommands) == 0 {
		t.Fatal("默认应有快速命令")
	}
	seen := map[string]bool{}
	for _, q := range d.QuickCommands {
		if q.Shortcut == "" {
			continue
		}
		if seen[q.Shortcut] {
			t.Errorf("快捷键 %s 重复绑定", q.Shortcut)
		}
		seen[q.Shortcut] = true
	}
	if len(seen) == 0 {
		t.Error("默认命令应带快捷键，方便直接按 Ctrl+F1 开始用")
	}
}

func TestCorruptFileDoesNotBlockStartup(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := New(dir)
	if err != nil {
		t.Fatalf("损坏的配置不应阻止启动: %v", err)
	}
	if m.Get().FontFamily == "" {
		t.Error("应回退到默认设置")
	}
}

func TestGetReturnsCopy(t *testing.T) {
	m, _ := New(t.TempDir())
	a := m.Get()
	a.HighlightRules[0].Name = "被外部修改"
	b := m.Get()
	if b.HighlightRules[0].Name == "被外部修改" {
		t.Error("Get 应返回深拷贝，内部状态被污染")
	}
}
