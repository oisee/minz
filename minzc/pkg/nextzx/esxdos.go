package nextzx

// esxDOS / NextZXOS file traps for headless runs.
//
// When a file system is attached (AttachSD, a .nex that asks for its file
// handle, a dot command or a .snx) and slot 0 holds the ROM page, executing
// RST $08 is trapped:
// the byte after the RST is the call number, the call is carried out on the
// host and execution continues after that byte. Errors return with carry set
// and the error code in A; success clears carry. File names and buffers are
// at IX, or at HL while a dot command runs (the document's rule for dot
// commands; dotsnx.go). Names are ASCIIZ, resolved inside the host
// directory: a leading '/' or a drive prefix "X:" refers to the SD root,
// and a name that leaves the directory (through "..", an absolute path or a
// symbolic link) is refused with EACCES. The directory is read-only unless
// writing was enabled.
//
// Calls (NextZXOS_and_esxDOS_APIs.pdf, tbblue docs/nextzxos, "The
// esxDOS-compatible API"):
//
//	$89 M_GETSETDRV  A=0: get the default drive -> A = letter<<3 (C: = $10);
//	                 A<>0: set it (bits 7-3) -> A with bits 2-0 cleared
//	$8D M_GETHANDLE  -> A = handle of the running dot command's file
//	$9A F_OPEN       A=drive (ignored), IX=name, B=mode -> A=handle
//	$9B F_CLOSE      A=handle -> A=0
//	$9D F_READ       A=handle, IX=buffer, BC=length -> BC=DE=read, HL=IX+BC
//	$9E F_WRITE      A=handle, IX=buffer, BC=length -> BC=written
//	$9F F_SEEK       A=handle, BCDE=offset, IXL=0 from start/1 forward/2 back
//	                 -> BCDE=position (clamped to 0 .. file size, no error)
//	$A0 F_FGETPOS    A=handle -> BCDE=position
//	$A1 F_FSTAT      A=handle, IX=11-byte buffer: '*', $81, attributes,
//	                 time (2), date (2) (written as 0), size (4, little-endian)
//
// Open modes (B): bit 0 read, bit 1 write, bits 3-2: 00 open existing,
// 10 open or create, 01 create new (fails if it exists), 11 create or
// truncate. Bit 6 (+3DOS header, DE = 8-byte buffer) is ignored. Handle 0
// exists only after a .snx was loaded (the snapshot file, read-only). EOF on
// read is not an error (BC < length). Error codes (A, carry set): 5 no such
// file, 6 I/O error, 7 invalid, 8 access denied, 12 too many files open,
// 13 bad file number, 16 is a directory, 18 already exists, 22 no such
// command (any other call number).
//
// Timing: a trapped call costs 21 T (RST + RET); a read or write of n bytes
// adds n / rate seconds of CPU time when a rate is set (SetSDRate), so
// streaming programs can be timed against a modelled card speed (esxDOS file
// reads on a real Next measured 437000-730000 bytes per second, by block
// size and card). The default rate is unlimited (no extra time). An active
// zxnDMA keeps running inside that time (dma.go dmaDuring): its bytes land at
// their own clocks and the clocks it holds the bus lengthen the call, as the
// firmware's code would be held on the machine. UNVERIFIED: the real per-call time of
// the firmware is not documented and not modelled. Registers the document
// lists as changed but gives no value for (AF, BC, DE, HL besides the
// results) are left as they were.

import (
	"errors"
	"io"
	iofs "io/fs"
	"os"
	"strings"
)

const (
	esxENOENT = 5
	esxEIO    = 6
	esxEINVAL = 7
	esxEACCES = 8
	esxENFILE = 12
	esxEBADF  = 13
	esxEISDIR = 16
	esxEEXIST = 18
	esxENOCMD = 22
)

type sdHandle struct {
	f    *os.File // host file, or nil for an in-memory file
	mem  []byte
	pos  int64
	read bool
	wr   bool
}

func (h *sdHandle) size() int64 {
	if h.f == nil {
		return int64(len(h.mem))
	}
	if st, err := h.f.Stat(); err == nil {
		return st.Size()
	}
	return 0
}

type fileSys struct {
	root     *os.Root // nil: no SD directory (only in-memory handles)
	writable bool
	rate     float64 // bytes per second, 0 = unlimited
	drive    byte    // default drive letter (0 = A), M_GETSETDRV
	h        [16]*sdHandle
	h0       *sdHandle // handle 0: the .snx file (dotsnx.go)
}

