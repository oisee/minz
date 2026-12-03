package emulator

import (
	"testing"

	"github.com/minz/minzc/pkg/z80n"
	"github.com/remogatto/z80"
)

const z80nOrg = 0x6000

// z80nCPU returns a Z80N CPU with code at $6000, all-RAM, SP $FF00.
func z80nCPU(code ...byte) *RemogattoZ80 {
	z := NewRemogattoZ80()
	z.EnableZ80N()
	z.memory.SetROMEnd(0)
	mustLoad(z, z80nOrg, code)
	z.SetPC(z80nOrg)
	z.SetSP(0xFF00)
	return z
}

// step runs one instruction and checks its T-states against the table.
func step(t *testing.T, z *RemogattoZ80, op byte, last bool) {
	t.Helper()
	in := z80n.Lookup(op)
	got := z.Step()
	want := in.T
	if last && in.TLast != 0 {
		want = in.TLast
	}
	if got != want {
		t.Errorf("%s: %d T-states, table %d", in.Mnemonic, got, want)
	}
}

func TestZ80NArithmeticAndFlags(t *testing.T) {
	type regs struct{ a, f, b, c, d, e, h, l byte }
	cases := []struct {
		name     string
		code     []byte
		in, want regs
	}{
		{"SWAPNIB", []byte{0xED, 0x23}, regs{a: 0x12, f: 0xFF}, regs{a: 0x21, f: 0xFF}},
		{"MIRROR 01", []byte{0xED, 0x24}, regs{a: 0x01}, regs{a: 0x80}},
		{"MIRROR 0F", []byte{0xED, 0x24}, regs{a: 0x0F, f: 0xD7}, regs{a: 0xF0, f: 0xD7}},
		// TEST n: flags of AND n, A kept. F starts at $FF so forced zeros show.
		{"TEST zero", []byte{0xED, 0x27, 0x0F}, regs{a: 0xF0, f: 0xFF}, regs{a: 0xF0, f: z80.FLAG_Z | z80.FLAG_H | z80.FLAG_P}},
		{"TEST sign odd", []byte{0xED, 0x27, 0xFF}, regs{a: 0x80, f: 0xFF}, regs{a: 0x80, f: z80.FLAG_S | z80.FLAG_H}},
		{"TEST even", []byte{0xED, 0x27, 0x2B}, regs{a: 0x2B, f: 0xFF}, regs{a: 0x2B, f: z80.FLAG_H | z80.FLAG_P | z80.FLAG_3 | z80.FLAG_5}},
		{"BSLA 1", []byte{0xED, 0x28}, regs{b: 1, d: 0x80, e: 0x01, f: 0xA5}, regs{b: 1, d: 0x00, e: 0x02, f: 0xA5}},
		{"BSLA 15", []byte{0xED, 0x28}, regs{b: 15, d: 0x00, e: 0x01}, regs{b: 15, d: 0x80, e: 0x00}},
		{"BSLA 16", []byte{0xED, 0x28}, regs{b: 16, d: 0xFF, e: 0xFF}, regs{b: 16}},
		{"BSLA 33=1", []byte{0xED, 0x28}, regs{b: 33, d: 0x00, e: 0x01}, regs{b: 33, e: 0x02}},
		{"BSRA 1", []byte{0xED, 0x29}, regs{b: 1, d: 0x80}, regs{b: 1, d: 0xC0}},
		{"BSRA 16", []byte{0xED, 0x29}, regs{b: 16, d: 0x80}, regs{b: 16, d: 0xFF, e: 0xFF}},
		{"BSRA 31 positive", []byte{0xED, 0x29}, regs{b: 31, d: 0x7F, e: 0xFF}, regs{b: 31}},
		{"BSRL 1", []byte{0xED, 0x2A}, regs{b: 1, d: 0x80}, regs{b: 1, d: 0x40}},
		{"BSRL 16", []byte{0xED, 0x2A}, regs{b: 16, d: 0xFF, e: 0xFF}, regs{b: 16}},
		{"BSRF 4", []byte{0xED, 0x2B}, regs{b: 4}, regs{b: 4, d: 0xF0}},
		{"BSRF 0", []byte{0xED, 0x2B}, regs{b: 0, d: 0x12, e: 0x34}, regs{b: 0, d: 0x12, e: 0x34}},
		{"BRLC 1", []byte{0xED, 0x2C}, regs{b: 1, d: 0x80, e: 0x01}, regs{b: 1, d: 0x00, e: 0x03}},
		{"BRLC 4", []byte{0xED, 0x2C}, regs{b: 4, d: 0x12, e: 0x34}, regs{b: 4, d: 0x23, e: 0x41}},
		{"BRLC 16=0", []byte{0xED, 0x2C}, regs{b: 16, d: 0x80, e: 0x01}, regs{b: 16, d: 0x80, e: 0x01}},
		{"MUL max", []byte{0xED, 0x30}, regs{d: 0xFF, e: 0xFF, f: 0x5A}, regs{d: 0xFE, e: 0x01, f: 0x5A}},
		{"MUL zero", []byte{0xED, 0x30}, regs{d: 0x00, e: 0x05}, regs{}},
		// ADD rr,A zero-extends A and resets carry (REFERENCE.md Z1).
		{"ADD HL,A wrap", []byte{0xED, 0x31}, regs{a: 1, f: 0xFF, h: 0xFF, l: 0xFF}, regs{a: 1, f: 0xFE}},
		{"ADD DE,A no sign", []byte{0xED, 0x32}, regs{a: 0x80, d: 0x01}, regs{a: 0x80, d: 0x01, e: 0x80}},
		{"ADD BC,A carry into B", []byte{0xED, 0x33}, regs{a: 0xFF, b: 0x00, c: 0x02}, regs{a: 0xFF, b: 0x01, c: 0x01}},
		{"ADD HL,nn wrap", []byte{0xED, 0x34, 0x02, 0x00}, regs{f: 0xFF, h: 0xFF, l: 0xFF}, regs{f: 0xFF, l: 0x01}},
		{"ADD DE,nn", []byte{0xED, 0x35, 0x34, 0x12}, regs{d: 0x01, e: 0x01}, regs{d: 0x13, e: 0x35}},
		{"ADD BC,nn -1", []byte{0xED, 0x36, 0xFF, 0xFF}, regs{b: 0x00, c: 0x00}, regs{b: 0xFF, c: 0xFF}},
		{"SETAE 0", []byte{0xED, 0x95}, regs{e: 0}, regs{a: 0x80}},
		{"SETAE 15", []byte{0xED, 0x95}, regs{e: 0x0F}, regs{a: 0x01, e: 0x0F}},
		{"PIXELAD 0,0", []byte{0xED, 0x94}, regs{h: 0x12, l: 0x34}, regs{h: 0x40}},
		{"PIXELAD 255,191", []byte{0xED, 0x94}, regs{d: 191, e: 255}, regs{d: 191, e: 255, h: 0x57, l: 0xFF}},
		{"PIXELDN in cell", []byte{0xED, 0x93}, regs{h: 0x40, l: 0x00}, regs{h: 0x41, l: 0x00}},
		{"PIXELDN next row", []byte{0xED, 0x93}, regs{h: 0x47, l: 0x00}, regs{h: 0x40, l: 0x20}},
		{"PIXELDN next third", []byte{0xED, 0x93}, regs{h: 0x47, l: 0xE5}, regs{h: 0x48, l: 0x05}},
	}
	for _, c := range cases {
		z := z80nCPU(c.code...)
		r := &z.cpu
		(*r).A, (*r).F, (*r).B, (*r).C, (*r).D, (*r).E, (*r).H, (*r).L = c.in.a, c.in.f, c.in.b, c.in.c, c.in.d, c.in.e, c.in.h, c.in.l
		step(t, z, c.code[1], false)
		got := regs{z.cpu.A, z.cpu.F, z.cpu.B, z.cpu.C, z.cpu.D, z.cpu.E, z.cpu.H, z.cpu.L}
		if got != c.want {
			t.Errorf("%s: got %+v want %+v", c.name, got, c.want)
		}
		if z.GetPC() != z80nOrg+uint16(len(c.code)) {
			t.Errorf("%s: PC %04X", c.name, z.GetPC())
		}
	}
}

