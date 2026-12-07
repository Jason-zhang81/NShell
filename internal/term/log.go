package term

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// LogWriter appends terminal output to a per-session log file after stripping
// ANSI escape sequences, optionally prefixing each line with a timestamp.
type LogWriter struct {
	mu       sync.Mutex
	f        *os.File
	path     string
	timestamps bool
	lineStart bool
	pending  []byte
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(\x07|\x1b\\)|\x1b[@-_]`)

// StripANSI removes ANSI escape sequences from b.
func StripANSI(b []byte) []byte {
	return ansiRe.ReplaceAll(b, nil)
}

// NewLogWriter opens (or creates) a log file for a session.
func NewLogWriter(dir, sessionName string, timestamps bool) (*LogWriter, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	safe := sanitizeName(sessionName)
	name := fmt.Sprintf("%s-%s.log", safe, time.Now().Format("20060102-150405"))
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	return &LogWriter{f: f, path: path, timestamps: timestamps, lineStart: true}, nil
}

func sanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9',
			r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	out := b.String()
	if out == "" {
		out = "session"
	}
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

// Path returns the log file path.
func (l *LogWriter) Path() string { return l.path }

// Write records a chunk of terminal output.
func (l *LogWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	clean := StripANSI(p)
	if !l.timestamps {
		_, err := l.f.Write(clean)
		return len(p), err
	}

	// Prefix each new line with a timestamp.
	var out []byte
	for _, c := range clean {
		if l.lineStart {
			out = append(out, []byte("["+time.Now().Format("2006-01-02 15:04:05")+"] ")...)
			l.lineStart = false
		}
		out = append(out, c)
		if c == '\n' {
			l.lineStart = true
		}
	}
	_, err := l.f.Write(out)
	return len(p), err
}

// Close flushes and closes the log file.
func (l *LogWriter) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.f.Close()
	l.f = nil
	return err
}
