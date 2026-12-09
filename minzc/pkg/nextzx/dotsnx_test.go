package nextzx

import (
	"bytes"
	"testing"
)

// runUntilDotExit runs frames until the dot command returns (at most n).
func runUntilDotExit(t *testing.T, m *Machine, n int) string {
	t.Helper()
	for i := 0; i < n; i++ {
		m.RunFrame()
		if done, how := m.DotExit(); done {
			return how
		}
	}
	t.Fatalf("dot command did not return in %d frames (PC %04X)", n, m.CPU.PC())
	return ""
}

// A dot command's entry state and services (NextZXOS_and_esxDOS_APIs.pdf
// pages 31-33): code at $2000 in the DivMMC RAM, HL = arguments, BC = the
// command line, M_GETHANDLE and F_READ with HL as the address, RST $18 and
// RST $10 into the ROM with the overlay unmapped, MMU1 writes hidden while
// it runs, the return ends it.
func TestLoadDotEntryAndServices(t *testing.T) {
	rom := make([]byte, 0x4000)
	copy(rom[0x0010:], []byte{0x32, 0x00, 0x90, 0xC9}) // RST $10: LD ($9000),A; RET
	copy(rom[0x0038:], []byte{0xFB, 0xC9})             // EI; RET
	copy(rom[0x0100:], []byte{0x3A, 0x00, 0x3D, 0xC9}) // LD A,($3D00); RET
	rom[0x3D00] = 0x5A                                 // above $2000: only visible without the overlay
	code := []byte{
		0x22, 0x00, 0x80, // 2000 LD ($8000),HL
		0xED, 0x43, 0x02, 0x80, // 2003 LD ($8002),BC
		0xCF, 0x8D, // 2007 RST 8: M_GETHANDLE
		0x32, 0x04, 0x80, // 2009 LD ($8004),A
		0xDF, 0x00, 0x01, // 200C RST $18 : DEFW $0100
		0x32, 0x05, 0x80, // 200F LD ($8005),A
		0x3E, 0x58, // 2012 LD A,'X'
		0xD7,                   // 2014 RST $10
		0xED, 0x91, 0x51, 0x20, // 2015 NEXTREG $51,$20 (no effect while the overlay is mapped)
		0x3A, 0x00, 0x20, // 2019 LD A,($2000)
		0x32, 0x06, 0x80, // 201C LD ($8006),A
		0x3A, 0x04, 0x80, // 201F LD A,($8004)
		0x21, 0x20, 0x80, // 2022 LD HL,$8020
		0x01, 0x02, 0x00, // 2025 LD BC,2
		0xCF, 0x9D, // 2028 RST 8: F_READ (buffer in HL)
		0xAF, // 202A XOR A (carry clear: success)
		0xC9, // 202B RET
	}
	file := append(append(code, make([]byte, PageSize-len(code))...), 'T', 'L')
	m := New()
	m.LoadROM(rom)
	if err := m.LoadDot("mydot", file, "a b"); err != nil {
		t.Fatal(err)
	}
	if m.CPU.PC() != 0x2000 || m.CPU.IM != 1 || m.CPU.IFF1 != 1 {
		t.Fatalf("entry PC %04X IM %d IFF1 %d", m.CPU.PC(), m.CPU.IM, m.CPU.IFF1)
	}
	if how := runUntilDotExit(t, m, 5); how != "ok" {
		t.Fatalf("result %q", how)
	}
	word := func(a uint16) uint16 { return uint16(m.Peek(a)) | uint16(m.Peek(a+1))<<8 }
	str := func(a uint16) string {
		var b []byte
		for c := m.Peek(a); c != 0x0D && len(b) < 32; c = m.Peek(a) {
			b = append(b, c)
			a++
		}
		return string(b)
	}
	if hl, bc := word(0x8000), word(0x8002); str(hl) != "a b" || str(bc) != "mydot a b" {
		t.Errorf("HL %04X -> %q, BC %04X -> %q", hl, str(hl), bc, str(bc))
	}
	if m.Peek(0x8004) == 0 || m.Peek(0x8005) != 0x5A || m.Peek(0x9000) != 'X' || m.Peek(0x8006) != 0x22 {
		t.Errorf("handle %d, RST $18 %02X, RST $10 %02X, $2000 after MMU1 write %02X",
			m.Peek(0x8004), m.Peek(0x8005), m.Peek(0x9000), m.Peek(0x8006))
	}
	if m.Peek(0x8020) != 'T' || m.Peek(0x8021) != 'L' {
		t.Errorf("F_READ after the first 8 KB: %02X %02X", m.Peek(0x8020), m.Peek(0x8021))
	}
	if m.Regs[0x51] != 0x20 || m.Slot(1) != 0x20 || !m.CPU.Halted || m.CPU.IFF1 != 0 {
		t.Errorf("after the return: MMU1 reg %02X slot %02X, halted %v IFF1 %d", m.Regs[0x51], m.Slot(1), m.CPU.Halted, m.CPU.IFF1)
	}
}

