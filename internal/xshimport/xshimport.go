// Package xshimport parses NetSarang Xshell .xsh session files and rebuilds
// the session tree from the Sessions directory layout.
package xshimport

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"nshell/internal/session"
)

// ini is a minimal INI document: ordered sections, each an ordered key list.
type ini struct {
	sections []string
	values   map[string]string // "SECTION\x00key" -> value
	order    map[string][]string
}

func newINI() *ini {
	return &ini{values: map[string]string{}, order: map[string][]string{}}
}

func (i *ini) get(section, key string) string {
	return i.values[section+"\x00"+strings.ToLower(key)]
}

func (i *ini) has(section, key string) bool {
	_, ok := i.values[section+"\x00"+strings.ToLower(key)]
	return ok
}

// parseINI parses INI text. Section names keep their original case; keys are
// matched case-insensitively. A leading BOM is tolerated.
func parseINI(text string) *ini {
	doc := newINI()
	section := ""
	lines := strings.Split(text, "\n")
	for _, raw := range lines {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if end := strings.Index(line, "]"); end > 0 {
				section = line[1:end]
				if _, seen := doc.order[section]; !seen {
					doc.sections = append(doc.sections, section)
				}
			}
			continue
		}
		eq := strings.Index(line, "=")
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		id := section + "\x00" + strings.ToLower(key)
		if _, exists := doc.values[id]; !exists {
			doc.order[section] = append(doc.order[section], key)
		}
		doc.values[id] = val
	}
	return doc
}

// decodeFile turns raw .xsh bytes into text, auto-detecting the encoding.
// Xshell 5 writes plain ASCII/UTF-8; Xshell 6/7 write UTF-16LE, often with a
// BOM. Some exports are GB18030. The order matters: a UTF-16LE BOM is
// unambiguous, then valid UTF-8 (ASCII is a subset), finally GB18030.
func decodeFile(raw []byte) string {
	if len(raw) >= 2 {
		if raw[0] == 0xFF && raw[1] == 0xFE {
			return decodeUTF16LE(raw[2:])
		}
		if raw[0] == 0xFE && raw[1] == 0xFF {
			return decodeUTF16BE(raw[2:])
		}
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		return string(raw[3:])
	}
	// Heuristic: UTF-16LE without BOM has NUL bytes in the high position of
	// every ASCII char. Detect by looking for the alternating NUL pattern.
	if looksUTF16LE(raw) {
		return decodeUTF16LE(raw)
	}
	if utf8.Valid(raw) {
		return string(raw)
	}
	if s, ok := decodeGB18030(raw); ok {
		return s
	}
	// Last resort: replace invalid bytes so the user still sees something.
	return strings.ToValidUTF8(string(raw), "\uFFFD")
}

func looksUTF16LE(raw []byte) bool {
	if len(raw) < 4 {
		return false
	}
	nulOdd, nulEven := 0, 0
	limit := len(raw)
	if limit > 4096 {
		limit = 4096
	}
	for i := 0; i < limit; i++ {
		if raw[i] == 0 {
			if i%2 == 1 {
				nulOdd++
			} else {
				nulEven++
			}
		}
	}
	return nulOdd > limit/8 && nulOdd > nulEven*4
}

func decodeUTF16LE(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
	}
	return string(utf16.Decode(u))
}

func decodeUTF16BE(b []byte) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
	}
	return string(utf16.Decode(u))
}

// decodeGB18030 uses the Windows ANSI conversion when available.
func decodeGB18030(b []byte) (string, bool) {
	s, err := gb18030Decode(b)
	if err != nil {
		return "", false
	}
	return s, true
}

// Parsed is the result of parsing one .xsh file.
type Parsed struct {
	Path        string
	Name        string
	Group       string
	Session     session.Session
	Description string
	Version     string
	Warnings    []string
}

// SkipReason explains why a file in the Sessions tree was not imported.
type SkipReason struct {
	Path   string
	Reason string
}

// ImportResult aggregates a directory import.
type ImportResult struct {
	Sessions []Parsed
	Skipped  []SkipReason
	Errors   []SkipReason
}

func atoiDefault(s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return v
}

// parseAuthMethod maps Xshell's numeric Method field. Observed values:
// 0 = password/keyboard-interactive auto, 1 = public key, 2 = keyboard
// interactive, 3 = password, 4 = GSSAPI. We only distinguish key vs password
// so the UI can preselect the right tab.
func parseAuthMethod(doc *ini) string {
	sec := "CONNECTION:AUTHENTICATION"
	method := strings.TrimSpace(doc.get(sec, "Method"))
	key := strings.TrimSpace(doc.get(sec, "UserKey"))
	switch method {
	case "1":
		return session.AuthKey
	case "2":
		return session.AuthKeyboard
	case "0":
		if key != "" {
			return session.AuthKey
		}
		return session.AuthPassword
	default:
		if key != "" {
			return session.AuthKey
		}
		return session.AuthPassword
	}
}

