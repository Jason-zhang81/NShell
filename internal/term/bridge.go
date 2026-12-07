// Package term bridges a remote terminal to the browser over WebSocket.
package term

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// Frame types sent from server to client.
const (
	FrameOutput = "out" // base64 data
	FrameExit   = "exit"
	FrameError  = "err"
	FrameInfo   = "info"
	FrameFwd    = "fwd"
)

// Message is the JSON envelope for control frames. Terminal output uses
// separate binary-ish base64 frames to avoid JSON escaping overhead on every
// keystroke.
type Message struct {
	Type string `json:"t"`
	Data string `json:"d,omitempty"`
	Msg  string `json:"m,omitempty"`
}

// Sink receives frames for one terminal.
type Sink interface {
	Send(Message)
	Closed() <-chan struct{}
}

const (
	// Output is coalesced for this long before being flushed. 16ms keeps
	// latency imperceptible while collapsing the flood of tiny writes that
	// `ls -R` or `cat` on a big file produces.
	flushInterval = 16 * time.Millisecond
	// Hard cap per frame so a single flush can't build a huge base64 string.
	maxChunk = 256 * 1024
)

// Bridge pumps data from a terminal reader into a Sink, coalescing output.
type Bridge struct {
	r      io.Reader
	w      io.Writer
	sink   Sink
	closed chan struct{}
	once   sync.Once

	// onOutput is an optional hook invoked with raw bytes (logging).
	onOutput func([]byte)
	// transform rewrites bytes before transmission (highlighting).
	transform func([]byte) []byte

	mu     sync.Mutex
	buf    []byte
	timer  *time.Timer
	doneCh chan struct{}
}

// NewBridge creates a bridge. Call Start to begin pumping.
func NewBridge(r io.Reader, w io.Writer, sink Sink) *Bridge {
	return &Bridge{r: r, w: w, sink: sink, closed: make(chan struct{}), doneCh: make(chan struct{})}
}

// SetOutputHook installs a callback invoked with the raw output chunk before
// it is sent to the client. It is used for logging.
func (b *Bridge) SetOutputHook(fn func([]byte)) {
	b.mu.Lock()
	b.onOutput = fn
	b.mu.Unlock()
}

// Transform installs a function that rewrites output before it reaches the
// client. Returning nil drops the chunk. Used for keyword highlighting.
func (b *Bridge) Transform(fn func([]byte) []byte) {
	b.mu.Lock()
	b.transform = fn
	b.mu.Unlock()
}

// SendToClient pushes a control message to the attached client.
func (b *Bridge) SendToClient(m Message) { b.sink.Send(m) }

// Sink exposes the attached client sink.
func (b *Bridge) Sink() Sink { return b.sink }

// Start launches the read pump.
func (b *Bridge) Start() {
	go b.readLoop()
}

// readLoop reads terminal output and queues it for the flusher.
func (b *Bridge) readLoop() {
	defer close(b.doneCh)
	buf := make([]byte, 32*1024)
	for {
		n, err := b.r.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])

			b.mu.Lock()
			hook := b.onOutput
			transform := b.transform
			b.mu.Unlock()
			if hook != nil {
				hook(chunk)
			}
			if transform != nil {
				chunk = transform(chunk)
				if chunk == nil {
					continue
				}
			}

			b.mu.Lock()
			b.buf = append(b.buf, chunk...)
			needFlush := len(b.buf) >= maxChunk
			if b.timer == nil {
				b.timer = time.AfterFunc(flushInterval, b.flush)
			}
			b.mu.Unlock()

			if needFlush {
				b.flush()
			}
		}
		if err != nil {
			b.flush()
			b.finish(err)
			return
		}
	}
}

// flush sends the accumulated buffer as one base64 frame.
func (b *Bridge) flush() {
	b.mu.Lock()
	if len(b.buf) == 0 {
		b.mu.Unlock()
		return
	}
	data := b.buf
	b.buf = nil
	if b.timer != nil {
		b.timer.Stop()
		b.timer = nil
	}
	b.mu.Unlock()

	b.sink.Send(Message{Type: FrameOutput, Data: base64.StdEncoding.EncodeToString(data)})
}

// finish reports the terminal's end state.
func (b *Bridge) finish(err error) {
	b.once.Do(func() {
		close(b.closed)
		if err != nil && err != io.EOF {
			b.sink.Send(Message{Type: FrameError, Msg: err.Error()})
		}
		b.sink.Send(Message{Type: FrameExit})
	})
}

// Write sends user keystrokes to the terminal.
func (b *Bridge) Write(p []byte) (int, error) { return b.w.Write(p) }

// Wait blocks until the terminal closes.
func (b *Bridge) Wait() { <-b.closed }

// Closed reports whether the terminal has ended.
func (b *Bridge) Closed() bool {
	select {
	case <-b.closed:
		return true
	default:
		return false
	}
}

// Marshal encodes a message for transmission.
func Marshal(m Message) []byte {
	raw, _ := json.Marshal(m)
	return raw
}
