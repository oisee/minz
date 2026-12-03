package trdos

import (
	"bytes"
	"errors"
	"testing"
)

// ---- synthetic images ------------------------------------------------

func pattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7) ^ seed ^ byte(i>>8)
	}
	return b
}

// buildSCL makes an SCL container by hand (not through Disk.SCL).
func buildSCL(files []struct {
	name       string
	typ        byte
	start, len uint16
	data       []byte
}) []byte {
	out := append([]byte("SINCLAIR"), byte(len(files)))
	var body []byte
	for _, f := range files {
		n := PadName(f.name)
		secs := (len(f.data) + 255) / 256
		out = append(out, n[:]...)
		out = append(out, f.typ, byte(f.start), byte(f.start>>8), byte(f.len), byte(f.len>>8), byte(secs))
		pad := make([]byte, secs*256)
		copy(pad, f.data)
		body = append(body, pad...)
	}
	out = append(out, body...)
	var sum uint32
	for _, v := range out {
		sum += uint32(v)
	}
	return append(out, byte(sum), byte(sum>>8), byte(sum>>16), byte(sum>>24))
}

func testFiles() []struct {
	name       string
	typ        byte
	start, len uint16
	data       []byte
} {
	basic := []byte{0, 10, 5, 0, 0xF9, 0xC0, '0', 0x0D, 0x0D} // 10 RANDOMIZE USR 0
	basic = append(basic, 0x80, 0xAA, 10, 0)                  // autostart line 10
	return []struct {
		name       string
		typ        byte
		start, len uint16
		data       []byte
	}{
		{"boot", 'B', 9, 9, basic},
		{"code", 'C', 0x8000, 700, pattern(700, 0x11)},
		{"big", 'C', 0xC000, 16384, pattern(16384, 0x5A)},
	}
}

func TestSCLAndTRDCatalogue(t *testing.T) {
	files := testFiles()
	scl, err := FromBytes(buildSCL(files))
	if err != nil {
		t.Fatal(err)
	}
	// the same content written file by file onto a blank TRD
	trd := NewBlank("TEST")
	for _, f := range files {
		if _, err := trd.AddFile(f.name, f.typ, f.start, f.len, f.data); err != nil {
			t.Fatal(err)
		}
	}
	// round trip the TRD through raw bytes
	trd2, err := FromBytes(trd.Data)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []*Disk{scl, trd, trd2} {
		cat := d.Catalogue()
		if len(cat) != 3 || d.FileCount() != 3 {
			t.Fatalf("catalogue has %d entries, system sector says %d", len(cat), d.FileCount())
		}
		// files are laid out from track 1 sector 0, back to back
		wantLog := 16
		for i, f := range files {
			e := cat[i]
			if e.NameString() != f.name || e.Type != f.typ || e.Start != f.start || e.Length != f.len {
				t.Errorf("entry %d = %+v", i, e)
			}
			if e.Logical() != wantLog {
				t.Errorf("%s starts at logical %d, want %d", f.name, e.Logical(), wantLog)
			}
			if got := d.FileData(e)[:len(f.data)]; !bytes.Equal(got, f.data) {
				t.Errorf("%s data differs", f.name)
			}
			wantLog += int(e.Sectors)
		}
		if d.FirstFree() != wantLog {
			t.Errorf("first free = %d, want %d", d.FirstFree(), wantLog)
		}
		if d.FreeSectors() != 2544-(wantLog-16) {
			t.Errorf("free sectors = %d", d.FreeSectors())
		}
		if e, ok := d.FindName("code", 'C'); !ok || e.Index != 1 {
			t.Errorf("FindName code<C> = %+v %v", e, ok)
		}
		if _, ok := d.FindName("code", 'B'); ok {
			t.Error("found code<B>, which does not exist")
		}
		if e, ok := d.Find(PadName("big"), 0, 8); !ok || e.Index != 2 { // name only
			t.Error("Find by name only failed")
		}
		if l, ok := d.BasicAutostart(cat[0]); !ok || l != 10 {
			t.Errorf("autostart = %d %v", l, ok)
		}
		if d.Data[8*256+0xE7] != 0x10 || d.Data[8*256+0xE3] != 0x16 {
			t.Error("system sector id bytes wrong")
		}
	}
	if !bytes.Equal(scl.Data[:16*256*2], trd.Data[:16*256*2]) && scl.EntryAt(0) != trd.EntryAt(0) {
		t.Error("SCL import and file-by-file TRD disagree on the catalogue")
	}
	// SCL export gives back the container built by hand
	if !bytes.Equal(trd.SCL(), buildSCL(files)) {
		t.Error("SCL export differs from the hand-built container")
	}
}