// PIXELDN moves to the row PIXELAD computes for y+1, for every row and a few
// columns.
func TestZ80NPixelRows(t *testing.T) {
	for y := 0; y < 191; y++ {
		for _, x := range []byte{0, 7, 128, 255} {
			z := z80nCPU(0xED, 0x94, 0xED, 0x93, 0xED, 0x94)
			z.cpu.D, z.cpu.E = byte(y), x
			z.Step()
			z.Step()
			down := z.cpu.HL()
			z.cpu.D = byte(y + 1)
			z.Step()
			if down != z.cpu.HL() {
				t.Fatalf("y=%d x=%d: PIXELDN %04X, PIXELAD(y+1) %04X", y, x, down, z.cpu.HL())
			}
		}
	}
}

func TestZ80NStackPortsAndJumps(t *testing.T) {
	// PUSH nn: big-endian operand, ordinary stack layout.
	z := z80nCPU(0xED, 0x8A, 0x12, 0x34, 0xE1) // PUSH $1234 / POP HL
	step(t, z, 0x8A, false)
	if z.GetSP() != 0xFEFE || z.GetMemory(0xFEFE) != 0x34 || z.GetMemory(0xFEFF) != 0x12 {
		t.Fatalf("PUSH $1234: SP %04X mem %02X %02X", z.GetSP(), z.GetMemory(0xFEFE), z.GetMemory(0xFEFF))
	}
	z.Step()
	if z.cpu.HL() != 0x1234 {
		t.Fatalf("POP after PUSH nn: HL %04X", z.cpu.HL())
	}

	// OUTINB: OUT (C),(HL); HL++; B unchanged.
	z = z80nCPU(0xED, 0x90)
	var port uint16
	var val byte
	z.SetIOHandlers(nil, func(p uint16, v byte) { port, val = p, v })
	z.cpu.SetBC(0x10FE)
	z.cpu.SetHL(0x7000)
	z.SetMemory(0x7000, 0x5A)
	step(t, z, 0x90, false)
	if port != 0x10FE || val != 0x5A || z.cpu.HL() != 0x7001 || z.cpu.BC() != 0x10FE {
		t.Fatalf("OUTINB: port %04X val %02X HL %04X BC %04X", port, val, z.cpu.HL(), z.cpu.BC())
	}

	// JP (C): PC = (PC after the instruction & $C000) + IN(C) << 6.
	z = z80nCPU(0xED, 0x98)
	z.SetIOHandlers(func(p uint16) byte { return 0x02 }, nil)
	step(t, z, 0x98, false)
	if z.GetPC() != 0x4080 {
		t.Fatalf("JP (C): PC %04X want 4080", z.GetPC())
	}
}

