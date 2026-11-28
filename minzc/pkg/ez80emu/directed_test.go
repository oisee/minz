package ez80emu

import "testing"

// Directed tests: expectations taken from UM0077 text, for the behaviour the
// golden vectors cannot settle (the reference is unimplemented or disagrees,
// see DISAGREEMENTS.md) and for interrupts, traps and wait states, which the
// single-step vectors do not exercise.

const (
	adlOrg = 0x041000 // code origin in ADL mode
	z80Org = 0x1000   // code origin in Z80 mode (MBASE = 04h)
)

type rig struct {
	t   *testing.T
	c   *CPU
	b   *FlatBus
	in  map[uint16]byte
	out [][2]int
}

func newRig(t *testing.T, adl bool, code ...byte) *rig {
	r := &rig{t: t, b: &FlatBus{}, in: map[uint16]byte{}}
	r.b.In = func(p uint16) byte {
		if v, ok := r.in[p]; ok {
			return v
		}
		return 0xFF
	}
	r.b.Out = func(p uint16, v byte) { r.out = append(r.out, [2]int{int(p), int(v)}) }
	r.c = New(r.b)
	r.c.MBASE = 0x04
	r.c.ADL = adl
	if adl {
		r.c.PC = adlOrg
	} else {
		r.c.PC = z80Org
	}
	r.b.Load(r.c.PCAddr(), code)
	r.c.SPL = 0x07F000
	r.c.SPS = 0xF000
	return r
}

func (r *rig) step(n int) *rig {
	for i := 0; i < n; i++ {
		r.c.Step()
	}
	return r
}

func (r *rig) eq(name string, got, want uint64) {
	r.t.Helper()
	if got != want {
		r.t.Errorf("%s = %#x, want %#x", name, got, want)
	}
}

func (r *rig) mem(a uint32) uint64 { return uint64(r.b.Mem[a&0xFFFFFF]) }