// AttachSD maps the esxDOS file calls to directory dir.
func (m *Machine) AttachSD(dir string, writable bool) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	fs := m.files()
	if fs.root != nil {
		fs.root.Close()
	}
	fs.root, fs.writable = r, writable
	return nil
}

// SetSDRate sets the modelled transfer rate in bytes per second (0 = unlimited).
func (m *Machine) SetSDRate(bytesPerSecond float64) { m.files().rate = bytesPerSecond }

// Close releases host files held by the machine and closes the UART
// devices that are io.Closers.
func (m *Machine) Close() {
	for i := range m.uart.ch {
		if c, ok := m.uart.ch[i].dev.(io.Closer); ok {
			c.Close()
		}
		m.uart.ch[i].dev = nil
	}
	if m.card != nil && m.card.img != nil {
		m.card.img.Close()
	}
	if m.fs == nil {
		return
	}
	for i, h := range m.fs.h {
		if h != nil && h.f != nil {
			h.f.Close()
		}
		m.fs.h[i] = nil
	}
	if m.fs.root != nil {
		m.fs.root.Close()
		m.fs.root = nil
	}
}

func (m *Machine) files() *fileSys {
	if m.fs == nil {
		m.fs = &fileSys{drive: 2} // C:
	}
	return m.fs
}

// openMem opens an in-memory read-only file at position pos and returns its
// handle number.
func (m *Machine) openMem(data []byte, pos int64) (byte, bool) {
	fs := m.files()
	for i := range fs.h {
		if fs.h[i] == nil {
			fs.h[i] = &sdHandle{mem: data, pos: pos, read: true}
			return byte(i + 1), true
		}
	}
	return 0, false
}

func (m *Machine) cstring(a uint16) string {
	var b []byte
	for i := 0; i < 255; i++ {
		c := m.read(a + uint16(i))
		if c == 0 {
			break
		}
		b = append(b, c)
	}
	return string(b)
}

// sdPath turns an esxDOS name into a name relative to the SD root, or "" if
// it cannot be one.
func sdPath(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if len(name) >= 2 && name[1] == ':' {
		name = name[2:]
	}
	name = strings.TrimLeft(name, "/")
	if name == "" {
		return ""
	}
	return name
}

