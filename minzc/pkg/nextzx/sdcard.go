package nextzx

// The SD card on the Next's SPI port (ports $E7 and $EB), as an SDHC card in
// SPI mode, backed by a card image.
//
// SPI master (zxnext.vhd "SPI MASTER" and serial/spi_master.vhd): port $E7
// selects the slave (bit 0 low: SD card 0, bit 1 low: SD card 1, $FB/$F7 the
// Raspberry Pi, $7F the flash in config mode only; any other value selects
// nothing). Each read or write of port $EB runs one 8-bit exchange: a write
// sends the byte written, a read sends $FF. The byte the card returned is
// latched and is what the NEXT read of $EB returns: a read returns the
// result of the previous exchange, not of the one it starts. With no slave
// selected MISO is high, so exchanges return $FF. The exchange takes 16 CPU
// clocks; the model completes it at once (the core makes the DMA wait for it,
// the CPU must space its accesses).
//
// The card answers the commands an SPI-mode host uses (SD Physical Layer
// Simplified Specification, "SPI Mode"): CMD0 GO_IDLE_STATE, CMD1, CMD8
// SEND_IF_COND (echoes the check pattern, voltage accepted), CMD9 SEND_CSD
// (CSD version 2.0 with C_SIZE from the image size), CMD10 SEND_CID
// (a synthetic identity), CMD12 STOP_TRANSMISSION, CMD13 SEND_STATUS,
// CMD16 SET_BLOCKLEN (512 only), CMD17/CMD18 READ_SINGLE/MULTIPLE_BLOCK,
// CMD24/CMD25 WRITE_BLOCK/WRITE_MULTIPLE_BLOCK, CMD55 APP_CMD, CMD58
// READ_OCR (CCS = 1: block addressing), CMD59 CRC_ON_OFF (accepted, CRCs
// are not checked), ACMD13, ACMD23, ACMD41 SD_SEND_OP_COND (the first one
// answers "idle", later ones "ready"). Other commands answer R1 "illegal
// command". Each response comes after one $FF byte (NCR = 1); a read block
// after one more $FF and the $FE start token, with a CRC-16 (CCITT) that is
// correct. Writes are accepted with data response $05 and one busy byte.
// UNVERIFIED: real cards answer after 1-8 bytes and stay busy longer; the
// drivers poll, so the shortest legal delays are used.
//
// The image is opened read-only and read sector by sector on demand. Writes
// go to an in-memory copy-on-write overlay unless the card was attached
// writable (then they go to the image file). Blocks past the image end read
// as zero and writes there are refused (R1 / data response "error").

import (
	"errors"
	"io"
	"os"
)

const sdBlock = 512

// SDImage is the storage behind the emulated card: a read-only source and,
// optionally, a writer for --sdcard-write.
type SDImage struct {
	r       io.ReaderAt
	w       io.WriterAt // nil: writes stay in the overlay
	size    int64
	overlay map[uint32][]byte
	closer  io.Closer
}

// NewSDImage wraps a source of size bytes. Writes go to an in-memory
// overlay (discarded with the image) unless w is not nil.
func NewSDImage(r io.ReaderAt, size int64, w io.WriterAt) *SDImage {
	return &SDImage{r: r, w: w, size: size &^ (sdBlock - 1), overlay: map[uint32][]byte{}}
}

