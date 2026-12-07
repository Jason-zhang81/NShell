// Package zmodem implements the sender half of ZMODEM (like lrzsz "sz"),
// enough for `rz` on the remote host to receive files dropped onto a terminal.
//
// Wire format follows lrzsz src/zm.c:
//   - hex header: ZPAD ZPAD ZDLE ZHEX <hex type><hex hdr0..3><hex crc16> CR LF|0x80
//   - data subpacket: ZPAD ZDLE ZBIN <esc type><esc hdr0..3><esc data><esc crc16> ZDLE <frame-end>
package zmodem

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Control bytes.
const (
	ZPAD   = 0x2A
	ZDLE   = 0x18
	ZDLEE  = ZDLE ^ 0x40
	ZBIN   = 'A'
	ZHEX   = 'B'
	ZBIN32 = 'C'

	ZRUB0 = 'l'
	ZRUB1 = 'm'

	ZCRCE = 'h'
	ZCRCG = 'i'
	ZCRCQ = 'j'
	ZCRCW = 'k'

	ZRQINIT    = 0
	ZRINIT     = 1
	ZSINIT     = 2
	ZACK       = 3
	ZFILE      = 4
	ZSKIP      = 5
	ZNAK       = 6
	ZABORT     = 7
	ZFIN       = 8
	ZRPOS      = 9
	ZDATA      = 10
	ZEOF       = 11
	ZFERR      = 12
	ZCRC       = 13
	ZCHALLENGE = 14
	ZCOMPL     = 15
	ZCAN       = 16
)

// ZFILE header flags.
const (
	ZCBIN = 1 // binary conversion

	ZF1_ZMCLOB = 1  // clobber existing file
	ZF1_ZMNEWL = 2  // create with full path
	ZF1_ZMNEW  = 8  // create if absent
	ZF2_ZCNL  = 2
	ZF2_ZCRCW = 4
)

// maxDataLen is the payload size per subpacket (matches lrzsz's 1024).
const maxDataLen = 1024

// ProgressFunc reports upload progress.
type ProgressFunc func(name string, sent, total int64)

// Sender streams files to a ZMODEM receiver over a duplex byte stream.
type Sender struct {
	w io.Writer
	r *timeoutReader

	mu     sync.Mutex
	buf    []byte
	escAll bool

	// Receiver capabilities from ZRINIT.
	canCRC32   bool
	escCtrl    bool
	zf1        byte
	receiverOK bool
}

// timeoutReader wraps the reply stream so each read can time out without
// spawning a goroutine per byte (which deadlocks on synchronous pipes).
type timeoutReader struct {
	r   io.Reader
	rd  chan byte
	err chan error
}

func newTimeoutReader(r io.Reader) *timeoutReader {
	t := &timeoutReader{r: r, rd: make(chan byte, 4096), err: make(chan error, 1)}
	go t.pump()
	return t
}

func (t *timeoutReader) pump() {
	buf := make([]byte, 4096)
	for {
		n, err := t.r.Read(buf)
		for i := 0; i < n; i++ {
			t.rd <- buf[i]
		}
		if err != nil {
			select {
			case t.err <- err:
			default:
			}
			return
		}
	}
}

// readByte returns the next byte or an error when the deadline passes.
func (t *timeoutReader) readByte(deadline time.Time) (byte, error) {
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return 0, errTimeout
	}
	select {
	case b := <-t.rd:
		return b, nil
	case err := <-t.err:
		return 0, err
	case <-time.After(remaining):
		return 0, errTimeout
	}
}

// Send uploads the given files, performing the ZRINIT handshake first.
func Send(w io.Writer, r io.Reader, files []string, progress ProgressFunc) error {
	s := &Sender{w: w, r: newTimeoutReader(r), zf1: ZF1_ZMCLOB | ZF1_ZMNEW}
	if err := s.handshake(); err != nil {
		return err
	}
	for _, f := range files {
		if err := s.sendOne(f, progress); err != nil {
			return err
		}
	}
	return s.finish()
}

// --- output helpers -------------------------------------------------------