// esxCall carries out the trapped RST $08 at PC.
func (m *Machine) esxCall() {
	c := m.CPU
	pc := c.PC()
	fn := m.read(pc + 1)
	c.SetPC(pc + 2)
	c.Tstates += 21
	fs := m.fs
	ok := func() { c.F &^= 1 }
	fail := func(code byte) { c.A = code; c.F |= 1 }
	slot := func() **sdHandle {
		if c.A == 0 {
			return &fs.h0
		}
		if int(c.A) > len(fs.h) {
			return nil
		}
		return &fs.h[c.A-1]
	}
	handle := func() *sdHandle {
		if s := slot(); s != nil {
			return *s
		}
		return nil
	}
	// Addresses come in IX, or in HL while a dot command runs (dotsnx.go).
	addr := c.IX
	if m.dot != nil && m.dot.on {
		addr = c.HL
	}
	charge := func(n int) {
		if fs.rate > 0 && n > 0 {
			m.dmaDuring(int(float64(n) * m.timing.ClockHz * float64(m.Speed()) / fs.rate))
		}
	}
	switch fn {
	case 0x89: // M_GETSETDRV
		if c.A == 0 {
			c.A = fs.drive << 3
		} else {
			fs.drive = c.A >> 3
			c.A &^= 7
		}
		ok()
	case 0x8D: // M_GETHANDLE: the running dot command's file
		if m.dot == nil {
			fail(esxENOCMD)
			return
		}
		c.A = m.dot.handle
		ok()
	case 0x9A: // F_OPEN
		mode := c.B
		name := sdPath(m.cstring(addr()))
		if fs.root == nil || name == "" {
			fail(esxENOENT)
			return
		}
		wr := mode&2 != 0
		create := mode & 0x0C
		if (wr || create != 0) && !fs.writable {
			fail(esxEACCES)
			return
		}
		flag := os.O_RDONLY
		switch {
		case wr && mode&1 != 0:
			flag = os.O_RDWR
		case wr:
			flag = os.O_WRONLY
		}
		switch create {
		case 0x08:
			flag |= os.O_CREATE
		case 0x04:
			flag |= os.O_CREATE | os.O_EXCL
		case 0x0C:
			flag |= os.O_CREATE | os.O_TRUNC
		}
		free := -1
		for i := range fs.h {
			if fs.h[i] == nil {
				free = i
				break
			}
		}
		if free < 0 {
			fail(esxENFILE)
			return
		}
		f, err := fs.root.OpenFile(name, flag, 0o644)
		if err != nil {
			fail(esxErr(err))
			return
		}
		if st, err := f.Stat(); err == nil && st.IsDir() {
			f.Close()
			fail(esxEISDIR)
			return
		}
		fs.h[free] = &sdHandle{f: f, read: mode&1 != 0 || !wr, wr: wr}
		c.A = byte(free + 1)
		ok()
	case 0x9B: // F_CLOSE
		h := handle()
		if h == nil {
			fail(esxEBADF)
			return
		}
		if h.f != nil {
			h.f.Close()
		}
		*slot() = nil
		c.A = 0
		ok()
	case 0x9D, 0x9E: // F_READ, F_WRITE
		h := handle()
		if h == nil || (fn == 0x9D && !h.read) || (fn == 0x9E && !h.wr) {
			fail(esxEBADF)
			return
		}
		buf, n := addr(), int(c.BC())
		done := 0
		if fn == 0x9D {
			data := make([]byte, n)
			if h.f == nil {
				if h.pos < int64(len(h.mem)) {
					done = copy(data, h.mem[h.pos:])
				}
			} else {
				var err error
				done, err = h.f.ReadAt(data, h.pos)
				if err != nil && !errors.Is(err, io.EOF) {
					fail(esxEIO)
					return
				}
			}
			for i := 0; i < done; i++ {
				m.write(buf+uint16(i), data[i])
			}
		} else {
			data := make([]byte, n)
			for i := range data {
				data[i] = m.read(buf + uint16(i))
			}
			var err error
			done, err = h.f.WriteAt(data, h.pos)
			if err != nil {
				fail(esxEIO)
				return
			}
		}
		h.pos += int64(done)
		charge(done)
		c.SetBC(uint16(done))
		if fn == 0x9D {
			c.SetDE(uint16(done))
			c.SetHL(buf + uint16(done))
		}
		ok()
	case 0x9F: // F_SEEK
		h := handle()
		if h == nil {
			fail(esxEBADF)
			return
		}
		off := int64(c.BC())<<16 | int64(c.DE())
		switch byte(addr()) { // seek mode in IXL (L for dot commands)
		case 0:
			h.pos = off
		case 1:
			h.pos += off
		case 2:
			h.pos -= off
		default:
			fail(esxEINVAL)
			return
		}
		h.pos = max(0, min(h.pos, h.size()))
		c.SetBC(uint16(h.pos >> 16))
		c.SetDE(uint16(h.pos))
		ok()
	case 0xA0: // F_FGETPOS
		h := handle()
		if h == nil {
			fail(esxEBADF)
			return
		}
		c.SetBC(uint16(h.pos >> 16))
		c.SetDE(uint16(h.pos))
		ok()
	case 0xA1: // F_FSTAT
		h := handle()
		if h == nil {
			fail(esxEBADF)
			return
		}
		attr := byte(0x20)
		if !h.wr {
			attr |= 0x01
		}
		sz := h.size()
		st := []byte{'*', 0x81, attr, 0, 0, 0, 0, byte(sz), byte(sz >> 8), byte(sz >> 16), byte(sz >> 24)}
		for i, b := range st {
			m.write(addr()+uint16(i), b)
		}
		ok()
	default:
		fail(esxENOCMD)
	}
}

func esxErr(err error) byte {
	switch {
	case errors.Is(err, iofs.ErrNotExist):
		return esxENOENT
	case errors.Is(err, iofs.ErrExist):
		return esxEEXIST
	case errors.Is(err, iofs.ErrPermission):
		return esxEACCES
	}
	// os.Root reports a path that escapes the root as a plain error
	if strings.Contains(err.Error(), "escapes") || strings.Contains(err.Error(), "outside") {
		return esxEACCES
	}
	return esxEIO
}