// RST $20 ends the command and continues at HL with the normal map; without
// a ROM image RST $10 returns at once and $0038 holds EI; RET.
func TestLoadDotRST20AndNoROM(t *testing.T) {
	code := []byte{
		0x3E, 0x41, // 2000 LD A,'A'
		0xD7,             // 2002 RST $10 (no ROM: returns at once)
		0x21, 0x00, 0x80, // 2003 LD HL,$8000
		0xE7, // 2006 RST $20
	}
	m := New()
	if err := m.LoadDot("go", code, ""); err != nil {
		t.Fatal(err)
	}
	if m.CPU.HL() != 0 {
		t.Fatalf("HL %04X without arguments, want 0", m.CPU.HL())
	}
	m.Load(0x8000, []byte{0x18, 0xFE}) // JR $
	m.RunFrame()
	if pc := m.CPU.PC(); pc != 0x8000 || m.dot.on || m.Slot(1) != ROMPage || m.CPU.SP() != dotSP {
		t.Fatalf("after RST $20: PC %04X overlay %v slot 1 %02X SP %04X", pc, m.dot.on, m.Slot(1), m.CPU.SP())
	}
	if m.Peek(0x0038) != 0xFB || m.Peek(0x0039) != 0xC9 {
		t.Errorf("$0038 stand-in %02X %02X", m.Peek(0x0038), m.Peek(0x0039))
	}
	if done, _ := m.DotExit(); done {
		t.Error("RST $20 reported as a return")
	}
}

// Error returns: carry with A = an esxDOS error, or A = 0 and HL = a
// message ending in a byte with bit 7 set.
func TestLoadDotErrors(t *testing.T) {
	for _, c := range []struct {
		code []byte
		want string
	}{
		{[]byte{0x37, 0x3E, 0x05, 0xC9}, "esxDOS error 5"},
		{[]byte{0x37, 0x3E, 0x00, 0x21, 0x08, 0x20, 0xC9, 0x00, 'B', 'A', 'D' | 0x80}, "error: BAD"},
	} {
		m := New()
		if err := m.LoadDot("e", c.code, ""); err != nil {
			t.Fatal(err)
		}
		if how := runUntilDotExit(t, m, 2); how != c.want {
			t.Errorf("result %q, want %q", how, c.want)
		}
	}
	if err := New().LoadDot("e", nil, ""); err == nil {
		t.Error("empty dot accepted")
	}
}

// snaHeader is a .sna header: I=$3F, HL'..AF' = $1111..$4444, HL $5555,
// DE $6666, BC $7777, IY $5C3A, IX $8888, IFF2 on, R $81, AF $99AA, SP sp,
// IM 1, border 5.
func snaHeader(sp uint16) []byte {
	return []byte{0x3F, 0x11, 0x11, 0x22, 0x22, 0x33, 0x33, 0x44, 0x44, 0x55, 0x55, 0x66, 0x66, 0x77, 0x77,
		0x3A, 0x5C, 0x88, 0x88, 0x04, 0x81, 0xAA, 0x99, byte(sp), byte(sp >> 8), 1, 5}
}