// The LDIX group sets flags like LDI (official core t80n_mcode.vhd runs them
// through the block-transfer path): S, Z, C kept, H = N = 0, P/V = BC != 0,
// F3 / F5 = bits 3 / 1 of A + the byte read.
func TestZ80NBlockCopyFlags(t *testing.T) {
	for _, op := range []byte{0xA4, 0xAC} {
		z := z80nCPU(0xED, op)
		z.SetMemory(0x7000, 0x05)
		z.cpu.SetHL(0x7000)
		z.cpu.SetDE(0x7100)
		z.cpu.SetBC(2)
		z.cpu.A, z.cpu.F = 0x05, 0x52 // Z, H, N set: n = $0A (bits 3 and 1)
		step(t, z, op, false)
		if want := byte(0x40 | 0x08 | 0x20 | 0x04); z.cpu.F != want {
			t.Errorf("ED %02X: F %02X want %02X", op, z.cpu.F, want)
		}
	}
	// LDPIRX: P/V clear on the last iteration, F3/F5 kept.
	z := z80nCPU(0xED, 0xB7)
	z.cpu.SetBC(1)
	z.cpu.A, z.cpu.F = 0x00, 0x3E
	step(t, z, 0xB7, true)
	if z.cpu.F != 0x28 {
		t.Errorf("LDPIRX: F %02X want 28", z.cpu.F)
	}
}

// PIXELDN steps y+1 inside the 256-line ULA address space: line 255 wraps to
// line 0 of the same 16 KB third (official core t80n.vhd).
func TestZ80NPixelDNWrap(t *testing.T) {
	for _, c := range []struct{ in, want uint16 }{{0x4000, 0x4100}, {0x47E0, 0x4800}, {0x57FF, 0x581F}, {0x5FFF, 0x401F}} {
		z := z80nCPU(0xED, 0x93)
		z.cpu.SetHL(c.in)
		step(t, z, 0x93, false)
		if z.cpu.HL() != c.want {
			t.Errorf("PIXELDN %04X: %04X want %04X", c.in, z.cpu.HL(), c.want)
		}
	}
}