func bo(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// --- Traps (UM0077 p.46) ---------------------------------------------------

func TestTrapADL(t *testing.T) {
	for _, code := range [][]byte{{0xED, 0x77}, {0xCB, 0x30}, {0xDD, 0x00}, {0xDD, 0xDD, 0x21}, {0xFD, 0xCB, 0x01, 0x07}, {0xED, 0x70}, {0xED, 0x71}, {0xED, 0x63}} {
		r := newRig(t, true, code...)
		r.step(1)
		r.eq("PC", uint64(r.c.PC), 0)
		r.eq("SPL", uint64(r.c.SPL), 0x07EFFD)
		r.eq("ret", r.mem(0x07EFFD)|r.mem(0x07EFFE)<<8|r.mem(0x07EFFF)<<16, adlOrg)
		r.eq("TrapAddr", uint64(r.c.TrapAddr), adlOrg)
	}
}

func TestTrapZ80MADL(t *testing.T) {
	r := newRig(t, false, 0xED, 0x77)
	r.c.MADL = true
	r.step(1)
	r.eq("PC", uint64(r.c.PC), 0)
	r.eq("SPS", uint64(r.c.SPS), 0xEFFE)
	r.eq("ret", r.mem(0x04EFFE)|r.mem(0x04EFFF)<<8, z80Org)
	r.eq("mode byte", r.mem(0x07EFFF), 2)
	r.eq("SPL", uint64(r.c.SPL), 0x07EFFF)
}

func TestTrapHook(t *testing.T) {
	r := newRig(t, true, 0x00, 0xED, 0x77)
	var at uint32
	r.c.OnTrap = func(_ *CPU, a uint32) bool { at = a; return true }
	r.c.Run(1000)
	r.eq("trap addr", uint64(at), adlOrg+1)
	r.eq("pending", bo(r.c.TrapPending), 1)
	r.eq("SPL untouched", uint64(r.c.SPL), 0x07F000)
}

// A suffix before an instruction it cannot affect is legal (UM0077 p.46).
func TestSuffixNoEffect(t *testing.T) {
	r := newRig(t, true, 0x40, 0x3F)
	r.c.F = 0
	r.step(1)
	r.eq("C", uint64(r.c.F&fC), 1)
	r.eq("PC", uint64(r.c.PC), adlOrg+2)
	r.eq("cycles", r.c.Cycles, 2)
}

// --- Suffix examples (UM0077 pp.20-22) -------------------------------------

func TestSuffixExamples(t *testing.T) {
	// LD.SIS HL,3456h in ADL mode: HL = 003456h (2 immediate bytes).
	r := newRig(t, true, 0x40, 0x21, 0x56, 0x34)
	r.c.HL = 0xABCDEF
	r.step(1)
	r.eq("HL", uint64(r.c.HL), 0x003456)
	r.eq("PC", uint64(r.c.PC), adlOrg+4)
	// LD.LIS HL,3456h in Z80 mode: HL = 003456h.
	r = newRig(t, false, 0x49, 0x21, 0x56, 0x34)
	r.c.HL = 0xABCDEF
	r.step(1)
	r.eq("HL", uint64(r.c.HL), 0x003456)
	// LD.SIL HL,123456h: fetches 3 bytes, keeps 16.
	r = newRig(t, false, 0x52, 0x21, 0x56, 0x34, 0x12)
	r.step(1)
	r.eq("HL", uint64(r.c.HL), 0x003456)
	r.eq("PC", uint64(r.c.PC), z80Org+5)
	// LD.SIL (123456h),HL writes to {MBASE,3456h} (p.22).
	r = newRig(t, true, 0x52, 0x22, 0x56, 0x34, 0x12)
	r.c.HL = 0x00BEEF
	r.step(1)
	r.eq("(04:3456)", r.mem(0x043456)|r.mem(0x043457)<<8, 0xBEEF)
	r.eq("(12:3456) untouched", r.mem(0x123456), 0)
}

// --- Mixed-mode CALL / RET (UM0077 Tables 14, 18) --------------------------

func TestCallISFromADL(t *testing.T) { // 49 CD: CALL.IS mn from ADL mode
	r := newRig(t, true, 0x49, 0xCD, 0x00, 0x20)
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 0)
	r.eq("PC", uint64(r.c.PC), 0x2000)
	r.eq("SPS", uint64(r.c.SPS), 0xEFFE)
	r.eq("ret lo", r.mem(0x04EFFE)|r.mem(0x04EFFF)<<8, (adlOrg+4)&0xFFFF)
	r.eq("SPL", uint64(r.c.SPL), 0x07EFFE)
	r.eq("mode", r.mem(0x07EFFE), 3)
	r.eq("ret hi", r.mem(0x07EFFF), 0x04)
	// RET.L (49 C9) from Z80 mode returns to ADL.
	r.b.Load(0x042000, []byte{0x49, 0xC9})
	r.step(1)
	r.eq("ADL after RET.L", bo(r.c.ADL), 1)
	r.eq("PC after RET.L", uint64(r.c.PC), adlOrg+4)
	r.eq("SPS after", uint64(r.c.SPS), 0xF000)
	r.eq("SPL after", uint64(r.c.SPL), 0x07F000)
}

func TestCallILFromZ80(t *testing.T) { // 52 CD: CALL.IL Mmn from Z80 mode
	r := newRig(t, false, 0x52, 0xCD, 0x00, 0x30, 0x05)
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 1)
	r.eq("PC", uint64(r.c.PC), 0x053000)
	r.eq("SPL", uint64(r.c.SPL), 0x07EFFD)
	r.eq("mode", r.mem(0x07EFFD), 2)
	r.eq("ret", r.mem(0x07EFFE)|r.mem(0x07EFFF)<<8, z80Org+5)
	r.eq("SPS untouched", uint64(r.c.SPS), 0xF000)
	// RET.L (5B C9) from ADL mode returns to Z80 mode, 2 bytes from SPL.
	r.b.Load(0x053000, []byte{0x5B, 0xC9})
	r.step(1)
	r.eq("ADL after", bo(r.c.ADL), 0)
	r.eq("PC after", uint64(r.c.PC), z80Org+5)
	r.eq("SPL after", uint64(r.c.SPL), 0x07F000)
}