func TestSectorsAndDelete(t *testing.T) {
	d := NewBlank("X")
	data := pattern(3*256, 3)
	if err := d.WriteSectors(100, data); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(d.Sectors(100, 3), data) {
		t.Error("sector round trip failed")
	}
	if !bytes.Equal(d.Sector(101), data[256:512]) {
		t.Error("single sector differs")
	}
	if d.Sector(2560) != nil || d.WriteSectors(2559, make([]byte, 512)) == nil {
		t.Error("access past the end of the disk was accepted")
	}
	if got := d.Sectors(2559, 2); len(got) != 512 {
		t.Error("reads past the end must be zero padded")
	}
	a, _ := d.AddFile("a", 'C', 1, 300, pattern(300, 1))
	b, _ := d.AddFile("b", 'C', 2, 300, pattern(300, 2))
	if _, err := d.AddFile("a", 'C', 1, 1, []byte{1}); err == nil {
		t.Error("duplicate name accepted")
	}
	free := d.FreeSectors()
	d.Delete(a.Index) // not the last file: marked, space not returned
	if !d.EntryAt(0).Deleted() || d.FreeSectors() != free || d.FileCount() != 2 {
		t.Error("deleting a middle file must only mark it")
	}
	d.Delete(b.Index) // last file: entry and space go away
	if d.FileCount() != 1 || d.FreeSectors() != free+2 || d.FirstFree() != b.Logical() {
		t.Error("deleting the last file must free its sectors")
	}
}

// ---- fake machine ------------------------------------------------------

type fake struct {
	mem                        [65536]byte
	pc, sp, af, bc, de, hl, iy uint16
	iff                        bool
	t                          int
	now                        int64
	outs                       []uint32
}

func (f *fake) PC() uint16            { return f.pc }
func (f *fake) SetPC(v uint16)        { f.pc = v }
func (f *fake) SP() uint16            { return f.sp }
func (f *fake) SetSP(v uint16)        { f.sp = v }
func (f *fake) AF() uint16            { return f.af }
func (f *fake) SetAF(v uint16)        { f.af = v }
func (f *fake) BC() uint16            { return f.bc }
func (f *fake) SetBC(v uint16)        { f.bc = v }
func (f *fake) DE() uint16            { return f.de }
func (f *fake) SetDE(v uint16)        { f.de = v }
func (f *fake) HL() uint16            { return f.hl }
func (f *fake) SetHL(v uint16)        { f.hl = v }
func (f *fake) SetIY(v uint16)        { f.iy = v }
func (f *fake) IFF1() bool            { return f.iff }
func (f *fake) SetIFF(v bool)         { f.iff = v }
func (f *fake) Peek(a uint16) byte    { return f.mem[a] }
func (f *fake) Poke(a uint16, v byte) { f.mem[a] = v }
func (f *fake) T() int                { return f.t % 71680 }
func (f *fake) FrameT() int           { return 71680 }
func (f *fake) AddT(n int)            { f.t += n; f.now += int64(n) }
func (f *fake) Now() int64            { return f.now }
func (f *fake) PortOut(a uint16, v byte) {
	f.outs = append(f.outs, uint32(a)<<8|uint32(v))
}
func (f *fake) PortIn(a uint16) byte { return 0xFF }
func (f *fake) BasicROM() bool       { return true }

func (f *fake) push(v uint16) {
	f.sp -= 2
	f.mem[f.sp], f.mem[f.sp+1] = byte(v), byte(v>>8)
}

// run steps the emulation until the PC leaves the ROM (returns to RAM).
func run(t *testing.T, h *HLE, f *fake) {
	t.Helper()
	for i := 0; i < 50_000_000; i++ {
		if !h.PreExec(f.pc) {
			return
		}
		if h.Stop != "" {
			t.Fatalf("emulation stopped: %s", h.Stop)
		}
	}
	t.Fatal("ROM call did not return")
}

func newRig(t *testing.T) (*HLE, *fake, *Disk) {
	d, err := FromBytes(buildSCL(testFiles()))
	if err != nil {
		t.Fatal(err)
	}
	f := &fake{sp: 0xFF00}
	h := New(f, d)
	return h, f, d
}