// ParseFile parses a single .xsh file. group is the folder path derived from
// the directory layout ("" for the root Sessions folder).
func ParseFile(path, group string) (*Parsed, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	text := decodeFile(raw)
	if !strings.Contains(text, "[") {
		return nil, fmt.Errorf("不是有效的会话文件（未找到 INI 段）")
	}
	doc := parseINI(text)

	protoRaw := strings.ToUpper(strings.TrimSpace(doc.get("CONNECTION", "Protocol")))
	var proto session.Protocol
	switch protoRaw {
	case "", "SSH", "SSH2":
		proto = session.ProtoSSH
	case "TELNET":
		proto = session.ProtoTelnet
	case "SERIAL":
		proto = session.ProtoSerial
	default:
		// RLOGIN, FTP-only and unknown types are not terminal sessions.
		if protoRaw == "RLOGIN" {
			proto = session.ProtoSSH // best effort: rlogin is unusable; skip instead
		}
		return nil, fmt.Errorf("不支持或非终端协议: %s", protoRaw)
	}

	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	base := strings.ToLower(filepath.Base(path))
	if base == "folder.ini" {
		return nil, fmt.Errorf("文件夹元数据，不是会话")
	}

	host := strings.TrimSpace(doc.get("CONNECTION", "Host"))
	// "default" is Xshell's built-in session template; it has no host and is
	// not a real connection.
	if base == "default" && host == "" {
		return nil, fmt.Errorf("Xshell 默认模板，不是会话")
	}
	if host == "" && proto != session.ProtoSerial {
		return nil, fmt.Errorf("会话没有主机地址")
	}

	keyRef := strings.TrimSpace(doc.get("CONNECTION:AUTHENTICATION", "UserKey"))

	s := session.Session{
		Name:         name,
		Group:        group,
		Protocol:     proto,
		Host:         host,
		Port:         atoiDefault(doc.get("CONNECTION", "Port"), 0),
		Username:     strings.TrimSpace(doc.get("CONNECTION:AUTHENTICATION", "UserName")),
		AuthType:     parseAuthMethod(doc),
		KeyPath:      keyRef,
		TerminalType: strings.TrimSpace(doc.get("TERMINAL", "Type")),
		KeepAliveSec: atoiDefault(doc.get("CONNECTION:KEEPALIVE", "KeepAlive"), 0),
		Description:  strings.TrimSpace(doc.get("SessionInfo", "Description")),
		XshSource:    path,
	}

	if s.Description == "" {
		s.Description = strings.TrimSpace(doc.get("CONNECTION", "Description"))
	}
	if s.KeepAliveSec == 0 {
		// Xshell stores keepalive in seconds under [CONNECTION:KEEPALIVE].
		s.KeepAliveSec = atoiDefault(doc.get("CONNECTION:KEEPALIVE", "Interval"), 0)
	}

	if proto == session.ProtoSerial {
		s.Serial = &session.SerialOptions{
			Port:     strings.TrimSpace(doc.get("CONNECTION:SERIAL", "ComPort")),
			Baud:     atoiDefault(doc.get("CONNECTION:SERIAL", "BaudRate"), 9600),
			DataBits: atoiDefault(doc.get("CONNECTION:SERIAL", "DataBits"), 8),
			Parity:   "none",
			StopBits: "1",
			Flow:     "none",
		}
	}

	// Xshell's UserKey is a key NAME from its internal library, not a path.
	// Resolve it to the actual .pri file so the user can at least see which
	// key is configured. The .pri itself uses NetSarang's proprietary
	// encryption, so we also record a warning.
	if keyRef != "" {
		if resolved, ok := resolveXshellKey(keyRef, path); ok {
			s.KeyPath = resolved
		}
	}

	// Xshell's Password= is a proprietary encrypted blob. We never attempt to
	// decrypt it: the field is intentionally ignored so the user re-enters it.
	p := &Parsed{
		Path:        path,
		Name:        name,
		Group:       group,
		Session:     s,
		Description: s.Description,
		Version:     strings.TrimSpace(doc.get("SessionInfo", "Version")),
	}
	if strings.TrimSpace(doc.get("CONNECTION:AUTHENTICATION", "Password")) != "" {
		p.Warnings = append(p.Warnings, "密码为 Xshell 私有加密，已跳过，首次连接需重新输入")
	}
	if keyRef != "" {
		p.Warnings = append(p.Warnings, fmt.Sprintf(
			"私钥 %q 使用 Xshell 私有加密格式（.pri），无法直接使用；请用 ssh-keygen 重新导出为 OpenSSH 私钥，或在“密钥”页导入", keyRef))
	}
	s.Normalize()
	p.Name = s.Name
	return p, nil
}