func TestCallSISAndLIL(t *testing.T) {
	r := newRig(t, false, 0x40, 0xCD, 0x00, 0x20) // CALL.SIS from Z80 mode
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 0)
	r.eq("SPS", uint64(r.c.SPS), 0xEFFE)
	r.eq("mode on SPL", r.mem(0x07EFFF), 2)
	r = newRig(t, true, 0x5B, 0xCD, 0x00, 0x30, 0x05) // CALL.LIL from ADL mode
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 1)
	r.eq("SPL", uint64(r.c.SPL), 0x07EFFC)
	r.eq("mode", r.mem(0x07EFFC), 3)
	r.eq("ret", r.mem(0x07EFFD)|r.mem(0x07EFFE)<<8|r.mem(0x07EFFF)<<16, adlOrg+5)
	// CALL.IL cc,Mmn from Z80 mode loads all three address bytes (Table 47).
	r = newRig(t, false, 0x52, 0xC4, 0x00, 0x30, 0x05)
	r.c.F = 0
	r.step(1)
	r.eq("PC (CALL.IL NZ)", uint64(r.c.PC), 0x053000)
}

// --- RST (Table 17) and MADL (p.34) -----------------------------------------

func TestRST(t *testing.T) {
	r := newRig(t, false, 0x49, 0xCF) // RST.L 08h from Z80 mode
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 1)
	r.eq("PC", uint64(r.c.PC), 0x08)
	r.eq("mode", r.mem(0x07EFFD), 2)
	r.eq("ret", r.mem(0x07EFFE)|r.mem(0x07EFFF)<<8, z80Org+2)
	r = newRig(t, true, 0x52, 0xCF) // RST.S 08h from ADL mode
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 0)
	r.eq("PC", uint64(r.c.PC), 0x08)
	r.eq("SPS ret", r.mem(0x04EFFE)|r.mem(0x04EFFF)<<8, (adlOrg+2)&0xFFFF)
	r.eq("mode", r.mem(0x07EFFE), 3)
	r.eq("PCU", r.mem(0x07EFFF), 0x04)
	// Unsuffixed RST with MADL=1 also pushes the mode byte.
	r = newRig(t, true, 0xFF)
	r.c.MADL = true
	r.step(1)
	r.eq("SPL", uint64(r.c.SPL), 0x07EFFC)
	r.eq("mode", r.mem(0x07EFFC), 3)
	r.eq("cycles", r.c.Cycles, 7) // 1 fetch + 4 writes + 2 internal (UM0077 has no MADL row)
}

// --- JP with suffix (Tables 15, 16, 58) -------------------------------------

func TestJPSuffixes(t *testing.T) {
	r := newRig(t, false, 0x5B, 0xC3, 0x00, 0x30, 0x05) // JP.LIL from Z80
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 1)
	r.eq("PC", uint64(r.c.PC), 0x053000)
	r = newRig(t, true, 0x40, 0xC3, 0x00, 0x30) // JP.SIS from ADL
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 0)
	r.eq("PC", uint64(r.c.PC), 0x3000)
	r = newRig(t, false, 0x49, 0xE9) // JP.L (HL) from Z80 mode
	r.c.HL = 0x056789
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 1)
	r.eq("PC", uint64(r.c.PC), 0x056789)
	r = newRig(t, true, 0x52, 0xDD, 0xE9) // JP.S (IX) from ADL mode
	r.c.IX = 0x056789
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 0)
	r.eq("PC", uint64(r.c.PC), 0x6789)
	r.eq("cycles", r.c.Cycles, 5)               // UM0077 JP.S (IX/Y) row
	r = newRig(t, true, 0x40, 0xCA, 0x00, 0x30) // JP.SIS Z,mn from ADL (Table 58)
	r.c.F = fZ
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 0)
	r.eq("PC", uint64(r.c.PC), 0x3000)
}