// call3D13 performs CALL #3D13 with the given registers.
func call3D13(t *testing.T, h *HLE, f *fake, c byte, a byte, b byte, de, hl uint16) {
	t.Helper()
	f.bc = uint16(b)<<8 | uint16(c)
	f.af = uint16(a) << 8
	f.de, f.hl = de, hl
	f.push(0x9000)
	f.pc = 0x3D13
	run(t, h, f)
	if f.pc != 0x9000 || f.sp != 0xFF00 {
		t.Fatalf("function %02X returned to %04x with sp %04x", c, f.pc, f.sp)
	}
}

func TestFunctionReadWriteSectors(t *testing.T) {
	for _, honest := range []bool{false, true} {
		h, f, d := newRig(t)
		h.Honest = honest
		e, _ := d.FindName("big", 'C')
		t0 := f.now
		call3D13(t, h, f, 0x05, 0, 4, uint16(e.Track)<<8|uint16(e.Sector), 0xA000)
		if !bytes.Equal(f.mem[0xA000:0xA400], pattern(16384, 0x5A)[:1024]) {
			t.Error("read sectors: wrong data")
		}
		if int(f.mem[svCurTrack])*16+int(f.mem[svCurSector]) != e.Logical()+4 {
			t.Error("read sectors: #5CF4/#5CF5 not on the next sector")
		}
		if !f.iff || f.bc != 0 || f.de != 0x5CC2 {
			t.Errorf("exit state: iff=%v bc=%04x de=%04x", f.iff, f.bc, f.de)
		}
		spent := f.now - t0
		if honest && (spent < 4*slotT || spent > 3*RevT) {
			t.Errorf("honest read of 4 sectors took %d T", spent)
		}
		if !honest && spent > 5000 {
			t.Errorf("instant read took %d T", spent)
		}
		// write two sectors somewhere free and read them back
		copy(f.mem[0xB000:], pattern(512, 9))
		call3D13(t, h, f, 0x06, 0, 2, 0x2003, 0xB000)
		if !bytes.Equal(d.Sectors(0x20*16+3, 2), pattern(512, 9)) || !d.Dirty {
			t.Error("write sectors: disk not updated")
		}
		// B = 0 moves nothing
		f.mem[0xC000] = 0x77
		call3D13(t, h, f, 0x05, 0, 0, 0x0100, 0xC000)
		if f.mem[0xC000] != 0x77 {
			t.Error("B = 0 must not transfer")
		}
	}
}

func setName(f *fake, name string, typ byte) {
	n := PadName(name)
	copy(f.mem[svName:], n[:])
	f.mem[svName+8] = typ
}