// A 48K .snx (under 64 KB): registers from the header, PC popped from the
// stack, IFF1 = IFF2, and handle 0 reads what follows the snapshot.
func TestLoadSNX48(t *testing.T) {
	ram := make([]byte, 0xC000)
	ram[0x4000], ram[0x4001] = 0x00, 0x90  // at SP = $8000: PC $9000
	copy(ram[0x5000:], []byte{0x18, 0xFE}) // $9000: JR $
	ram[0x0000] = 0x47                     // $4000
	img := append(append(snaHeader(0x8000), ram...), []byte("EXTRA")...)
	m := New()
	if err := m.LoadSNX(img); err != nil {
		t.Fatal(err)
	}
	c := m.CPU
	if c.PC() != 0x9000 || c.SP() != 0x8002 || c.IFF1 != 1 || c.IFF2 != 1 || c.IM != 1 || m.border != 5 {
		t.Fatalf("PC %04X SP %04X IFF %d/%d IM %d border %d", c.PC(), c.SP(), c.IFF1, c.IFF2, c.IM, m.border)
	}
	if c.I != 0x3F || c.HL() != 0x5555 || c.DE() != 0x6666 || c.BC() != 0x7777 || c.IX() != 0x8888 || c.IY() != 0x5C3A ||
		c.A != 0x99 || c.F != 0xAA || c.A_ != 0x44 || c.F_ != 0x44 || c.H_ != 0x11 || c.D_ != 0x22 || c.B_ != 0x33 || c.R7 != 0x80 {
		t.Fatalf("registers %+v", m.CPU)
	}
	if m.Peek(0x4000) != 0x47 || m.Slot(6) != 0 {
		t.Fatalf("RAM $4000 %02X, slot 6 %d", m.Peek(0x4000), m.Slot(6))
	}
	// F_READ on handle 0: A=0, IX=$A000, BC=5
	m.Load(0x9000, []byte{0xAF, 0xDD, 0x21, 0x00, 0xA0, 0x01, 0x05, 0x00, 0xCF, 0x9D, 0xF3, 0x76})
	m.RunUntilHalt(2)
	var got []byte
	for a := uint16(0xA000); a < 0xA005; a++ {
		got = append(got, m.Peek(a))
	}
	if !bytes.Equal(got, []byte("EXTRA")) || m.CPU.F&1 != 0 {
		t.Fatalf("handle 0 read %q (carry %d)", got, m.CPU.F&1)
	}
}

// A 128K .snx (64 KB or more): PC and port $7FFD after the 48 KB (the lock
// bit dropped), then banks 0, 1, 3, 4, 6, 7 without the paged one.
func TestLoadSNX128(t *testing.T) {
	ram := make([]byte, 0xC000)
	ram[0], ram[0x4000], ram[0x8000] = 5, 2, 3 // banks 5, 2 and the paged bank 3
	img := append(snaHeader(0xBF00), ram...)
	img = append(img, 0x34, 0x12, 0x23, 0) // PC $1234, $7FFD = bank 3 + lock
	for _, bank := range []byte{0, 1, 4, 6, 7} {
		b := make([]byte, 0x4000)
		b[0] = bank
		img = append(img, b...)
	}
	m := New()
	if err := m.LoadSNX(img); err != nil {
		t.Fatal(err)
	}
	if m.CPU.PC() != 0x1234 || m.CPU.SP() != 0xBF00 || m.Slot(6) != 6 || m.p7ffd&0x20 != 0 {
		t.Fatalf("PC %04X SP %04X slot 6 %d $7FFD %02X", m.CPU.PC(), m.CPU.SP(), m.Slot(6), m.p7ffd)
	}
	for _, bank := range []int{0, 1, 2, 3, 4, 5, 6, 7} {
		if got := m.Page(2 * bank)[0]; got != byte(bank) {
			t.Errorf("bank %d holds %d", bank, got)
		}
	}
	if err := New().LoadSNX(img[:0x10000+100]); err == nil {
		t.Error("truncated 128K snapshot accepted")
	}
}
