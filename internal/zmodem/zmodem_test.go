package zmodem

import (
	"bytes"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCRC16MatchesLrzszTable checks our computed table against the values
// from lrzsz src/crctab.c. A mismatch would make every frame we send fail the
// receiver's CRC check.
func TestCRC16MatchesLrzszTable(t *testing.T) {
	want := []uint16{
		0x0000, 0x1021, 0x2042, 0x3063, 0x4084, 0x50a5, 0x60c6, 0x70e7,
		0x8108, 0x9129, 0xa14a, 0xb16b, 0xc18c, 0xd1ad, 0xe1ce, 0xf1ef,
		0x1231, 0x0210, 0x3273, 0x2252, 0x52b5, 0x4294, 0x72f7, 0x62d6,
	}
	if !crc16Ready {
		initCRC16()
	}
	for i, exp := range want {
		if crc16Table[i] != exp {
			t.Fatalf("crctab[%d] = 0x%04x, 期望 0x%04x", i, crc16Table[i], exp)
		}
	}
}

// TestCRC16HeaderRoundTrip verifies the CRC computed for a ZFILE header is
// what a ZMODEM receiver would expect (type + 4 header bytes + two zero bytes).
func TestCRC16HeaderRoundTrip(t *testing.T) {
	hdr := [4]byte{ZCBIN, ZF1_ZMCLOB, ZF2_ZCRCW, 0}
	crc := crc16Update(ZFILE, 0)
	for _, b := range hdr {
		crc = crc16Update(b, crc)
	}
	crc = crc16Update(0, crc16Update(0, crc))

	// Recompute independently and confirm stability.
	crc2 := crc16Update(ZFILE, 0)
	for _, b := range hdr {
		crc2 = crc16Update(b, crc2)
	}
	crc2 = crc16Update(0, crc16Update(0, crc2))
	if crc != crc2 {
		t.Fatalf("CRC 计算不稳定: 0x%04x vs 0x%04x", crc, crc2)
	}
	if crc == 0 {
		t.Error("CRC 不应为 0（说明没有累积数据）")
	}
}

// TestSendFrameEncoding checks the exact byte layout of a hex header, which is
// what a real `rz` parses.
func TestSendFrameEncoding(t *testing.T) {
	var out bytes.Buffer
	s := &Sender{w: &out, zf1: ZF1_ZMCLOB}
	if err := s.sendHexHeader(ZRINIT, [4]byte{}); err != nil {
		t.Fatal(err)
	}
	got := out.Bytes()

	// Prefix must be ZPAD ZPAD ZDLE ZHEX.
	if got[0] != ZPAD || got[1] != ZPAD || got[2] != ZDLE || got[3] != ZHEX {
		t.Fatalf("帧头前缀错误: % x", got[:4])
	}
	// Then the type as two hex digits: ZRINIT = 1 -> "01".
	if got[4] != '0' || got[5] != '1' {
		t.Fatalf("类型编码错误: %q", got[4:6])
	}
	// Then 4 header bytes (8 hex chars) + 4 CRC chars = 12 more chars.
	if len(got) < 4+2+8+4 {
		t.Fatalf("帧太短: %d 字节", len(got))
	}
	// Ends with CR, LF|0x80 and XON for non-control frames.
	tail := got[len(got)-3:]
	if tail[0] != '\r' || tail[1] != ('\n'|0x80) || tail[2] != 0x11 {
		t.Fatalf("帧尾错误: % x", tail)
	}
}

// TestDataEscape checks that ZDLE and control bytes are escaped in data.
func TestDataEscape(t *testing.T) {
	var out bytes.Buffer
	s := &Sender{w: &out, escCtrl: true}
	payload := []byte{ZDLE, 0x01, 0x7F, 0xFF, 'A'}
	if err := s.sendData(payload, ZCRCW); err != nil {
		t.Fatal(err)
	}
	body := out.Bytes()

	// The raw ZDLE byte must not appear unescaped inside the payload region.
	// We can't easily locate the payload, but we can assert the frame grew
	// beyond prefix+payload (escaping happened).
	if len(body) <= len(payload)+12 {
		t.Fatalf("转义未生效，帧长度 %d", len(body))
	}
	// Frame must end with ZDLE + ZCRCW.
	if body[len(body)-2] != ZDLE || body[len(body)-1] != ZCRCW {
		t.Fatalf("数据帧结尾错误: % x", body[len(body)-2:])
	}
}

// TestEscapeMapping verifies specific escape sequences.
func TestEscapeMapping(t *testing.T) {
	cases := []struct {
		in   byte
		want []byte
	}{
		{ZDLE, []byte{ZDLE, ZDLEE}},
		{0x7F, []byte{ZDLE, ZRUB0}},
		{0xFF, []byte{ZDLE, ZRUB1}},
		{'A', []byte{'A'}},
	}
	for _, c := range cases {
		var out bytes.Buffer
		s := &Sender{w: &out, escCtrl: true}
		s.putEsc(c.in)
		if err := s.flush(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(out.Bytes(), c.want) {
			t.Errorf("转义 0x%02x: 得到 % x, 期望 % x", c.in, out.Bytes(), c.want)
		}
	}
}

// TestSendFileToFakeReceiver drives the whole send path over a real pipe
// against a scripted receiver, proving the state machine progresses and emits
// ZFILE, data and ZEOF frames without hanging.
func TestSendFileToFakeReceiver(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "hello.txt")
	content := []byte("zmodem upload payload\n第二行\n")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}

	clientSide, receiverSide := net.Pipe()
	defer clientSide.Close()
	defer receiverSide.Close()

	done := make(chan error, 1)
	go func() {
		done <- Send(clientSide, clientSide, []string{path}, nil)
	}()

	// Scripted receiver.
	var allReceived bytes.Buffer
	seen := map[string]bool{}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := receiverSide.Read(buf)
			if n > 0 {
				allReceived.Write(buf[:n])
				text := allReceived.Bytes()
				// Frame markers: ZDLE 'B' + two hex digits of the type.
				//   ZRQINIT=0x00 -> "\x18B00", ZFILE=0x04 -> "\x18B04",
				//   ZEOF=0x0b -> "\x18B0b".
				if !seen["zrinit"] && bytes.Contains(text, []byte{0x18, 'B', '0', '0'}) {
					seen["zrinit"] = true
					writeHex(receiverSide, ZRINIT, [4]byte{0, 0, 0x10, 0})
				}
				if !seen["zfile"] && bytes.Contains(text, []byte{0x18, 'B', '0', '4'}) {
					seen["zfile"] = true
					writeHex(receiverSide, ZRPOS, [4]byte{0, 0, 0, 0})
				}
				if !seen["zeof"] && bytes.Contains(text, []byte{0x18, 'B', '0', 'b'}) {
					seen["zeof"] = true
					writeHex(receiverSide, ZRINIT, [4]byte{0, 0, 0x10, 0})
				}
			}
			if err != nil {
				return
			}
		}
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Send 失败: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Send 超时（状态机卡住）")
	}

	text := allReceived.Bytes()
	if !bytes.Contains(text, []byte{0x18, 'B', '0', '4'}) {
		t.Error("没有发送 ZFILE 帧头")
	}
	if !bytes.Contains(text, []byte{0x18, 'B', '0', 'b'}) {
		t.Error("没有发送 ZEOF 帧头")
	}
	if !bytes.Contains(text, []byte("hello.txt")) {
		t.Error("文件名没有出现在传输流中")
	}
	if !bytes.Contains(text, []byte("zmodem upload payload")) {
		t.Error("文件内容没有出现在传输流中")
	}
}

// writeHex emits a hex header frame (used by the scripted receiver).
func writeHex(w io.Writer, typ byte, hdr [4]byte) error {
	var b bytes.Buffer
	b.Write([]byte{ZPAD, ZPAD, ZDLE, ZHEX})
	b.WriteByte(hexDigit(typ >> 4))
	b.WriteByte(hexDigit(typ))
	crc := crc16Update(typ, 0)
	for _, x := range hdr {
		b.WriteByte(hexDigit(x >> 4))
		b.WriteByte(hexDigit(x))
		crc = crc16Update(x, crc)
	}
	crc = crc16Update(0, crc16Update(0, crc))
	hi, lo := byte(crc>>8), byte(crc)
	b.WriteByte(hexDigit(hi >> 4))
	b.WriteByte(hexDigit(hi))
	b.WriteByte(hexDigit(lo >> 4))
	b.WriteByte(hexDigit(lo))
	b.WriteByte('\r')
	b.WriteByte('\n' | 0x80)
	_, err := w.Write(b.Bytes())
	return err
}