// --- Register widths --------------------------------------------------------

func TestUpperByteRules(t *testing.T) {
	// EX (SP),HL in 16-bit mode keeps HLU (CEmu #427, hardware observation).
	r := newRig(t, false, 0xE3)
	r.c.HL = 0xAB1234
	r.b.Load(0x04F000, []byte{0x78, 0x56})
	r.step(1)
	r.eq("HL", uint64(r.c.HL), 0xAB5678)
	// Other 16-bit writes clear bits 23:16 (UM0077: undefined).
	r = newRig(t, false, 0x23) // INC HL
	r.c.HL = 0xAB1234
	r.step(1)
	r.eq("HL", uint64(r.c.HL), 0x001235)
	// 8-bit writes never touch the upper byte.
	r = newRig(t, true, 0x26, 0x00, 0x2E, 0x05) // LD H,0 / LD L,5
	r.c.HL = 0xAB1234
	r.step(2)
	r.eq("HL", uint64(r.c.HL), 0xAB0005)
}

func TestMLT(t *testing.T) {
	r := newRig(t, true, 0xED, 0x4C) // MLT BC
	r.c.BC = 0x12FF10
	r.step(1)
	r.eq("BC", uint64(r.c.BC), 0x000FF0)
	r.eq("cycles", r.c.Cycles, 6)
	r = newRig(t, false, 0x49, 0xED, 0x7C) // MLT.L SP in Z80 mode multiplies SPL
	r.c.SPL, r.c.SPS = 0x110203, 0x0405
	r.step(1)
	r.eq("SPL", uint64(r.c.SPL), 0x000006)
	r.eq("SPS", uint64(r.c.SPS), 0x0405)
}

func TestHalfCarry24(t *testing.T) {
	// UM0077 ADD HL,rr / ADC HL,ss: H = carry from bit 11 in both widths.
	r := newRig(t, true, 0x19) // ADD HL,DE
	r.c.HL, r.c.DE = 0x07F000, 0x001000
	r.step(1)
	r.eq("HL", uint64(r.c.HL), 0x080000)
	r.eq("H", uint64(r.c.F&fH), 0)
	r = newRig(t, true, 0xED, 0x5A) // ADC HL,DE
	r.c.HL, r.c.DE, r.c.F = 0x000FFF, 0x000001, 0
	r.step(1)
	r.eq("H", uint64(r.c.F&fH), fH)
	r.eq("HL", uint64(r.c.HL), 0x001000)
}

func TestIndexWrapZ80(t *testing.T) {
	// (IX+d) in Z80 mode is {MBASE, (IX+d)[15:0]}: it wraps inside the 64K page.
	r := newRig(t, false, 0xDD, 0x7E, 0x80) // LD A,(IX-128)
	r.c.IX = 0x000010
	r.b.Mem[0x04FF90] = 0x5A
	r.b.Mem[0x03FF90] = 0xA5
	r.step(1)
	r.eq("A", uint64(r.c.A), 0x5A)
}

func TestLDMB(t *testing.T) {
	r := newRig(t, false, 0xED, 0x6D) // LD MB,A in Z80 mode: two-cycle NOP
	r.c.A = 0x33
	r.step(1)
	r.eq("MB", uint64(r.c.MBASE), 0x04)
	r.eq("cycles", r.c.Cycles, 2)
	r = newRig(t, true, 0xED, 0x6D, 0xED, 0x6E)
	r.c.A = 0x33
	r.step(1)
	r.eq("MB", uint64(r.c.MBASE), 0x33)
	r.c.A = 0
	r.step(1)
	r.eq("A", uint64(r.c.A), 0x33)
}

