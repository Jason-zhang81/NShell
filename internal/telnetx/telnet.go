// Package telnetx provides a Telnet client with IAC option negotiation.
package telnetx

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
)

// Telnet command bytes.
const (
	IAC  = 255
	DONT = 254
	DO   = 253
	WONT = 252
	WILL = 251
	SB   = 250
	SE   = 240
	GA   = 249

	OPT_ECHO = 1
	OPT_SGA  = 3
	OPT_TTYPE = 24
	OPT_NAWS  = 31
)

// Client is a Telnet connection with basic option negotiation.
type Client struct {
	conn net.Conn

	mu       sync.Mutex
	closed   bool
	cols     int
	rows     int
	termType string
}

// Dial connects to a Telnet server and performs initial negotiation.
func Dial(ctx context.Context, host string, port int, termType string, cols, rows int) (*Client, error) {
	if port == 0 {
		port = 23
	}
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	d := net.Dialer{Timeout: 15 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("连接 %s 失败: %w", addr, err)
	}
	if termType == "" {
		termType = "xterm-256color"
	}
	c := &Client{conn: conn, cols: cols, rows: rows, termType: termType}
	// Announce what we support; the server replies with its own preferences.
	c.sendCmd(WILL, OPT_TTYPE)
	c.sendCmd(WILL, OPT_NAWS)
	c.sendCmd(DO, OPT_SGA)
	return c, nil
}

// sendCmd writes a three-byte IAC command.
func (c *Client) sendCmd(cmd, opt byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	_, _ = c.conn.Write([]byte{IAC, cmd, opt})
}

// Read reads data, transparently handling IAC negotiation and unescaping.
func (c *Client) Read(p []byte) (int, error) {
	raw := make([]byte, len(p))
	n, err := c.conn.Read(raw)
	if n == 0 {
		return 0, err
	}
	out := c.process(raw[:n])
	if len(out) == 0 {
		if err != nil {
			return 0, err
		}
		// Only negotiation arrived; report a zero-length read upstream as
		// "no data" rather than EOF.
		return 0, nil
	}
	copy(p, out)
	return len(out), err
}

// process strips IAC sequences and answers negotiation requests.
func (c *Client) process(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		if in[i] != IAC {
			out = append(out, in[i])
			continue
		}
		if i+1 >= len(in) {
			break
		}
		cmd := in[i+1]
		switch cmd {
		case IAC: // escaped 0xFF
			out = append(out, IAC)
			i++
		case DO, DONT, WILL, WONT:
			if i+2 >= len(in) {
				i = len(in)
				break
			}
			opt := in[i+2]
			c.negotiate(cmd, opt)
			i += 2
		case SB:
			// Subnegotiation: skip to IAC SE, answering TTYPE if asked.
			j := i + 2
			var payload []byte
			for j+1 < len(in) {
				if in[j] == IAC && in[j+1] == SE {
					break
				}
				payload = append(payload, in[j])
				j++
			}
			if len(payload) >= 1 && payload[0] == OPT_TTYPE {
				c.sendSubnegotiation(OPT_TTYPE, append([]byte{0}, []byte(c.termType)...))
			}
			i = j + 1
		default:
			i++
		}
	}
	return out
}

// negotiate replies to a DO/WILL request.
func (c *Client) negotiate(cmd, opt byte) {
	switch cmd {
	case DO:
		switch opt {
		case OPT_TTYPE, OPT_NAWS, OPT_SGA:
			c.sendCmd(WILL, opt)
		default:
			c.sendCmd(WONT, opt)
		}
	case WILL:
		switch opt {
		case OPT_ECHO, OPT_SGA:
			c.sendCmd(DO, opt)
		default:
			c.sendCmd(DONT, opt)
		}
	}
}

func (c *Client) sendSubnegotiation(opt byte, data []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	buf := []byte{IAC, SB, opt}
	for _, b := range data {
		buf = append(buf, b)
		if b == IAC {
			buf = append(buf, IAC)
		}
	}
	buf = append(buf, IAC, SE)
	_, _ = c.conn.Write(buf)
}

// Write sends terminal input, escaping 0xFF bytes.
func (c *Client) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, net.ErrClosed
	}
	buf := make([]byte, 0, len(p))
	for _, b := range p {
		buf = append(buf, b)
		if b == IAC {
			buf = append(buf, IAC)
		}
	}
	return c.conn.Write(buf)
}

// Resize sends a NAWS subnegotiation with the new window size.
func (c *Client) Resize(cols, rows int) error {
	if cols <= 0 || rows <= 0 {
		return nil
	}
	c.mu.Lock()
	c.cols, c.rows = cols, rows
	c.mu.Unlock()
	// 0 is the reserved value for 255 to avoid IAC escaping ambiguity.
	enc := func(v int) []byte {
		if v > 255 || v < 0 {
			v = 255
		}
		return []byte{byte(v)}
	}
	data := append([]byte{}, enc(cols)...)
	data = append(data, enc(rows)...)
	c.sendSubnegotiation(OPT_NAWS, data)
	return nil
}

// Close shuts the connection down.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil
	}
	c.closed = true
	return c.conn.Close()
}