func TestZ80NBlockCopies(t *testing.T) {
	src := []byte{0x11, 0x00, 0x22, 0x00}
	// LDIRX with A = 0: zero bytes are skipped, the destination keeps $EE.
	z := z80nCPU(0xED, 0xB4)
	mustLoad(z, 0x7000, src)
	mustLoad(z, 0x7100, []byte{0xEE, 0xEE, 0xEE, 0xEE})
	z.cpu.SetHL(0x7000)
	z.cpu.SetDE(0x7100)
	z.cpu.SetBC(4)
	z.cpu.A, z.cpu.F = 0, 0xC5
	for i := 0; i < 4; i++ {
		step(t, z, 0xB4, i == 3)
	}
	got := []byte{z.GetMemory(0x7100), z.GetMemory(0x7101), z.GetMemory(0x7102), z.GetMemory(0x7103)}
	if string(got) != string([]byte{0x11, 0xEE, 0x22, 0xEE}) || z.cpu.BC() != 0 || z.cpu.HL() != 0x7004 || z.cpu.DE() != 0x7104 || z.cpu.F != 0xC1 || z.GetPC() != 0x6002 {
		t.Fatalf("LDIRX: % X BC %04X HL %04X DE %04X F %02X PC %04X", got, z.cpu.BC(), z.cpu.HL(), z.cpu.DE(), z.cpu.F, z.GetPC())
	}

	// LDDX: HL decrements, DE increments.
	z = z80nCPU(0xED, 0xAC)
	z.SetMemory(0x7003, 0x77)
	z.cpu.SetHL(0x7003)
	z.cpu.SetDE(0x7100)
	z.cpu.SetBC(2)
	z.cpu.A = 0x00
	step(t, z, 0xAC, false)
	if z.GetMemory(0x7100) != 0x77 || z.cpu.HL() != 0x7002 || z.cpu.DE() != 0x7101 || z.cpu.BC() != 1 {
		t.Fatalf("LDDX: HL %04X DE %04X BC %04X", z.cpu.HL(), z.cpu.DE(), z.cpu.BC())
	}

	// LDIX: one LDIRX step without the repeat; a byte equal to A is skipped.
	z = z80nCPU(0xED, 0xA4, 0xED, 0xA4)
	mustLoad(z, 0x7000, []byte{0x42, 0x43})
	mustLoad(z, 0x7100, []byte{0xEE, 0xEE})
	z.cpu.SetHL(0x7000)
	z.cpu.SetDE(0x7100)
	z.cpu.SetBC(1)
	z.cpu.A = 0x43
	step(t, z, 0xA4, false)
	step(t, z, 0xA4, false)
	if z.GetMemory(0x7100) != 0x42 || z.GetMemory(0x7101) != 0xEE || z.cpu.BC() != 0xFFFF || z.GetPC() != 0x6004 {
		t.Fatalf("LDIX: %02X %02X BC %04X PC %04X", z.GetMemory(0x7100), z.GetMemory(0x7101), z.cpu.BC(), z.GetPC())
	}

	// LDDRX: repeats LDDX until BC = 0.
	z = z80nCPU(0xED, 0xBC)
	mustLoad(z, 0x7000, []byte{1, 2, 3})
	z.cpu.SetHL(0x7002)
	z.cpu.SetDE(0x7100)
	z.cpu.SetBC(3)
	z.cpu.A = 0xFF
	for i := 0; i < 3; i++ {
		step(t, z, 0xBC, i == 2)
	}
	if z.GetMemory(0x7100) != 3 || z.GetMemory(0x7101) != 2 || z.GetMemory(0x7102) != 1 || z.cpu.HL() != 0x6FFF || z.GetPC() != 0x6002 {
		t.Fatalf("LDDRX: HL %04X PC %04X", z.cpu.HL(), z.GetPC())
	}

	// LDPIRX: an aligned 8-byte pattern indexed by E&7, A skipped.
	z = z80nCPU(0xED, 0xB7)
	mustLoad(z, 0x7008, []byte{0, 1, 2, 3, 4, 5, 6, 7})
	z.cpu.SetHL(0x700B) // any address inside the table
	z.cpu.SetDE(0x7105)
	z.cpu.SetBC(4)
	z.cpu.A = 6
	for i := 0; i < 4; i++ {
		step(t, z, 0xB7, i == 3)
	}
	got = []byte{z.GetMemory(0x7105), z.GetMemory(0x7106), z.GetMemory(0x7107), z.GetMemory(0x7108)}
	if string(got) != string([]byte{5, 0, 7, 0}) || z.cpu.HL() != 0x700B || z.cpu.DE() != 0x7109 {
		t.Fatalf("LDPIRX: % X HL %04X DE %04X", got, z.cpu.HL(), z.cpu.DE())
	}

	// LDWS: (DE) = (HL); INC L; INC D; flags of INC D ($7F -> $80).
	z = z80nCPU(0xED, 0xA5)
	z.SetMemory(0x70FF, 0x99)
	z.cpu.SetHL(0x70FF)
	z.cpu.SetDE(0x7F10)
	z.cpu.F = z80.FLAG_C | z80.FLAG_N
	step(t, z, 0xA5, false)
	if z.GetMemory(0x7F10) != 0x99 || z.cpu.HL() != 0x7000 || z.cpu.DE() != 0x8010 {
		t.Fatalf("LDWS: HL %04X DE %04X", z.cpu.HL(), z.cpu.DE())
	}
	if want := byte(z80.FLAG_S | z80.FLAG_H | z80.FLAG_V | z80.FLAG_C); z.cpu.F != want {
		t.Fatalf("LDWS flags %02X want %02X", z.cpu.F, want)
	}
}