func TestLDAIandIHL(t *testing.T) {
	// LD A,I / LD A,R copy IEF2 into P/V (UM0077 p.36, p.189, p.193).
	r := newRig(t, true, 0xED, 0x57)
	r.c.IEF1, r.c.IEF2 = true, false
	r.step(1)
	r.eq("PV", uint64(r.c.F&fPV), 0)
	r = newRig(t, true, 0xED, 0xC7, 0xED, 0xD7) // LD I,HL; LD HL,I
	r.c.HL = 0xAB8001
	r.step(1)
	r.eq("I", uint64(r.c.I), 0x8001)
	r.c.HL = 0
	r.c.IEF2 = true
	r.step(1)
	r.eq("HL", uint64(r.c.HL), 0x008001)
	r.eq("S", uint64(r.c.F&fS), fS)
	r.eq("PV", uint64(r.c.F&fPV), fPV)
}

// --- I/O and the instructions the reference does not implement --------------

func TestIN0andTSTIO(t *testing.T) {
	r := newRig(t, true, 0xED, 0x38, 0x42, 0xED, 0x74, 0x0F) // IN0 A,(42h); TSTIO 0Fh
	r.in[0x0042] = 0x81
	r.in[0x0099] = 0xF0
	r.c.BC = 0x123499
	r.c.F = 0xFF
	r.step(1)
	r.eq("A", uint64(r.c.A), 0x81)
	r.eq("F (S, P even, C kept; H, N reset)", uint64(r.c.F&0xD7), fS|fPV|fC)
	r.step(1)
	r.eq("F after TSTIO (Z, H, P)", uint64(r.c.F&0xD7), fZ|fH|fPV)
	r.eq("cycles", r.c.Cycles, 8)
}

func TestINIandOUTI(t *testing.T) {
	r := newRig(t, true, 0xED, 0xA2, 0xED, 0xA3) // INI; OUTI
	r.c.BC, r.c.HL, r.c.F = 0x000210, 0x050000, 0xFF&^(fZ|fN)
	r.in[0x0210] = 0x80
	r.step(1)
	r.eq("(HL)", r.mem(0x050000), 0x80) // port read before B decrements
	r.eq("B", uint64(r.c.BC>>8&0xFF), 1)
	r.eq("F (N set, Z reset, rest kept)", uint64(r.c.F&0xD7), (0xFF&^(fZ|fN)|fN)&0xD7)
	r.eq("cycles", r.c.Cycles, 5)
	r.step(1)
	r.eq("out", uint64(r.out[0][0]), 0x0110)
	r.eq("Z", uint64(r.c.F&fZ), fZ)
}

func TestBlockIOeZ80(t *testing.T) {
	// INIM: port {00h, C}, B--, C++, HL++.
	r := newRig(t, true, 0xED, 0x82)
	r.c.BC, r.c.HL = 0x000233, 0x050000
	r.in[0x0033] = 0x11
	r.step(1)
	r.eq("(HL)", r.mem(0x050000), 0x11)
	r.eq("BC", uint64(r.c.BC), 0x000134)
	r.eq("HL", uint64(r.c.HL), 0x050001)
	// OTIRX: port DE (fixed), BC--, HL++, repeat while BC != 0.
	r = newRig(t, true, 0xED, 0xC3)
	r.c.BC, r.c.DE, r.c.HL = 3, 0x0000A5, 0x050000
	r.b.Load(0x050000, []byte{1, 2, 3})
	r.c.Step()
	for r.c.PC == adlOrg {
		r.c.Step()
	}
	r.eq("outs", uint64(len(r.out)), 3)
	r.eq("port", uint64(r.out[2][0]), 0xA5)
	r.eq("BC", uint64(r.c.BC), 0)
	r.eq("Z", uint64(r.c.F&fZ), fZ)
	r.eq("cycles", r.c.Cycles, 2+3*3)
	// INI2R: port DE, DE++, HL++, BC--.
	r = newRig(t, true, 0xED, 0x94)
	r.c.BC, r.c.DE, r.c.HL = 2, 0x40, 0x050000
	r.in[0x40], r.in[0x41] = 7, 8
	for r.c.Step(); r.c.PC == adlOrg; r.c.Step() {
	}
	r.eq("mem", r.mem(0x050000)|r.mem(0x050001)<<8, 0x0807)
	r.eq("DE", uint64(r.c.DE), 0x42)
	// OUTI2: port BC, B--, C++, HL++.
	r = newRig(t, true, 0xED, 0xA4)
	r.c.BC, r.c.HL = 0x0510, 0x050000
	r.b.Mem[0x050000] = 0x99
	r.step(1)
	r.eq("port", uint64(r.out[0][0]), 0x0510)
	r.eq("BC", uint64(r.c.BC), 0x0411)
}