func TestFunctionFiles(t *testing.T) {
	h, f, d := newRig(t)
	f.mem[svCmpLen] = 9
	// find
	setName(f, "code", 'C')
	call3D13(t, h, f, 0x0A, 0, 0, 0, 0)
	if byte(f.bc) != 1 || f.mem[svFoundNo] != 1 {
		t.Errorf("find code<C>: C=%d", byte(f.bc))
	}
	setName(f, "nope", 'C')
	call3D13(t, h, f, 0x0A, 0, 0, 0, 0)
	if byte(f.bc) != 0xFF {
		t.Errorf("find of a missing file: C=%02x", byte(f.bc))
	}
	// catalogue entry -> descriptor
	call3D13(t, h, f, 0x08, 2, 0, 0, 0)
	if string(f.mem[svName:svName+3]) != "big" || f.mem[svName+13] != 64 {
		t.Error("read descriptor 2 wrong")
	}
	// load with catalogue address, then to an explicit address/length
	setName(f, "code", 'C')
	call3D13(t, h, f, 0x0E, 0, 0, 0, 0)
	if !bytes.Equal(f.mem[0x8000:0x8000+700], pattern(700, 0x11)) {
		t.Error("load to the catalogue address failed")
	}
	setName(f, "code", 'C')
	call3D13(t, h, f, 0x0E, 3, 0, 100, 0x6000)
	if !bytes.Equal(f.mem[0x6000:0x6064], pattern(700, 0x11)[:100]) || f.mem[0x6064] != 0 {
		t.Error("load with A=3 (HL address, DE length) failed")
	}
	// verify: equal, then corrupted
	setName(f, "code", 'C')
	f.mem[svVerify] = 0xFF
	call3D13(t, h, f, 0x0E, 0, 0, 0, 0)
	if byte(f.bc) != 0 {
		t.Error("verify of identical memory reported an error")
	}
	f.mem[0x8005] ^= 0xFF
	setName(f, "code", 'C')
	call3D13(t, h, f, 0x0E, 0, 0, 0, 0)
	if byte(f.bc) == 0 {
		t.Error("verify did not notice a changed byte")
	}
	f.mem[svVerify] = 0
	// save a new CODE file and find it on the disk
	copy(f.mem[0x7000:], pattern(1000, 0x33))
	setName(f, "new", 'C')
	call3D13(t, h, f, 0x0B, 0, 0, 1000, 0x7000)
	e, ok := d.FindName("new", 'C')
	if !ok || e.Start != 0x7000 || e.Length != 1000 || e.Sectors != 4 ||
		!bytes.Equal(d.FileData(e)[:1000], pattern(1000, 0x33)) {
		t.Errorf("save CODE: %+v %v", e, ok)
	}
	// delete it again (last file: space returned)
	setName(f, "new", 'C')
	call3D13(t, h, f, 0x12, 0, 0, 0, 0)
	if _, ok := d.FindName("new", 'C'); ok || d.FileCount() != 3 {
		t.Error("delete failed")
	}
	// 16-byte copies
	copy(f.mem[0x6100:], []byte("abcdefghC\x01\x02\x03\x04\x05\x06\x07"))
	call3D13(t, h, f, 0x13, 0, 0, 0, 0x6100)
	call3D13(t, h, f, 0x14, 0, 0, 0, 0x6200)
	if !bytes.Equal(f.mem[0x6200:0x6210], f.mem[0x6100:0x6110]) {
		t.Error("descriptor copy functions failed")
	}
}

func TestParseCommand(t *testing.T) {
	line := []byte{':', tkREM, ':', tkRUN, '"', 'p', 'a', 'r', 't', ' ', 't', 'w', 'o', '"', 0x0D}
	c, err := ParseCommand(line)
	if err != nil || c.Verb != tkRUN || c.Name != "part two" || c.Code {
		t.Errorf("RUN parse: %+v %v", c, err)
	}
	line = []byte{'0', 0x0E, 0, 0, 0x57, 0x5D, 0, ':', tkREM, ':', tkLOAD, '"', 'x', '"', tkCODE,
		'3', '2', '7', '6', '8', 0x0E, 0, 0, 0x00, 0x80, 0, ',', '5', 0x0E, 0, 0, 5, 0, 0, 0x0D}
	c, err = ParseCommand(line)
	if err != nil || c.Verb != tkLOAD || c.Name != "x" || !c.Code || len(c.Args) != 2 || c.Args[0] != 32768 || c.Args[1] != 5 {
		t.Errorf("LOAD CODE parse: %+v %v", c, err)
	}
	if _, err := ParseCommand([]byte{tkRUN, '"', 'a', '"', 0x0D}); err == nil {
		t.Error("a line without REM must be refused")
	}
}

// ---- WD1793 and the ROM routine contracts -----------------------------

// romCall runs a ROM routine the way programs do: push its address, jump to #3D2F.
func romCall(t *testing.T, h *HLE, f *fake, addr uint16) {
	t.Helper()
	f.push(0x9000)
	f.push(addr)
	f.pc = 0x3D2F
	run(t, h, f)
	if f.pc != 0x9000 {
		t.Fatalf("ROM routine %04x returned to %04x", addr, f.pc)
	}
}

func outPort(t *testing.T, h *HLE, f *fake, port byte, v byte) {
	f.bc = uint16(port)
	f.af = uint16(v) << 8
	romCall(t, h, f, 0x2A53)
}