func TestZ80NNextRegAndMMU(t *testing.T) {
	code := []byte{
		0xED, 0x91, 0x57, 0x20, // NEXTREG $57,$20: page $20 into $E000
		0xED, 0x91, 0x57, 0x01, // NEXTREG $57,1: page 1 back
		0x3E, 0x20, // LD A,$20
		0xED, 0x92, 0x56, // NEXTREG $56,A: page $20 into $C000
		0x01, 0x3B, 0x24, 0x3E, 0x07, 0xED, 0x79, // LD BC,$243B / LD A,7 / OUT (C),A
		0x01, 0x3B, 0x25, 0x3E, 0x03, 0xED, 0x79, // LD BC,$253B / LD A,3 / OUT (C),A
		0xED, 0x78, // IN A,(C)
	}
	z := z80nCPU(code...)
	z.SetMemory(0xE000, 0xAA)
	step(t, z, 0x91, false)
	if z.GetMemory(0xE000) != 0 {
		t.Fatalf("fresh page not zero")
	}
	z.SetMemory(0xE000, 0x55)
	step(t, z, 0x91, false)
	if z.GetMemory(0xE000) != 0xAA || z.NextPage(0x20, 0) != 0x55 || z.NextPage(1, 0) != 0xAA {
		t.Fatalf("MMU7 switch back: %02X", z.GetMemory(0xE000))
	}
	z.Step()
	step(t, z, 0x92, false)
	if z.GetMemory(0xC000) != 0x55 || z.NextReg(0x56) != 0x20 {
		t.Fatalf("MMU6 = page $20: %02X", z.GetMemory(0xC000))
	}
	for i := 0; i < 7; i++ {
		z.Step()
	}
	if z.NextReg(7) != 3 || z.cpu.A != 3 {
		t.Fatalf("port $243B/$253B: reg7 %02X A %02X", z.NextReg(7), z.cpu.A)
	}
	w := z.NextRegWrites()
	if len(w) != 4 || w[0] != (NextRegWrite{0x57, 0x20, 0}) || w[2].Reg != 0x56 || w[3] != (NextRegWrite{7, 3, w[3].Cycle}) {
		t.Fatalf("recorded writes %+v", w)
	}
}

// Without EnableZ80N the extension opcodes stay what a Z80 does with them:
// an 8 T-state no-op.
func TestZ80NOffIsZ80(t *testing.T) {
	z := NewRemogattoZ80()
	z.memory.SetROMEnd(0)
	mustLoad(z, z80nOrg, []byte{0xED, 0x30})
	z.SetPC(z80nOrg)
	z.cpu.D, z.cpu.E = 3, 4
	if n := z.Step(); n != 8 || z.cpu.DE() != 0x0304 || z.GetPC() != z80nOrg+2 {
		t.Fatalf("plain Z80 ED 30: %d T, DE %04X", n, z.cpu.DE())
	}
}

// mustLoad writes test bytes into emulator memory; a failure is a broken test fixture.
func mustLoad(z *RemogattoZ80, address uint16, data []byte) {
	if err := z.LoadMemory(address, data); err != nil {
		panic(err)
	}
}
