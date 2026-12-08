package session

import "time"

// Protocol identifies how a session connects.
type Protocol string

const (
	ProtoSSH    Protocol = "ssh"
	ProtoTelnet Protocol = "telnet"
	ProtoSerial Protocol = "serial"
	ProtoLocal  Protocol = "local"
)

// Auth methods for SSH.
const (
	AuthPassword = "password"
	AuthKey      = "key"
	AuthAgent    = "agent"
	AuthKeyboard = "keyboard-interactive"
)

// ForwardKind enumerates the three supported tunnel modes.
type ForwardKind string

const (
	ForwardLocal   ForwardKind = "local"
	ForwardRemote  ForwardKind = "remote"
	ForwardDynamic ForwardKind = "dynamic"
)

// Forward is a port-forwarding rule stored with a session.
type Forward struct {
	Kind     ForwardKind `json:"kind"`
	BindHost string      `json:"bindHost"`
	BindPort int         `json:"bindPort"`
	DestHost string      `json:"destHost"`
	DestPort int         `json:"destPort"`
	Auto     bool        `json:"auto"`
}

// SerialOptions configures a COM port session.
type SerialOptions struct {
	Port     string `json:"port"` // COM3
	Baud     int    `json:"baud"`
	DataBits int    `json:"dataBits"`
	Parity   string `json:"parity"`  // none|odd|even|mark|space
	StopBits string `json:"stopBits"` // 1|1.5|2
	Flow     string `json:"flow"`     // none|rtscts|xonxoff
}

// Session is a saved connection profile.
type Session struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Group    string   `json:"group"` // slash separated folder path, e.g. "生产/上海"
	Protocol Protocol `json:"protocol"`

	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`

	AuthType   string `json:"authType"`   // password|key|agent|keyboard-interactive
	Password   string `json:"password"`   // DPAPI sealed, base64
	KeyPath    string `json:"keyPath"`    // private key file
	Passphrase string `json:"passphrase"` // DPAPI sealed, base64
	AgentSock  string `json:"agentSock"`  // optional named pipe override

	TerminalType string `json:"terminalType"` // xterm-256color
	KeepAliveSec int    `json:"keepAliveSec"`
	Description  string `json:"description"`

	Forwards []Forward      `json:"forwards,omitempty"`
	Serial   *SerialOptions `json:"serial,omitempty"`

	// Appearance overrides.
	FontFamily  string `json:"fontFamily,omitempty"`
	FontSize    int    `json:"fontSize,omitempty"`
	ColorScheme string `json:"colorScheme,omitempty"`

	XshSource string    `json:"xshSource,omitempty"` // original .xsh path, for re-import bookkeeping
	// Pinned sessions sort above everything else in their group, which is how
	// the most frequently used hosts stay within reach.
	Pinned bool `json:"pinned,omitempty"`
	// LastUsedAt records the most recent connection time so the tree can put
	// recently used hosts first without any manual pinning.
	LastUsedAt time.Time `json:"lastUsedAt,omitempty"`
	// UseCount is how many times the session has been opened, used as a
	// tie-breaker between sessions used equally recently.
	UseCount  int       `json:"useCount,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`

	// HasPassword / HasPassphrase are UI-only flags: they tell the editor that
	// a sealed secret is on file without shipping the ciphertext to the page.
	// They are never persisted.
	HasPassword   bool `json:"hasPassword,omitempty"`
	HasPassphrase bool `json:"hasPassphrase,omitempty"`
	// ClearPassword / ClearPassphrase are write-only requests from the editor
	// to delete a stored secret. They are never persisted either.
	ClearPassword   bool `json:"clearPassword,omitempty"`
	ClearPassphrase bool `json:"clearPassphrase,omitempty"`
}

// Normalize fills defaults and canonicalises fields.
func (s *Session) Normalize() {
	if s.Protocol == "" {
		s.Protocol = ProtoSSH
	}
	if s.AuthType == "" {
		s.AuthType = AuthPassword
	}
	// Key material only applies to key auth. Imported .xsh sessions carry a
	// KeyPath even when the user later switches to password, and a stale path
	// makes the SSH layer try (and fail) to parse that key.
	if s.AuthType != AuthKey {
		s.KeyPath = ""
		s.Passphrase = ""
	}
	if s.TerminalType == "" {
		s.TerminalType = "xterm-256color"
	}
	if s.KeepAliveSec == 0 {
		s.KeepAliveSec = 30
	}
	switch s.Protocol {
	case ProtoSSH:
		if s.Port == 0 {
			s.Port = 22
		}
	case ProtoTelnet:
		if s.Port == 0 {
			s.Port = 23
		}
		if s.TerminalType == "" {
			s.TerminalType = "xterm-256color"
		}
	case ProtoSerial:
		if s.Serial == nil {
			s.Serial = &SerialOptions{Port: "COM1", Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1", Flow: "none"}
		}
		if s.Serial.Baud == 0 {
			s.Serial.Baud = 9600
		}
		if s.Serial.DataBits == 0 {
			s.Serial.DataBits = 8
		}
		if s.Serial.Parity == "" {
			s.Serial.Parity = "none"
		}
		if s.Serial.StopBits == "" {
			s.Serial.StopBits = "1"
		}
		if s.Serial.Flow == "" {
			s.Serial.Flow = "none"
		}
	case ProtoLocal:
		// no defaults
	}
	if s.Name == "" {
		if s.Protocol == ProtoLocal {
			s.Name = "本地终端"
		} else {
			s.Name = s.Host
		}
	}
}

// GroupPath returns the group split into segments.
func (s *Session) GroupPath() []string {
	if s.Group == "" {
		return nil
	}
	var out []string
	cur := ""
	for _, r := range s.Group {
		if r == '/' || r == '\\' {
			if cur != "" {
				out = append(out, cur)
				cur = ""
			}
			continue
		}
		cur += string(r)
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

// TreeNode is a folder or leaf in the session tree.
type TreeNode struct {
	Name   string `json:"name"`
	Path   string `json:"path"`
	Folder bool   `json:"folder"`
	// Virtual marks folders that are generated views (such as the "recently
	// used" list) rather than real groups a session can belong to.
	Virtual  bool        `json:"virtual,omitempty"`
	Children []*TreeNode `json:"children,omitempty"`
	Session  *Session    `json:"session,omitempty"`
}