// OpenSDImage opens a card image file: read-only (writes kept in memory and
// discarded) unless writable is set.
func OpenSDImage(path string, writable bool) (*SDImage, error) {
	flag := os.O_RDONLY
	if writable {
		flag = os.O_RDWR
	}
	f, err := os.OpenFile(path, flag, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if st.Size() < sdBlock {
		f.Close()
		return nil, errors.New(path + ": too small for a card image")
	}
	img := NewSDImage(f, st.Size(), nil)
	if writable {
		img.w = f
	}
	img.closer = f
	return img, nil
}

// Close releases the image file (the overlay is dropped).
func (s *SDImage) Close() error {
	s.overlay = map[uint32][]byte{}
	if s.closer != nil {
		c := s.closer
		s.closer = nil
		return c.Close()
	}
	return nil
}

// Size is the card capacity in bytes.
func (s *SDImage) Size() int64 { return s.size }

// Blocks is the card capacity in 512-byte blocks.
func (s *SDImage) Blocks() uint32 { return uint32(s.size / sdBlock) }

// ReadAt reads the card as the emulated system sees it (overlay included).
func (s *SDImage) ReadAt(p []byte, off int64) (int, error) {
	n := 0
	for n < len(p) {
		o := off + int64(n)
		if o >= s.size {
			return n, io.EOF
		}
		var blk [sdBlock]byte
		if err := s.readBlock(uint32(o/sdBlock), blk[:]); err != nil {
			return n, err
		}
		n += copy(p[n:], blk[o%sdBlock:])
	}
	return n, nil
}

func (s *SDImage) readBlock(lba uint32, dst []byte) error {
	if b, ok := s.overlay[lba]; ok {
		copy(dst, b)
		return nil
	}
	off := int64(lba) * sdBlock
	if off+sdBlock > s.size {
		for i := range dst[:sdBlock] {
			dst[i] = 0
		}
		return errors.New("block past the end of the card")
	}
	_, err := s.r.ReadAt(dst[:sdBlock], off)
	return err
}

func (s *SDImage) writeBlock(lba uint32, src []byte) error {
	off := int64(lba) * sdBlock
	if off+sdBlock > s.size {
		return errors.New("block past the end of the card")
	}
	if s.w != nil {
		_, err := s.w.WriteAt(src[:sdBlock], off)
		return err
	}
	s.overlay[lba] = append([]byte(nil), src[:sdBlock]...)
	return nil
}

// Dirty is the number of blocks written to the overlay.
func (s *SDImage) Dirty() int { return len(s.overlay) }

// sdCard is the SPI-mode protocol state of one card.
type sdCard struct {
	img     *SDImage
	idle    bool // in idle state (after CMD0, until ACMD41 succeeds)
	app     bool // the previous command was CMD55
	acmd41  int  // ACMD41 calls since CMD0
	cmd     [6]byte
	ncmd    int
	out     []byte // bytes queued for MISO
	readLBA uint32 // CMD18: next block
	reading bool   // CMD18 streaming
	// writes
	wMode  int // 0 none, 1 CMD24 waiting for token, 2 CMD25 waiting for token
	wLBA   uint32
	wBuf   []byte
	wNeed  int // data bytes + 2 CRC still expected; 0: waiting for a token
	Reads  int // blocks read (statistics)
	Writes int // blocks written
	Errors int // commands answered with an error
}

func newSDCard(img *SDImage) *sdCard { return &sdCard{img: img, idle: true} }

// exchange is one SPI byte: the host sends in, the card returns a byte.
func (c *sdCard) exchange(in byte) byte {
	out := byte(0xFF)
	if len(c.out) > 0 {
		out, c.out = c.out[0], c.out[1:]
	}
	switch {
	case c.wMode != 0:
		c.writeByte(in)
	case c.ncmd > 0:
		c.cmd[c.ncmd] = in
		c.ncmd++
		if c.ncmd == 6 {
			c.ncmd = 0
			c.command()
		}
	case in&0xC0 == 0x40: // start of a command frame
		if !c.reading {
			c.out = nil // a new command abandons what was left of the last answer
		}
		c.cmd[0] = in
		c.ncmd = 1
	}
	if c.reading && len(c.out) == 0 {
		c.queueBlock(c.readLBA)
		c.readLBA++
	}
	return out
}

// deselect ends a frame in progress (chip select raised).
func (c *sdCard) deselect() { c.ncmd = 0 }

func (c *sdCard) r1() byte {
	if c.idle {
		return 0x01
	}
	return 0x00
}

func (c *sdCard) respond(b ...byte) { c.out = append([]byte{0xFF}, b...) }

func (c *sdCard) command() {
	idx := c.cmd[0] & 0x3F
	arg := uint32(c.cmd[1])<<24 | uint32(c.cmd[2])<<16 | uint32(c.cmd[3])<<8 | uint32(c.cmd[4])
	app := c.app
	c.app = false
	if c.reading {
		if idx != 12 {
			return // only STOP_TRANSMISSION is heard while streaming
		}
		c.reading = false
		c.out = nil
		// CMD12: a stuff byte, R1, one busy byte
		c.out = []byte{0xFF, c.r1(), 0x00}
		return
	}
	if app {
		switch idx {
		case 41:
			c.acmd41++
			if c.acmd41 >= 2 {
				c.idle = false
			}
			c.respond(c.r1())
			return
		case 13: // SD_STATUS: R2 then a 64-byte block of zeros
			c.respond(c.r1(), 0x00)
			c.out = append(c.out, 0xFF, 0xFE)
			c.out = append(c.out, make([]byte, 64)...)
			crc := crc16(make([]byte, 64))
			c.out = append(c.out, byte(crc>>8), byte(crc))
			return
		case 23, 22, 42, 51:
			c.respond(c.r1())
			return
		}
	}
	switch idx {
	case 0:
		c.idle, c.acmd41, c.reading, c.wMode = true, 0, false, 0
		c.respond(0x01)
	case 1:
		c.idle = false
		c.respond(c.r1())
	case 8:
		c.respond(c.r1(), 0x00, 0x00, byte(arg>>8)&0x0F, byte(arg))
	case 9:
		c.respondData(c.csd())
	case 10:
		c.respondData(sdCID())
	case 12:
		c.respond(c.r1(), 0x00)
	case 13:
		c.respond(c.r1(), 0x00)
	case 16:
		if arg != sdBlock {
			c.Errors++
			c.respond(c.r1() | 0x40) // parameter error
			return
		}
		c.respond(c.r1())
	case 17, 18:
		if arg >= c.img.Blocks() {
			c.Errors++
			c.respond(c.r1() | 0x40) // address out of range: parameter error
			return
		}
		c.respond(c.r1())
		c.queueBlock(arg)
		if idx == 18 {
			c.reading, c.readLBA = true, arg+1
		}
	case 24, 25:
		if arg >= c.img.Blocks() {
			c.Errors++
			c.respond(c.r1() | 0x40)
			return
		}
		c.respond(c.r1())
		c.wMode, c.wLBA, c.wNeed = 1, arg, 0
		if idx == 25 {
			c.wMode = 2
		}
	case 55:
		c.app = true
		c.respond(c.r1())
	case 58:
		c.respond(c.r1(), 0xC0, 0xFF, 0x80, 0x00) // power-up done, CCS = 1, 2.7-3.6 V
	case 59:
		c.respond(c.r1())
	default:
		c.Errors++
		c.respond(c.r1() | 0x04) // illegal command
	}
}

// queueBlock appends a start token, the block and its CRC to the output.
func (c *sdCard) queueBlock(lba uint32) {
	var blk [sdBlock]byte
	if lba >= c.img.Blocks() || c.img.readBlock(lba, blk[:]) != nil {
		c.Errors++
		c.reading = false
		c.out = append(c.out, 0xFF, 0x08) // data error token: out of range
		return
	}
	c.Reads++
	crc := crc16(blk[:])
	c.out = append(c.out, 0xFF, 0xFE)
	c.out = append(c.out, blk[:]...)
	c.out = append(c.out, byte(crc>>8), byte(crc))
}

func (c *sdCard) respondData(d []byte) {
	c.respond(c.r1())
	crc := crc16(d)
	c.out = append(c.out, 0xFF, 0xFE)
	c.out = append(c.out, d...)
	c.out = append(c.out, byte(crc>>8), byte(crc))
}

func (c *sdCard) writeByte(in byte) {
	if c.wNeed == 0 {
		switch {
		case in == 0xFE && c.wMode == 1, in == 0xFC && c.wMode == 2:
			c.wNeed = sdBlock + 2
			c.wBuf = c.wBuf[:0]
		case in == 0xFD && c.wMode == 2: // stop tran: one busy byte
			c.wMode = 0
			c.out = append(c.out, 0xFF, 0x00)
		case in&0xC0 == 0x40 && c.wMode == 2:
			// a command while waiting for a token: leave write mode and parse it
			c.wMode = 0
			c.cmd[0] = in
			c.ncmd = 1
		}
		return
	}
	c.wBuf = append(c.wBuf, in)
	c.wNeed--
	if c.wNeed > 0 {
		return
	}
	resp := byte(0x05) // data accepted
	if err := c.img.writeBlock(c.wLBA, c.wBuf); err != nil {
		resp = 0x0D // write error
		c.Errors++
	} else {
		c.Writes++
	}
	c.out = append(c.out, resp, 0x00) // data response, one busy byte
	if c.wMode == 1 {
		c.wMode = 0
	} else {
		c.wLBA++
	}
}

// csd builds a CSD version 2.0 register for the image size.
func (c *sdCard) csd() []byte {
	cs := c.img.Blocks()/1024 - 1 // C_SIZE: capacity = (C_SIZE+1) * 512 KB
	if c.img.Blocks() < 1024 {
		cs = 0
	}
	d := []byte{0x40, 0x0E, 0x00, 0x32, 0x5B, 0x59, 0x00,
		byte(cs >> 16 & 0x3F), byte(cs >> 8), byte(cs),
		0x7F, 0x80, 0x0A, 0x40, 0x00, 0x00}
	d[15] = crc7(d[:15])<<1 | 1
	return d
}

// sdCID is a synthetic card identity (manufacturer 0, OEM "MZ", name "MZXSD").
func sdCID() []byte {
	d := []byte{0x00, 'M', 'Z', 'M', 'Z', 'X', 'S', 'D', 0x10, 0, 0, 0, 1, 0x01, 0x4C, 0}
	d[15] = crc7(d[:15])<<1 | 1
	return d
}

func crc7(b []byte) byte {
	var crc byte
	for _, v := range b {
		for i := 7; i >= 0; i-- {
			bit := (v>>uint(i))&1 ^ crc>>6&1
			crc = crc << 1 & 0x7F
			if bit != 0 {
				crc ^= 0x09
			}
		}
	}
	return crc
}

func crc16(b []byte) uint16 {
	var crc uint16
	for _, v := range b {
		crc ^= uint16(v) << 8
		for i := 0; i < 8; i++ {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}

// spiState is the SPI master: the chip-select latch and the received byte.
type spiState struct {
	cs   byte // port $E7 latch
	miso byte // result of the last exchange (what $EB reads)
}

// AttachSDCard inserts a card image as SD card 0 (SPI). The machine owns the
// image from then on and closes it in Close.
func (m *Machine) AttachSDCard(img *SDImage) {
	if m.card != nil && m.card.img != img {
		m.card.img.Close()
	}
	m.card = newSDCard(img)
}

// SDCard returns the attached card image, or nil.
func (m *Machine) SDCard() *SDImage {
	if m.card == nil {
		return nil
	}
	return m.card.img
}

func (m *Machine) spiSelected() *sdCard {
	// zxnext.vhd: a write with bits 1-0 = 10 selects sd0 (01: sd1), swapped
	// by NextReg $0A bit 5. Card 1 is never present here.
	swap := m.Regs[0x0A]&0x20 != 0
	switch m.spi.cs & 3 {
	case 2:
		if !swap {
			return m.card
		}
	case 1:
		if swap {
			return m.card
		}
	}
	return nil
}

func (m *Machine) outE7(v byte) {
	if c := m.spiSelected(); c != nil {
		c.deselect()
	}
	switch {
	case v&3 == 2 || v&3 == 1:
		m.spi.cs = 0xFC | v&3
	case v == 0xFB || v == 0xF7:
		m.spi.cs = v
	default:
		m.spi.cs = 0xFF
	}
}

func (m *Machine) spiExchange(in byte) {
	if c := m.spiSelected(); c != nil && c.img != nil {
		m.spi.miso = c.exchange(in)
		return
	}
	m.spi.miso = 0xFF
}

func (m *Machine) inEB() byte {
	v := m.spi.miso
	m.spiExchange(0xFF)
	return v
}