func TestWDSeekReadThroughROMRoutines(t *testing.T) {
	h, f, d := newRig(t)
	e, _ := d.FindName("big", 'C')
	log := e.Logical() + 37 // some sector inside the file
	cyl, side, sec := log/32, (log/16)&1, log%16
	latch := byte(0x3C)
	if side == 1 {
		latch = 0x2C
	}
	outPort(t, h, f, 0xFF, latch)
	// seek: data register = cylinder, command #18, wait for INTRQ in the read loop
	outPort(t, h, f, 0x7F, byte(cyl))
	outPort(t, h, f, 0x1F, 0x18)
	t0 := f.now
	f.hl = 0
	romCall(t, h, f, 0x3FE5)
	if h.WD.headCyl != cyl || h.WD.track != byte(cyl) {
		t.Fatalf("seek ended on cylinder %d", h.WD.headCyl)
	}
	if want := int64(cyl) * 6 * msT; f.now-t0 < want {
		t.Errorf("seek over %d cylinders took %d T, less than %d", cyl, f.now-t0, want)
	}
	// read address: six ID bytes of whatever sector comes next
	f.mem[0x9100] = 0x01 // the one-byte list that ends the ROM loop
	f.mem[svBadCount] = 0
	f.hl, f.bc, f.af = 0x6000, 0x017F, 0xC000
	f.push(0x9000)
	f.push(0x9100)
	f.push(0x2093)
	f.pc = 0x3D2F
	run(t, h, f)
	if f.pc != 0x9000 || !f.iff || f.mem[svBadCount] != 0 {
		t.Fatalf("read address: pc=%04x iff=%v errors=%d", f.pc, f.iff, f.mem[svBadCount])
	}
	if int(f.mem[0x6000]) != cyl || f.mem[0x6002] < 1 || f.mem[0x6002] > 16 || f.mem[0x6003] != 1 {
		t.Errorf("ID field = % x", f.mem[0x6000:0x6006])
	}
	first := f.mem[0x6002]
	// the next ID read must give the next sector in the interleave order
	f.hl, f.bc, f.af = 0x6010, 0x017F, 0xC000
	f.push(0x9000)
	f.push(0x9100)
	f.push(0x2093)
	f.pc = 0x3D2F
	run(t, h, f)
	pos := bytes.IndexByte(h.WD.Interleave[:], first)
	if want := h.WD.Interleave[(pos+1)%16]; f.mem[0x6012] != want {
		t.Errorf("after sector %d came %d, want %d", first, f.mem[0x6012], want)
	}
	// read the sector through #2093: command #80, 256 bytes to HL
	outPort(t, h, f, 0x5F, byte(sec+1))
	t0 = f.now
	f.hl, f.bc, f.af = 0x7000, 0x017F, 0x8000
	f.push(0x9000)
	f.push(0x9100)
	f.push(0x2093)
	f.pc = 0x3D2F
	run(t, h, f)
	if f.mem[svBadCount] != 0 {
		t.Fatalf("read sector reported an error, wd: %s", h.WD.State())
	}
	if !bytes.Equal(f.mem[0x7000:0x7100], d.Sector(log)) {
		t.Error("sector data differs from the image")
	}
	if dt := f.now - t0; dt < 256*ByteT || dt > RevT+slotT {
		t.Errorf("sector read took %d T (one revolution is %d)", dt, RevT)
	}
	// a sector number that is not on the track: Record Not Found after 5 revolutions
	outPort(t, h, f, 0x5F, 17)
	t0 = f.now
	f.hl, f.bc, f.af = 0x7100, 0x017F, 0x8000
	f.push(0x9000)
	f.push(0x9100)
	f.push(0x2093)
	f.pc = 0x3D2F
	run(t, h, f)
	if f.mem[svBadCount] != 1 || f.now-t0 < 5*RevT {
		t.Errorf("missing sector: errors=%d after %d T", f.mem[svBadCount], f.now-t0)
	}
}