func (s *Sender) put(b byte) { s.buf = append(s.buf, b) }

// putEsc escapes a byte for the binary frame body.
func (s *Sender) putEsc(b byte) {
	switch {
	case b == ZDLE:
		s.put(ZDLE)
		s.put(ZDLEE)
	case b == 0x7F:
		s.put(ZDLE)
		s.put(ZRUB0)
	case b == 0xFF:
		s.put(ZDLE)
		s.put(ZRUB1)
	case s.escCtrl && b < 0x20:
		s.put(ZDLE)
		s.put(b ^ 0x40)
	default:
		s.put(b)
	}
}

func (s *Sender) flush() error {
	if len(s.buf) == 0 {
		return nil
	}
	_, err := s.w.Write(s.buf)
	s.buf = s.buf[:0]
	return err
}

// hexDigit renders a nibble as lowercase hex (lrzsz uses zputhex).
func hexDigit(v byte) byte {
	const d = "0123456789abcdef"
	return d[v&0x0F]
}

// sendHexHeader writes a ZHEX header frame.
func (s *Sender) sendHexHeader(typ byte, hdr [4]byte) error {
	s.put(ZPAD)
	s.put(ZPAD)
	s.put(ZDLE)
	s.put(ZHEX)
	s.put(hexDigit(typ >> 4))
	s.put(hexDigit(typ))

	crc := crc16Update(typ, 0)
	for i := 0; i < 4; i++ {
		s.put(hexDigit(hdr[i] >> 4))
		s.put(hexDigit(hdr[i]))
		crc = crc16Update(hdr[i], crc)
	}
	crc = crc16Update(0, crc16Update(0, crc))
	hi := byte(crc >> 8)
	lo := byte(crc)
	s.put(hexDigit(hi >> 4))
	s.put(hexDigit(hi))
	s.put(hexDigit(lo >> 4))
	s.put(hexDigit(lo))

	s.put('\r')
	s.put('\n' | 0x80)
	if typ != ZFIN && typ != ZACK {
		s.put(0x11) // XON
	}
	return s.flush()
}

// sendBinHeader writes a ZBIN header frame.
func (s *Sender) sendBinHeader(typ byte, hdr [4]byte) error {
	s.put(ZPAD)
	s.put(ZDLE)
	s.put(ZBIN)
	s.putEsc(typ)
	crc := crc16Update(typ, 0)
	for i := 0; i < 4; i++ {
		s.putEsc(hdr[i])
		crc = crc16Update(hdr[i], crc)
	}
	crc = crc16Update(0, crc16Update(0, crc))
	s.putEsc(byte(crc >> 8))
	s.putEsc(byte(crc))
	return s.flush()
}

// sendData writes one data subpacket ending with the given frame-end code.
func (s *Sender) sendData(data []byte, frameEnd byte) error {
	s.put(ZPAD)
	s.put(ZDLE)
	s.put(ZBIN)
	s.putEsc(ZDATA)
	crc := crc16Update(ZDATA, 0)
	for i := 0; i < 4; i++ {
		s.putEsc(0)
		crc = crc16Update(0, crc)
	}
	for _, b := range data {
		s.putEsc(b)
		crc = crc16Update(b, crc)
	}
	crc = crc16Update(0, crc16Update(0, crc))
	s.putEsc(byte(crc >> 8))
	s.putEsc(byte(crc))
	s.put(ZDLE)
	s.put(frameEnd)
	return s.flush()
}

// --- input helpers -------------------------------------------------------

var errTimeout = errors.New("等待接收方响应超时")

