package term

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// HighlightRule colours text matching a pattern. Colours are SGR parameters
// such as "31" (red) or "1;33" (bold yellow).
type HighlightRule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Pattern string `json:"pattern"`
	Color   string `json:"color"`
	Enabled bool   `json:"enabled"`

	re *regexp.Regexp
}

// Highlighter applies keyword rules to terminal output.
//
// Output from a remote shell arrives as a stream of ANSI-escaped bytes. A
// naive regex replace would corrupt escape sequences (e.g. a rule matching
// "0" would split colour codes). We therefore split the stream into text runs
// and escape runs, and only rewrite text runs, while also carrying SGR state
// across chunk boundaries so colours survive frame splits.
type Highlighter struct {
	mu    sync.Mutex
	rules []*HighlightRule

	// Carry-over state for sequences split across chunks.
	carry []byte
	// Current SGR state to re-apply after a highlighted span.
	active []string
}

// NewHighlighter builds a highlighter from rules. Invalid patterns are
// dropped and reported back to the caller.
func NewHighlighter(rules []HighlightRule) (*Highlighter, []error) {
	h := &Highlighter{}
	var errs []error
	for _, r := range rules {
		if !r.Enabled || strings.TrimSpace(r.Pattern) == "" {
			continue
		}
		re, err := regexp.Compile(r.Pattern)
		if err != nil {
			errs = append(errs, fmt.Errorf("高亮规则 %q 正则无效: %w", r.Name, err))
			continue
		}
		rc := r
		rc.re = re
		if rc.Color == "" {
			rc.Color = "31"
		}
		h.rules = append(h.rules, &rc)
	}
	return h, errs
}

// SetRules replaces the active rule set at runtime.
func (h *Highlighter) SetRules(rules []HighlightRule) []error {
	nh, errs := NewHighlighter(rules)
	h.mu.Lock()
	h.rules = nh.rules
	h.mu.Unlock()
	return errs
}

// RuleCount reports how many rules compiled successfully.
func (h *Highlighter) RuleCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.rules)
}

// Apply rewrites a chunk of terminal output, wrapping matches in SGR codes.
func (h *Highlighter) Apply(chunk []byte) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.rules) == 0 {
		return chunk
	}

	// Hold back a trailing partial escape sequence so it isn't mangled.
	data := append(h.carry, chunk...)
	h.carry = nil
	if idx := lastIncompleteEscape(data); idx >= 0 {
		h.carry = append([]byte(nil), data[idx:]...)
		data = data[:idx]
	}

	var out []byte
	i := 0
	for i < len(data) {
		if data[i] == 0x1b {
			j := escapeEnd(data, i)
			if j <= i {
				out = append(out, data[i])
				i++
				continue
			}
			seq := data[i:j]
			h.trackSGR(seq)
			out = append(out, seq...)
			i = j
			continue
		}
		// Text run up to the next ESC.
		j := i
		for j < len(data) && data[j] != 0x1b {
			j++
		}
		out = h.applyToText(out, data[i:j])
		i = j
	}
	return out
}

// applyToText highlights a pure-text run.
func (h *Highlighter) applyToText(out []byte, text []byte) []byte {
	// Find the earliest/longest match across all rules. To keep the output
	// predictable we apply rules in order of their declaration and mark
	// already-processed spans.
	type span struct{ start, end, rule int }
	var spans []span
	for ri, r := range h.rules {
		for _, m := range r.re.FindAllIndex(text, -1) {
			if m[0] == m[1] {
				continue
			}
			spans = append(spans, span{m[0], m[1], ri})
		}
	}
	if len(spans) == 0 {
		return append(out, text...)
	}
	sort.SliceStable(spans, func(a, b int) bool {
		if spans[a].start != spans[b].start {
			return spans[a].start < spans[b].start
		}
		return spans[a].end > spans[b].end
	})

	pos := 0
	for _, sp := range spans {
		if sp.start < pos {
			continue // overlapping; keep the first match
		}
		out = append(out, text[pos:sp.start]...)
		out = append(out, "\x1b["+h.rules[sp.rule].Color+"m"...)
		out = append(out, text[sp.start:sp.end]...)
		out = append(out, "\x1b[0m"...)
		// Restore any SGR state that was active before the match.
		for _, s := range h.active {
			out = append(out, "\x1b["+s+"m"...)
		}
		pos = sp.end
	}
	return append(out, text[pos:]...)
}

// trackSGR remembers the current colour state so it can be restored after a
// highlight ends.
func (h *Highlighter) trackSGR(seq []byte) {
	s := string(seq)
	if !strings.HasPrefix(s, "\x1b[") || !strings.HasSuffix(s, "m") {
		return
	}
	body := strings.TrimSuffix(strings.TrimPrefix(s, "\x1b["), "m")
	if body == "" || body == "0" {
		h.active = nil
		return
	}
	for _, p := range strings.Split(body, ";") {
		if p == "0" || p == "" {
			h.active = nil
			continue
		}
		h.active = append(h.active, p)
	}
}

// escapeEnd returns the byte index just past the escape sequence starting at i.
func escapeEnd(b []byte, i int) int {
	if i >= len(b) || b[i] != 0x1b {
		return i
	}
	if i+1 >= len(b) {
		return i
	}
	switch b[i+1] {
	case '[': // CSI
		j := i + 2
		for j < len(b) {
			c := b[j]
			if c >= 0x40 && c <= 0x7e {
				return j + 1
			}
			j++
		}
		return -1 // incomplete
	case ']': // OSC, terminated by BEL or ST
		j := i + 2
		for j < len(b) {
			if b[j] == 0x07 {
				return j + 1
			}
			if b[j] == 0x1b && j+1 < len(b) && b[j+1] == '\\' {
				return j + 2
			}
			j++
		}
		return -1
	default:
		return i + 2
	}
}

// lastIncompleteEscape finds the start of a trailing, unterminated escape.
func lastIncompleteEscape(b []byte) int {
	for i := len(b) - 1; i >= 0 && i > len(b)-64; i-- {
		if b[i] != 0x1b {
			continue
		}
		if escapeEnd(b, i) < 0 {
			return i
		}
		return -1
	}
	return -1
}

// EncodeBase64 is a helper shared by frame senders.
func EncodeBase64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