func TestSLP(t *testing.T) {
	r := newRig(t, true, 0xED, 0x76, 0x00)
	r.step(1)
	r.eq("halted", bo(r.c.Halted), 1)
	r.eq("cycles", r.c.Cycles, 2)
	r.step(3)
	r.eq("PC stays", uint64(r.c.PC), adlOrg+2)
}

func TestCPIRSuffixRepeats(t *testing.T) {
	// CPIR.L in Z80 mode: 24-bit HL/BC, every iteration keeps the suffix.
	r := newRig(t, false, 0x49, 0xED, 0xB1)
	r.c.A, r.c.BC, r.c.HL = 0x77, 0x010000, 0x050000
	r.b.Mem[0x050004] = 0x77
	start := r.c.PC
	for r.c.Step(); r.c.PC == start; r.c.Step() {
	}
	r.eq("HL", uint64(r.c.HL), 0x050005)
	r.eq("BC", uint64(r.c.BC), 0x00FFFB)
	r.eq("Z", uint64(r.c.F&fZ), fZ)
	r.eq("cycles", r.c.Cycles, 2+3*5) // UM0077 CPIR.L: 2 + 3*n
}

func TestLDIRInterruptible(t *testing.T) {
	// An interrupt between LDIR iterations pushes the LDIR address; the
	// instruction resumes after RET.
	r := newRig(t, true, 0xED, 0xB0, 0x00)
	r.c.BC, r.c.HL, r.c.DE = 4, 0x050000, 0x060000
	r.c.IM, r.c.IEF1, r.c.IEF2 = 1, true, true
	r.b.Load(0x38, []byte{0xFB, 0xC9}) // EI; RET
	r.step(2)
	r.c.SetIRQ(true, 0)
	r.step(1) // interrupt entry
	r.eq("PC", uint64(r.c.PC), 0x38)
	r.eq("pushed", r.mem(r.c.SPL)|r.mem(r.c.SPL+1)<<8|r.mem(r.c.SPL+2)<<16, adlOrg)
	r.c.SetIRQ(false, 0)
	r.step(2) // EI; RET
	for r.c.PC == adlOrg {
		r.c.Step()
	}
	r.eq("BC", uint64(r.c.BC), 0)
	r.eq("DE", uint64(r.c.DE), 0x060004)
}

// --- Interrupts (Tables 21, 23) --------------------------------------------