// readHeader finds and decodes the next ZMODEM header frame.
func (s *Sender) readHeader(timeout time.Duration) (byte, [4]byte, error) {
	var hdr [4]byte
	deadline := time.Now().Add(timeout)
	for {
		b, err := s.r.readByte(deadline)
		if err != nil {
			return 0, hdr, err
		}
		if b != ZPAD {
			continue
		}
		// Consume up to two more padding bytes, then expect ZDLE.
		for i := 0; i < 2; i++ {
			nb, err := s.r.readByte(deadline)
			if err != nil {
				return 0, hdr, err
			}
			if nb == ZPAD {
				continue
			}
			if nb != ZDLE {
				break
			}
			frame, err := s.r.readByte(deadline)
			if err != nil {
				return 0, hdr, err
			}
			switch frame {
			case ZHEX:
				return s.decodeHex(deadline)
			case ZBIN:
				return s.decodeBin(deadline)
			case ZBIN32:
				return s.decodeBin32(deadline)
			}
			break
		}
	}
}

func (s *Sender) decodeHex(deadline time.Time) (byte, [4]byte, error) {
	var hdr [4]byte
	readHex := func() (byte, error) {
		hi, err := s.r.readByte(deadline)
		if err != nil {
			return 0, err
		}
		lo, err := s.r.readByte(deadline)
		if err != nil {
			return 0, err
		}
		return hexVal(hi)<<4 | hexVal(lo), nil
	}
	typ, err := readHex()
	if err != nil {
		return 0, hdr, err
	}
	for i := 0; i < 4; i++ {
		v, err := readHex()
		if err != nil {
			return 0, hdr, err
		}
		hdr[i] = v
	}
	// CRC (unchecked: we trust the local link, same as a pass-through terminal).
	if _, err := s.r.readByte(deadline); err != nil {
		return 0, hdr, err
	}
	if _, err := s.r.readByte(deadline); err != nil {
		return 0, hdr, err
	}
	return typ, hdr, nil
}

func (s *Sender) decodeBin(deadline time.Time) (byte, [4]byte, error) {
	var hdr [4]byte
	next := func() (byte, error) {
		b, err := s.r.readByte(deadline)
		if err != nil {
			return 0, err
		}
		if b == ZDLE {
			e, err := s.r.readByte(deadline)
			if err != nil {
				return 0, err
			}
			if e == ZDLEE {
				return ZDLE, nil
			}
			return e ^ 0x40, nil
		}
		return b, nil
	}
	typ, err := next()
	if err != nil {
		return 0, hdr, err
	}
	for i := 0; i < 4; i++ {
		v, err := next()
		if err != nil {
			return 0, hdr, err
		}
		hdr[i] = v
	}
	if _, err := next(); err != nil {
		return 0, hdr, err
	}
	if _, err := next(); err != nil {
		return 0, hdr, err
	}
	return typ, hdr, nil
}

func (s *Sender) decodeBin32(deadline time.Time) (byte, [4]byte, error) {
	typ, hdr, err := s.decodeBin(deadline)
	if err != nil {
		return 0, hdr, err
	}
	// decodeBin consumed a 16-bit CRC; a CRC32 frame has two more bytes.
	for i := 0; i < 2; i++ {
		if _, err := s.r.readByte(deadline); err != nil {
			return 0, hdr, err
		}
	}
	return typ, hdr, nil
}

func hexVal(b byte) byte {
	switch {
	case b >= '0' && b <= '9':
		return b - '0'
	case b >= 'a' && b <= 'f':
		return b - 'a' + 10
	case b >= 'A' && b <= 'F':
		return b - 'A' + 10
	}
	return 0
}

// --- protocol flow -------------------------------------------------------

// handshake sends ZRQINIT and waits for the receiver's ZRINIT.
func (s *Sender) handshake() error {
	// Announce we want to send. lrzsz sends ZRQINIT with zeros and then waits
	// for ZRINIT; `rz` is already listening so one announcement is enough.
	if err := s.sendHexHeader(ZRQINIT, [4]byte{}); err != nil {
		return err
	}
	// Keep the handshake short: when `rz` is not running the terminal
	// is just a shell, and the user should be told within seconds instead of
	// waiting on a minute-long timeout.
	perTry := 4 * time.Second
	for attempt := 0; attempt < 2; attempt++ {
		typ, hdr, err := s.readHeader(perTry)
		if err != nil {
			if attempt == 0 {
				_ = s.sendHexHeader(ZRQINIT, [4]byte{})
				continue
			}
			return fmt.Errorf("接收方没有响应 ZMODEM 请求（请在远端先运行 rz）")
		}
		if typ == ZRINIT || typ == ZCHALLENGE || typ == ZACK {
			flags := hdr[2]
			s.canCRC32 = flags&0x20 != 0
			s.escCtrl = flags&0x10 != 0
			s.zf1 = hdr[3]
			if s.zf1 == 0 {
				s.zf1 = ZF1_ZMCLOB | ZF1_ZMNEW
			}
			s.receiverOK = true
			return nil
		}
	}
	return errors.New("接收方没有进入 ZMODEM 接收模式（请先在远端执行 rz）")
}