// resolveXshellKey maps a Xshell key name to its .pri file in the user's
// NetSarang key library. xshPath is used to locate the sibling SECSH folder.
func resolveXshellKey(name, xshPath string) (string, bool) {
	// If it already looks like an absolute path, keep it.
	if filepath.IsAbs(name) {
		if _, err := os.Stat(name); err == nil {
			return name, true
		}
		return name, false
	}

	// Walk up from the session file to find the NetSarang root, then look in
	// SECSH/UserKeys.
	dir := filepath.Dir(xshPath)
	var roots []string
	for i := 0; i < 6 && dir != "" && dir != filepath.Dir(dir); i++ {
		if st, err := os.Stat(filepath.Join(dir, "SECSH", "UserKeys")); err == nil && st.IsDir() {
			roots = append(roots, filepath.Join(dir, "SECSH", "UserKeys"))
		}
		dir = filepath.Dir(dir)
	}
	home, _ := os.UserHomeDir()
	roots = append(roots,
		filepath.Join(home, "Documents", "NetSarang", "SECSH", "UserKeys"),
		filepath.Join(home, "Documents", "NetSarang Computer", "6", "SECSH", "UserKeys"),
	)

	// Xshell stores keys as "<name>.pri"; names may already include a suffix.
	candidates := []string{name, name + ".pri", name + ".pem", name + ".key"}
	for _, root := range roots {
		for _, cand := range candidates {
			full := filepath.Join(root, cand)
			if st, err := os.Stat(full); err == nil && !st.IsDir() {
				return full, true
			}
		}
	}
	return name, false
}

// KeyLibraryDir returns the NetSarang UserKeys directory if present, so the
// UI can offer it as an import location.
func KeyLibraryDir(xshRoot string) string {
	dir := xshRoot
	for i := 0; i < 6 && dir != "" && dir != filepath.Dir(dir); i++ {
		cand := filepath.Join(dir, "SECSH", "UserKeys")
		if st, err := os.Stat(cand); err == nil && st.IsDir() {
			return cand
		}
		dir = filepath.Dir(dir)
	}
	return ""
}

// isSessionCandidate reports whether a file in the Sessions tree should be
// parsed. Xshell allows sessions without an extension, so anything that isn't
// a known non-session file is attempted.
func isSessionCandidate(name string) bool {
	lower := strings.ToLower(name)
	switch lower {
	case "folder.ini", "buttonlist.ini", "desktop.ini":
		return false
	}
	if strings.HasPrefix(lower, ".") {
		return false
	}
	switch filepath.Ext(lower) {
	case ".xsh", ".xts", ".cap", ".log", ".txt", ".ini", ".db", ".json":
		return true
	case "":
		return true // extension-less session files are legal in Xshell 5
	}
	return false
}

// ImportDir walks a Sessions directory, rebuilding the group tree from folder
// names. The returned slices are sorted for deterministic output.
func ImportDir(root string) (*ImportResult, error) {
	st, err := os.Stat(root)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s 不是目录", root)
	}
	res := &ImportResult{}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		rootAbs = root
	}

	err = filepath.WalkDir(rootAbs, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			res.Errors = append(res.Errors, SkipReason{Path: path, Reason: walkErr.Error()})
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !isSessionCandidate(d.Name()) {
			res.Skipped = append(res.Skipped, SkipReason{Path: path, Reason: "非会话文件"})
			return nil
		}
		rel, relErr := filepath.Rel(rootAbs, filepath.Dir(path))
		group := ""
		if relErr == nil && rel != "." {
			group = strings.ReplaceAll(rel, string(filepath.Separator), "/")
		}
		parsed, perr := ParseFile(path, group)
		if perr != nil {
			res.Skipped = append(res.Skipped, SkipReason{Path: path, Reason: perr.Error()})
			return nil
		}
		res.Sessions = append(res.Sessions, *parsed)
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Slice(res.Sessions, func(i, j int) bool {
		a, b := res.Sessions[i], res.Sessions[j]
		if a.Group != b.Group {
			return a.Group < b.Group
		}
		return strings.ToLower(a.Name) < strings.ToLower(b.Name)
	})
	sort.Slice(res.Skipped, func(i, j int) bool { return res.Skipped[i].Path < res.Skipped[j].Path })
	return res, nil
}

// DefaultSessionsDirs returns the well-known Xshell session roots that exist
// on this machine, newest version first.
func DefaultSessionsDirs() []string {
	home, _ := os.UserHomeDir()
	docs := filepath.Join(home, "Documents")
	candidates := []string{
		filepath.Join(docs, "NetSarang Computer", "8", "Xshell", "Sessions"),
		filepath.Join(docs, "NetSarang Computer", "7", "Xshell", "Sessions"),
		filepath.Join(docs, "NetSarang Computer", "6", "Xshell", "Sessions"),
		filepath.Join(docs, "NetSarang", "Xshell", "Sessions"),
	}
	// OneDrive-redirected Documents is common on Windows.
	if od := os.Getenv("OneDrive"); od != "" {
		odDocs := filepath.Join(od, "Documents")
		candidates = append(candidates,
			filepath.Join(odDocs, "NetSarang Computer", "7", "Xshell", "Sessions"),
			filepath.Join(odDocs, "NetSarang", "Xshell", "Sessions"),
		)
	}
	var out []string
	seen := map[string]bool{}
	for _, c := range candidates {
		abs, err := filepath.Abs(c)
		if err != nil {
			abs = c
		}
		if seen[abs] {
			continue
		}
		if st, err := os.Stat(abs); err == nil && st.IsDir() {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	return out
}