func TestIM1ADLAndMixed(t *testing.T) {
	r := newRig(t, true, 0x00, 0x00)
	r.c.IM, r.c.IEF1, r.c.IEF2 = 1, true, true
	r.c.SetIRQ(true, 0)
	r.step(1)
	r.eq("PC", uint64(r.c.PC), 0x38)
	r.eq("SPL", uint64(r.c.SPL), 0x07EFFD)
	r.eq("IEF1", bo(r.c.IEF1), 0)
	// MADL=1 from Z80 mode: PC[15:0] and 02h on SPL, ISR in ADL mode.
	r = newRig(t, false, 0x00)
	r.c.IM, r.c.IEF1, r.c.MADL = 1, true, true
	r.c.SetIRQ(true, 0)
	r.step(1)
	r.eq("ADL", bo(r.c.ADL), 1)
	r.eq("PC", uint64(r.c.PC), 0x38)
	r.eq("mode", r.mem(0x07EFFD), 2)
	r.eq("ret", r.mem(0x07EFFE)|r.mem(0x07EFFF)<<8, z80Org)
	r.eq("SPS untouched", uint64(r.c.SPS), 0xF000)
	// RETI.L returns to Z80 mode.
	r.b.Load(0x38, []byte{0x5B, 0xED, 0x4D})
	r.c.SetIRQ(false, 0)
	r.step(1)
	r.eq("ADL after RETI.L", bo(r.c.ADL), 0)
	r.eq("PC after RETI.L", uint64(r.c.PC), z80Org)
}

func TestEIDelayAndHalt(t *testing.T) {
	r := newRig(t, true, 0xFB, 0x76, 0x00) // EI; HALT
	r.c.IM = 1
	r.c.SetIRQ(true, 0)
	r.step(1) // EI
	r.step(1) // HALT executes: the interrupt is not taken right after EI
	r.eq("halted", bo(r.c.Halted), 1)
	r.step(1) // interrupt wakes the CPU
	r.eq("PC", uint64(r.c.PC), 0x38)
	r.eq("pushed (after HALT)", r.mem(r.c.SPL)|r.mem(r.c.SPL+1)<<8|r.mem(r.c.SPL+2)<<16, adlOrg+2)
}

func TestNMIAndRETN(t *testing.T) {
	r := newRig(t, true, 0x00)
	r.c.IEF1, r.c.IEF2 = true, true
	r.b.Load(0x66, []byte{0xED, 0x45})
	r.c.NMI()
	r.step(1)
	r.eq("PC", uint64(r.c.PC), 0x66)
	r.eq("IEF1", bo(r.c.IEF1), 0)
	r.eq("IEF2", bo(r.c.IEF2), 1)
	r.step(1)
	r.eq("PC back", uint64(r.c.PC), adlOrg)
	r.eq("IEF1 restored", bo(r.c.IEF1), 1)
	// RETI does not copy IEF2 into IEF1 (UM0077 Table 19 names it only for RETN).
	r = newRig(t, true, 0xED, 0x4D)
	r.c.IEF1, r.c.IEF2 = false, true
	r.b.Load(0x07F000, []byte{0, 0x20, 0x04})
	r.step(1)
	r.eq("IEF1 after RETI", bo(r.c.IEF1), 0)
}

func TestIM2Stub(t *testing.T) {
	r := newRig(t, true, 0x00)
	r.c.IM, r.c.IEF1, r.c.I = 2, true, 0x0009
	r.b.Load(0x000910, []byte{0x00, 0x30, 0x05})
	r.c.SetIRQ(true, 0x10)
	r.step(1)
	r.eq("PC", uint64(r.c.PC), 0x053000)
}

// --- Wait states ---------------------------------------------------------

func TestWaitStates(t *testing.T) {
	r := newRig(t, true, 0x7E) // LD A,(HL)
	r.c.HL = 0x200000
	r.b.Regions = []WaitRegion{{Start: 0x200000, End: 0x2FFFFF, Read: 4}, {Start: 0x040000, End: 0x04FFFF, Read: 1}}
	r.step(1)
	r.eq("cycles", r.c.Cycles, 2+1+4) // fetch (1 + 1 wait) + read (1 + 4 waits)
	r = newRig(t, true, 0xD3, 0x10)   // OUT (10h),A
	r.b.IOWait = 3
	r.step(1)
	r.eq("cycles", r.c.Cycles, 3+3)
}
