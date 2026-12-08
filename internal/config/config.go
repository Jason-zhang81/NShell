// Package config stores application settings in the portable data directory.
package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"nshell/internal/term"
)

// Settings is the persisted application configuration.
type Settings struct {
	FontFamily     string  `json:"fontFamily"`
	FontSize       int     `json:"fontSize"`
	LineHeight     float64 `json:"lineHeight"`
	ColorScheme    string  `json:"colorScheme"`
	Scrollback     int     `json:"scrollback"`
	CursorBlink    bool    `json:"cursorBlink"`
	CopyOnSelect   bool    `json:"copyOnSelect"`
	RightClickPaste bool   `json:"rightClickPaste"`
	ConfirmClose   bool    `json:"confirmClose"`

	// Terminal behaviour
	TerminalType string `json:"terminalType"`
	KeepAliveSec int    `json:"keepAliveSec"`

	// Logging
	LogAuto      bool   `json:"logAuto"`
	LogDir       string `json:"logDir"`
	LogTimestamp bool   `json:"logTimestamp"`

	// Highlighting
	HighlightRules []term.HighlightRule `json:"highlightRules"`

	// Quick commands shown in the toolbar.
	QuickCommands []QuickCommand `json:"quickCommands"`

	// RememberPassword saves a password typed at the inline prompt back into
	// the session (DPAPI-sealed), so the next connection needs no typing.
	RememberPassword bool `json:"rememberPassword"`

	// OpenShellOnStart launches a local PowerShell tab when the app opens, so
	// the window is immediately usable. Pointer so an explicit "false" from the
	// settings panel is distinguishable from an unset value.
	OpenShellOnStart *bool `json:"openShellOnStart,omitempty"`

	// Import bookkeeping
	LastXshDir string `json:"lastXshDir"`

	// UI
	Theme string `json:"theme"`
}

// QuickCommand is a one-click command button with an optional shortcut.
type QuickCommand struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Command  string `json:"command"`
	Shortcut string `json:"shortcut,omitempty"` // e.g. "F1" means Ctrl+F1
	// SendNewline controls whether a carriage return is appended. Most shell
	// commands need it; partial-input snippets must not get one.
	SendNewline *bool `json:"sendNewline,omitempty"`
}

// Newline reports whether a trailing carriage return should be sent.
func (q QuickCommand) Newline() bool {
	if q.SendNewline == nil {
		return true
	}
	return *q.SendNewline
}

// Defaults returns settings suitable for a first run.
func Defaults() Settings {
	return Settings{
		FontFamily:      "Consolas",
		FontSize:        15,
		LineHeight:      1.0,
		ColorScheme:     "xterm",
		Scrollback:      5000,
		CursorBlink:     true,
		CopyOnSelect:    true,
		RightClickPaste: true,
		ConfirmClose:    true,
		TerminalType:    "xterm-256color",
		KeepAliveSec:    30,
		LogAuto:         false,
		LogTimestamp:    true,
		RememberPassword: true,
		Theme:           "dark",
		HighlightRules: []term.HighlightRule{
			{ID: "error", Name: "错误", Pattern: `(?i)\b(error|failed|failure|fatal|panic|exception|denied|refused)\b`, Color: "1;31", Enabled: true},
			{ID: "warn", Name: "警告", Pattern: `(?i)\b(warn|warning|deprecated|caution)\b`, Color: "1;33", Enabled: true},
			{ID: "ok", Name: "成功", Pattern: `(?i)\b(ok|success|succeeded|done|passed|active \(running\))\b`, Color: "1;32", Enabled: true},
			{ID: "ip", Name: "IP 地址", Pattern: `\b(?:\d{1,3}\.){3}\d{1,3}\b`, Color: "1;36", Enabled: false},
		},
		QuickCommands: []QuickCommand{
			{ID: "q1", Name: "磁盘", Command: "df -h", Shortcut: "F1"},
			{ID: "q2", Name: "内存", Command: "free -h", Shortcut: "F2"},
			{ID: "q3", Name: "负载", Command: "uptime", Shortcut: "F3"},
			{ID: "q4", Name: "日志", Command: "tail -n 50 /var/log/messages", Shortcut: "F4"},
		},
	}
}

// Manager reads and writes settings.json safely.
type Manager struct {
	mu   sync.RWMutex
	path string
	cur  Settings
}

// New loads settings from dir/settings.json, creating defaults if absent.
func New(dir string) (*Manager, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	m := &Manager{path: filepath.Join(dir, "settings.json"), cur: Defaults()}
	raw, err := os.ReadFile(m.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if serr := m.save(); serr != nil {
				return nil, serr
			}
			return m, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return m, nil
	}
	loaded := Defaults() // start from defaults so new fields get values
	// Clear slices before unmarshalling. encoding/json reuses existing slice
	// elements instead of zeroing them, so leaving the defaults in place makes
	// omitted fields (e.g. a removed shortcut) inherit stale default values.
	loaded.HighlightRules = nil
	loaded.QuickCommands = nil
	if err := json.Unmarshal(raw, &loaded); err != nil {
		// Corrupt settings should not block startup.
		_ = os.WriteFile(m.path+".broken", raw, 0o600)
		return m, nil
	}
	m.cur = loaded
	return m, nil
}

// Get returns a copy of the current settings.
func (m *Manager) Get() Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cp := m.cur
	cp.HighlightRules = append([]term.HighlightRule(nil), m.cur.HighlightRules...)
	cp.QuickCommands = append([]QuickCommand(nil), m.cur.QuickCommands...)
	return cp
}

// Save replaces the settings and persists them.
func (m *Manager) Save(s Settings) error {
	if s.FontSize < 8 || s.FontSize > 40 {
		s.FontSize = 15
	}
	if s.Scrollback < 500 || s.Scrollback > 200000 {
		s.Scrollback = 5000
	}
	if s.TerminalType == "" {
		s.TerminalType = "xterm-256color"
	}
	m.mu.Lock()
	m.cur = s
	m.mu.Unlock()
	return m.save()
}

func (m *Manager) save() error {
	m.mu.RLock()
	raw, err := json.MarshalIndent(m.cur, "", "  ")
	m.mu.RUnlock()
	if err != nil {
		return err
	}
	tmp := m.path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, m.path)
}