func TestWDLostDataAndWrite(t *testing.T) {
	d := NewBlank("W")
	d.WriteSectors(16, pattern(256, 0x42))
	var now int64
	w := NewWD(d, func() int64 { return now })
	w.WriteReg(0xFF, 0x3C)
	w.WriteReg(0x7F, 0)
	w.WriteReg(0x1F, 0x18) // seek to 0
	now += 100000
	if w.ReadReg(0xFF)&0x80 == 0 {
		t.Fatal("no INTRQ after seek")
	}
	// logical 16 = cylinder 0 side 1 sector 1
	w.WriteReg(0xFF, 0x2C)
	w.WriteReg(0x5F, 1)
	w.WriteReg(0x1F, 0x80)
	var got []byte
	for i := 0; i < 2_000_000 && w.ReadReg(0xFF)&0x80 == 0; i++ {
		if w.ReadReg(0xFF)&0x40 != 0 {
			got = append(got, w.ReadReg(0x7F))
			if len(got) == 100 {
				now += 3 * ByteT // too slow once: one byte is overwritten
			}
		}
		now += 20
	}
	st := w.ReadReg(0x1F)
	if st&stLost == 0 || len(got) >= 256 {
		t.Errorf("slow reader: status %02x, %d bytes", st, len(got))
	}
	// write a sector byte by byte and check the image
	w.WriteReg(0x5F, 2)
	w.WriteReg(0x1F, 0xA0)
	src := pattern(256, 0x99)
	n := 0
	for i := 0; i < 2_000_000 && w.ReadReg(0xFF)&0x80 == 0; i++ {
		if w.ReadReg(0xFF)&0x40 != 0 && n < 256 {
			w.WriteReg(0x7F, src[n])
			n++
		}
		now += 20
	}
	if st := w.ReadReg(0x1F); st&(stLost|stRNF) != 0 || n != 256 {
		t.Fatalf("write sector: status %02x after %d bytes", st, n)
	}
	if !bytes.Equal(d.Sector(17), src) {
		t.Error("written sector differs")
	}
}

// TestBootRunBasic checks the BASIC side: system layout, LOAD of a BASIC
// file into PROG and the hand-over state for the 48K ROM.
func TestBootRunBasic(t *testing.T) {
	h, f, _ := newRig(t)
	// what the 48K ROM leaves after NEW
	set := func(a, v uint16) { f.mem[a], f.mem[a+1] = byte(v), byte(v>>8) }
	set(bPROG, 0x5CCB)
	set(bVARS, 0x5CCB)
	set(bE_LINE, 0x5CCC)
	set(bWORKSP, 0x5CCF)
	set(bSTKBOT, 0x5CCF)
	set(bSTKEND, 0x5CCF)
	set(0x5C4F, 0x5CB6) // CHANS
	set(bRAMTOP, 0xFF57)
	f.mem[0x5CCB], f.mem[0x5CCC], f.mem[0x5CCD] = 0x80, 0x0D, 0x80
	h.InitSystem()
	if h.word(bPROG) != 0x5D3B || h.word(0x5C4F) != 0x5D26 || f.mem[svRetOpcode] != 0xC9 {
		t.Fatalf("layout: PROG=%04x CHANS=%04x", h.word(bPROG), h.word(0x5C4F))
	}
	if err := h.Boot(); err != nil {
		t.Fatal(err)
	}
	if h.word(bPROG) != 0x5D3B || h.word(bVARS) != 0x5D3B+9 || h.word(bE_LINE) != 0x5D3B+9+1 {
		t.Errorf("after LOAD: PROG=%04x VARS=%04x E_LINE=%04x", h.word(bPROG), h.word(bVARS), h.word(bE_LINE))
	}
	if f.mem[0x5D3B+4] != 0xF9 || f.mem[0x5D3B+9] != 0x80 {
		t.Error("program bytes or end marker not in place")
	}
	if f.pc != romSTMT_RET || h.word(bNEWPPC) != 10 || f.mem[bNSPPC] != 0 || !f.iff || h.Paged {
		t.Errorf("run state: pc=%04x NEWPPC=%d", f.pc, h.word(bNEWPPC))
	}
	if f.mem[svCurTrack] != 1 || f.mem[svCurSector] != 1 {
		t.Errorf("#5CF4/5 = %d/%d, want track 1 sector 1", f.mem[svCurTrack], f.mem[svCurSector])
	}
}