// sendOne uploads a single file.
func (s *Sender) sendOne(path string, progress ProgressFunc) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("读取文件失败: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.IsDir() {
		return fmt.Errorf("暂不支持上传目录: %s", path)
	}
	name := filepath.Base(path)
	info := fmt.Sprintf("%s\x00%d %d 0%o\x00", name, st.Size(), st.ModTime().Unix(), st.Mode().Perm())

	for attempt := 0; attempt < 5; attempt++ {
		var hdr [4]byte
		hdr[0] = ZCBIN
		hdr[1] = s.zf1
		hdr[2] = ZF2_ZCRCW
		hdr[3] = 0
		if err := s.sendHexHeader(ZFILE, hdr); err != nil {
			return err
		}
		if err := s.sendData([]byte(info), ZCRCW); err != nil {
			return err
		}

		typ, rh, err := s.readHeader(30 * time.Second)
		if err != nil {
			return fmt.Errorf("等待接收方确认文件名超时: %w", err)
		}
		switch typ {
		case ZRPOS:
			offset := int64(rh[0])<<24 | int64(rh[1])<<16 | int64(rh[2])<<8 | int64(rh[3])
			if err := s.sendFileData(f, offset, st.Size(), name, progress); err != nil {
				return err
			}
			// After ZEOF the receiver replies ZRINIT (ready for next file).
			final, _, err := s.readHeader(120 * time.Second)
			if err != nil {
				return fmt.Errorf("等待接收方校验文件超时: %w", err)
			}
			switch final {
			case ZRINIT, ZACK:
				return nil
			case ZSKIP:
				return fmt.Errorf("接收方跳过文件 %s", name)
			}
			continue
		case ZSKIP:
			return fmt.Errorf("接收方跳过文件 %s", name)
		case ZRINIT:
			continue
		default:
			continue
		}
	}
	return fmt.Errorf("文件 %s 传输失败（接收方多次拒绝）", name)
}

// sendFileData streams the file body in 1024-byte subpackets, then ZEOF.
func (s *Sender) sendFileData(f *os.File, offset, size int64, name string, progress ProgressFunc) error {
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
	}
	sent := offset
	buf := make([]byte, maxDataLen)
	for sent < size {
		n, err := f.Read(buf)
		if n > 0 {
			end := byte(ZCRCG)
			if sent+int64(n) >= size {
				end = ZCRCE
			}
			if err := s.sendData(buf[:n], end); err != nil {
				return err
			}
			sent += int64(n)
			if progress != nil {
				progress(name, sent, size)
			}
		}
		if err != nil && err != io.EOF {
			return err
		}
		if n == 0 {
			break
		}
	}
	var hdr [4]byte
	hdr[0] = byte(sent >> 24)
	hdr[1] = byte(sent >> 16)
	hdr[2] = byte(sent >> 8)
	hdr[3] = byte(sent)
	return s.sendHexHeader(ZEOF, hdr)
}

// finish sends ZFIN and expects the receiver's "OO".
func (s *Sender) finish() error {
	if err := s.sendHexHeader(ZFIN, [4]byte{}); err != nil {
		return err
	}
	// The receiver answers with "OO" (two 'O' characters) or ZFIN.
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := s.r.readByte(deadline)
		if err != nil {
			return nil // no ack is acceptable; the files already transferred
		}
		if b == 'O' {
			return nil
		}
	}
}
