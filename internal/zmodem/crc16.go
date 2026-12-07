package zmodem

// CRC16 used by ZMODEM, matching lrzsz's updcrc() with its crctab:
//
//	updcrc(cp, crc) = crctab[((crc >> 8) & 255)] ^ ((crc & 0x00ffffff) << 8) ^ cp
//
// This is CRC-16/CCITT (poly 0x1021) with a 16-bit register. We compute the
// table lazily instead of hard-coding 256 entries; the result is identical.

var crc16Table [256]uint16
var crc16Ready bool

func initCRC16() {
	for i := 0; i < 256; i++ {
		crc := uint16(i) << 8
		for b := 0; b < 8; b++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
		crc16Table[i] = crc
	}
	crc16Ready = true
}

// crc16Update advances the CRC with one byte.
func crc16Update(b byte, crc uint16) uint16 {
	if !crc16Ready {
		initCRC16()
	}
	return crc16Table[byte(crc>>8)] ^ crc<<8 ^ uint16(b)
}