// The read loop is resumable: each trap is one step (a poll, a wait up to
// the controller's next event, or one byte), the PC stays on the routine's
// address between steps, no step runs past the end of the frame, and an
// interrupt taken while the PC is "in the ROM" pages the ROM out until the
// handler comes back through #3D2F - after which the loop simply continues.
func TestReadLoopIsResumable(t *testing.T) {
	h, f, d := newRig(t)
	e, _ := d.FindName("big", 'C')
	log := e.Logical() + 3 // cylinder 0, side 1
	if log/32 != 0 || (log/16)&1 != 1 {
		t.Fatal("test layout changed")
	}
	outPort(t, h, f, 0xFF, 0x2C) // side 1
	outPort(t, h, f, 0x3F, 0)
	outPort(t, h, f, 0x5F, byte(log%16+1))
	outPort(t, h, f, 0x1F, 0x80) // read sector
	f.hl, f.bc = 0x7000, 0x007F
	f.push(0x9000)
	f.push(0x3FE5)
	f.pc = 0x3D2F
	steps, interrupts, bytesAtInterrupt := 0, 0, -1
	for {
		before, frame := f.now, f.now/71680
		if !h.PreExec(f.pc) {
			break
		}
		if h.Stop != "" {
			t.Fatal(h.Stop)
		}
		steps++
		if steps > 1_000_000 {
			t.Fatal("read loop did not finish")
		}
		if f.pc >= 0x4000 {
			continue // the final RET; the next PreExec pages the ROM out
		}
		if f.pc != 0x3D30 && f.pc != 0x3FE5 {
			t.Fatalf("PC left the routine: %04x", f.pc)
		}
		// a wait stops at the frame boundary; a step overshoots it by no
		// more than its own cost, as an instruction would
		if end := (frame + 1) * 71680; before < end && f.now >= end+tByte {
			t.Fatalf("one step ran from %d across the frame end %d to %d", before, end, f.now)
		}
		// Take a frame interrupt in the middle of the data: the handler
		// runs in RAM for a while and returns through the trampoline.
		if interrupts == 0 && int(f.hl)-0x7000 == 100 {
			interrupts++
			bytesAtInterrupt = 100
			f.push(f.pc)
			f.pc = 0xBFBF // "handler" in RAM
			if h.PreExec(f.pc) || h.Paged {
				t.Fatal("an interrupt to RAM must page the ROM out")
			}
			f.AddT(400) // the handler's work: more than three byte times
			f.pc = 0x3D2F
		}
	}
	if f.pc != 0x9000 || h.Paged {
		t.Fatalf("loop returned to %04x, paged=%v", f.pc, h.Paged)
	}
	if h.Interrupts != 1 || bytesAtInterrupt != 100 {
		t.Fatalf("interrupts counted: %d", h.Interrupts)
	}
	if int(f.hl)-0x7000 >= 256 {
		t.Error("the bytes that passed under the head during the handler cannot have been read")
	}
	if !bytes.Equal(f.mem[0x7000:0x7000+100], d.Sector(log)[:100]) {
		t.Error("bytes read before the interrupt differ from the sector")
	}
	// A = status tested last (INTRQ), and the controller reports lost data
	if f.af>>8&0x80 == 0 {
		t.Errorf("A = %02x on return, INTRQ bit expected", f.af>>8)
	}
	if st := h.WD.ReadReg(0x1F); st&stLost == 0 || h.WD.LostData == 0 {
		t.Errorf("status %02x: lost data not flagged", st)
	}
	if steps < 200 {
		t.Errorf("only %d steps: the loop is not byte-by-byte", steps)
	}
}

// A failed write-back is a disk error for the program: #3D13 reports it in
// C, the controller as a write fault.
func TestCommitFailure(t *testing.T) {
	h, f, d := newRig(t)
	commits := 0
	fail := false
	d.Commit = func() error {
		commits++
		if fail {
			return errors.New("host file is gone")
		}
		return nil
	}
	copy(f.mem[0xB000:], pattern(256, 1))
	call3D13(t, h, f, 0x06, 0, 1, 0x2000, 0xB000)
	if commits != 1 || byte(f.bc) != 0 {
		t.Fatalf("write: %d commits, C=%d", commits, byte(f.bc))
	}
	fail = true
	call3D13(t, h, f, 0x06, 0, 1, 0x2001, 0xB000)
	if commits != 2 || f.bc != errDisk {
		t.Fatalf("failed write-back: %d commits, BC=%04x", commits, f.bc)
	}
	// controller level
	var now int64
	w := NewWD(d, func() int64 { return now })
	w.WriteReg(0xFF, 0x3C)
	w.WriteReg(0x3F, 0)
	w.WriteReg(0x5F, 5)
	w.WriteReg(0x1F, 0xA0)
	for i := 0; i < 2_000_000 && w.ReadReg(0xFF)&0x80 == 0; i++ {
		if w.ReadReg(0xFF)&0x40 != 0 {
			w.WriteReg(0x7F, 0xEE)
		}
		now += 20
	}
	if st := w.ReadReg(0x1F); st&stWriteFault == 0 || commits != 3 {
		t.Errorf("controller write with a failing write-back: status %02x, %d commits", st, commits)
	}
}
