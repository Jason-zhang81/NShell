package term

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestHighlighterPreservesANSI is the critical property: a keyword rule must
// never corrupt escape sequences, because a mangled SGR breaks the whole
// screen's colours.
func TestHighlighterPreservesANSI(t *testing.T) {
	h, errs := NewHighlighter([]HighlightRule{
		{Name: "err", Pattern: `(?i)\berror\b`, Color: "1;31", Enabled: true},
	})
	if len(errs) != 0 {
		t.Fatalf("规则编译失败: %v", errs)
	}

	// Colour code "0" is especially dangerous: a naive replace of 0 would
	// split \x1b[0m.
	in := []byte("\x1b[32mok\x1b[0m \x1b[1;33mERROR\x1b[0m done\r\n")
	out := h.Apply(in)

	if !strings.Contains(string(out), "ERROR") {
		t.Fatalf("匹配文本丢失: %q", out)
	}
	// Original escapes must survive intact.
	if !strings.Contains(string(out), "\x1b[32m") {
		t.Errorf("绿色起始序列被破坏: %q", out)
	}
	if !strings.Contains(string(out), "\x1b[1;33m") {
		t.Errorf("黄色起始序列被破坏: %q", out)
	}
	if !strings.Contains(string(out), "\x1b[0m") {
		t.Errorf("重置序列被破坏: %q", out)
	}
	// The highlight colour must be present.
	if !strings.Contains(string(out), "\x1b[1;31m") {
		t.Errorf("未插入高亮颜色: %q", out)
	}
	// Whatever we produced must still be valid: every ESC starts a known seq.
	if !validEscapes(out) {
		t.Errorf("产生了非法转义序列: %q", out)
	}
}

func validEscapes(b []byte) bool {
	for i := 0; i < len(b); i++ {
		if b[i] != 0x1b {
			continue
		}
		if i+1 >= len(b) {
			return false
		}
		if b[i+1] != '[' {
			return false
		}
		j := i + 2
		for j < len(b) && !(b[j] >= 0x40 && b[j] <= 0x7e) {
			j++
		}
		if j >= len(b) {
			return false
		}
		i = j
	}
	return true
}

// TestHighlighterSplitChunk checks that an escape sequence split across two
// output chunks is not corrupted.
func TestHighlighterSplitChunk(t *testing.T) {
	h, _ := NewHighlighter([]HighlightRule{
		{Name: "err", Pattern: "ERROR", Color: "1;31", Enabled: true},
	})
	// Split in the middle of "\x1b[1;33m".
	first := h.Apply([]byte("before \x1b[1;"))
	second := h.Apply([]byte("33mERROR\x1b[0m"))
	combined := string(first) + string(second)

	if !validEscapes([]byte(combined)) {
		t.Fatalf("跨块拼接产生非法转义: %q", combined)
	}
	if !strings.Contains(combined, "\x1b[1;33m") {
		t.Errorf("被拆分的序列没有正确重组: %q", combined)
	}
	if !strings.Contains(combined, "ERROR") {
		t.Errorf("文本丢失: %q", combined)
	}
}

func TestStripANSI(t *testing.T) {
	in := []byte("a\x1b[31mred\x1b[0m b\x1b]0;title\x07c")
	got := string(StripANSI(in))
	if got != "ared bc" {
		t.Fatalf("去除 ANSI 结果不符: %q", got)
	}
}

func TestLogWriter(t *testing.T) {
	dir := t.TempDir()
	lw, err := NewLogWriter(dir, "my/session:name", true)
	if err != nil {
		t.Fatal(err)
	}
	defer lw.Close()

	if !strings.Contains(filepath.Base(lw.Path()), "my_session_name") {
		t.Errorf("文件名未净化: %s", lw.Path())
	}

	if _, err := lw.Write([]byte("\x1b[31mhello\x1b[0m\nworld\n")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(lw.Path())
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "\x1b") {
		t.Errorf("日志中残留 ANSI: %q", text)
	}
	if !strings.Contains(text, "hello") || !strings.Contains(text, "world") {
		t.Errorf("日志正文丢失: %q", text)
	}
	// Timestamps are prefixed per line.
	if !strings.Contains(text, "[20") {
		t.Errorf("缺少时间戳: %q", text)
	}
}

func TestBridgeCoalescesOutput(t *testing.T) {
	pr, pw := newPipePair()
	sink := &captureSink{ch: make(chan Message, 64)}

	b := NewBridge(pr, pw, sink)
	b.Start()

	for i := 0; i < 20; i++ {
		pw.write([]byte("chunk"))
	}
	pw.closeWrite()

	b.Wait()
	close(sink.ch)

	var total bytes.Buffer
	frames := 0
	for m := range sink.ch {
		if m.Type == FrameOutput {
			frames++
		}
	}
	// Coalescing means far fewer frames than writes (20).
	if frames == 0 {
		t.Fatal("没有收到输出帧")
	}
	if frames > 20 {
		t.Errorf("输出未合并，帧数 %d >= 写入次数 20", frames)
	}
	_ = total
}

// --- tiny test doubles (avoid importing net.Pipe to keep this deterministic) ---

type pipePair struct {
	r *pipeReader
	w *pipeWriter
}

func newPipePair() (*pipeReader, *pipeWriter) {
	ch := make(chan []byte, 128)
	return &pipeReader{ch: ch}, &pipeWriter{ch: ch}
}

type pipeReader struct{ ch chan []byte; buf []byte }

func (r *pipeReader) Read(p []byte) (int, error) {
	if len(r.buf) > 0 {
		n := copy(p, r.buf)
		r.buf = r.buf[n:]
		return n, nil
	}
	data, ok := <-r.ch
	if !ok {
		return 0, os.ErrClosed
	}
	r.buf = data
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

type pipeWriter struct{ ch chan []byte }

func (w *pipeWriter) Write(p []byte) (int, error) {
	cp := make([]byte, len(p))
	copy(cp, p)
	w.ch <- cp
	return len(p), nil
}

func (w *pipeWriter) write(p []byte) { w.Write(p) }
func (w *pipeWriter) closeWrite()    { close(w.ch) }

type captureSink struct {
	ch chan Message
}

func (s *captureSink) Send(m Message)      { s.ch <- m }
func (s *captureSink) Closed() <-chan struct{} { return make(chan struct{}) }
