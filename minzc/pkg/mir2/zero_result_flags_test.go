package mir2

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80asm"
)

// Zero tests of byte results that read the Z flag left by the producer
// (zero_result_flags.go). Every test runs the emitted code on the emulator for
// all pairs of flagCopyValues (x in A, y in C) and compares A with a Go model;
// the shape checks then say whether the test was taken from the flags.

func TestZeroFlagsWithdrawnBy(t *testing.T) {
	for line, want := range map[string]bool{
		// Flag-preserving, straight-line forms keep the published Z.
		"    LD A, H":           false,
		"    LD D, A    ; save": false,
		"    LD (0x8000), A":    false,
		"    LD A, (IX+3)":      false,
		"    LD B, 0":           false,
		"    PUSH BC":           false,
		"    PUSH AF":           false,
		"    POP HL":            false,
		"    EX DE, HL":         false,
		"    INC HL":            false,
		"    DEC BC":            false,
		"    ADD HL, DE":        false, // 16-bit ADD leaves Z alone
		"    CPL":               false,
		"    SCF":               false,
		"    CCF":               false,
		"    RLCA":              false,
		"    RES 3, B":          false,
		"    SET 3, (HL)":       false,
		"    OUT (C), A":        false,
		"    ; a comment":       false,
		"":                      false,
		// Z writers.
		"    LD A, I":    true,
		"    LD A, R":    true,
		"    POP AF":     true,
		"    EX AF, AF'": true,
		"    AND A":      true,
		"    OR A":       true,
		"    XOR A":      true,
		"    CP 0":       true,
		"    SUB B":      true,
		"    ADD A, 3":   true,
		"    SBC A, A":   true,
		"    INC B":      true,
		"    DEC E":      true,
		"    INC (HL)":   true,
		"    BIT 0, A":   true,
		"    NEG":        true,
		"    DAA":        true,
		"    SRL A":      true,
		"    RL B":       true,
		"    IN A, (C)":  true,
		"    ADC HL, DE": true,
		"    SBC HL, DE": true,
		// Control transfers, joins, patch sites and unknown text.
		"    CALL foo":     true,
		"    JR NZ, .x":    true,
		"    JP .x":        true,
		"    RET Z":        true,
		"    RET":          true,
		"    DJNZ .loop":   true,
		"    RST 0x38":     true,
		"    HALT":         true,
		".label:":          true,
		".label: LD A, B":  true,
		"foo_imm  EQU $-1": true,
		"    DB 0x3E":      true,
		"    UNKNOWNOP A":  true,
	} {
		if got := zeroFlagsWithdrawnBy(line); got != want {
			t.Errorf("zeroFlagsWithdrawnBy(%q) = %v, want %v", line, got, want)
		}
	}
}

// zeroTestFn is flagfn(x in A, y in C) -> A:
//
//	entry: r = op x, rhs; [extra]; z = const 0; p = cmp cond r', z; br_if p, yes, no
//	yes:   ret x
//	no:    ret no(x, r)
//
// where r' is r, or x when testOperand is set.
type zeroTestFn struct {
	op          Op
	constRHS    int64 // > 0: rhs is this constant instead of y
	cond        CmpCond
	srcTy       Ty
	rHome       string
	testOperand bool // compare x instead of r
	clobber     bool // t = add x, y (in E) between r and the comparison; no returns t
	shiftClob   bool // with clobber: t = shl x, 1 instead (not a publishing producer)
	noReturnsR  bool // the no arm returns r (r live after the comparison)
}

func (c zeroTestFn) build() (*Module, map[Reg]PhysLoc) {
	m := &Module{Name: "zeroflags"}
	f := m.AddFunc("flagfn")
	f.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}
	b := NewBuilder(f)
	x := b.Param("x", TyU8, ClassAcc)
	y := b.Param("y", TyU8, ClassGeneral)
	b.SwitchToNewBlock("entry")
	locs := map[Reg]PhysLoc{x: reg8("A"), y: reg8("C")}
	rhs := y
	if c.constRHS > 0 {
		rhs = b.Const(c.constRHS, TyU8, ClassGeneral)
		locs[rhs] = reg8("B")
	}
	r := b.BinOp(c.op, x, rhs, TyU8, ClassGeneral)
	locs[r] = reg8(c.rHome)
	var tr Reg
	if c.clobber {
		if c.shiftClob {
			one := b.Const(1, TyU8, ClassGeneral)
			locs[one] = reg8("H")
			tr = b.Shl(x, one, TyU8, ClassGeneral)
		} else {
			tr = b.Add(x, y, TyU8, ClassGeneral)
		}
		locs[tr] = reg8("E")
	}
	z := b.Const(0, TyU8, ClassGeneral)
	locs[z] = reg8("L")
	tested := r
	if c.testOperand {
		tested = x
	}
	p := b.Cmp(c.cond, tested, z, ClassFlag, false)
	b.Cur.Insts[len(b.Cur.Insts)-1].SrcTy = c.srcTy
	locs[p] = PhysLoc{Kind: LocFlag, Name: "F"}
	b.BrIf(p, "yes", nil, "no", nil)
	b.SwitchToNewBlock("yes")
	b.Ret(x)
	b.SwitchToNewBlock("no")
	switch {
	case c.clobber:
		b.Ret(tr)
	case c.noReturnsR:
		b.Ret(r)
	default:
		one := b.Const(1, TyU8, ClassGeneral)
		locs[one] = reg8("B")
		x1 := b.Add(x, one, TyU8, ClassAcc)
		locs[x1] = reg8("A")
		b.Ret(x1)
	}
	return m, locs
}

func (c zeroTestFn) want(x, y byte) byte {
	rhs := y
	if c.constRHS > 0 {
		rhs = byte(c.constRHS)
	}
	var r byte
	switch c.op {
	case OpAnd:
		r = x & rhs
	case OpOr:
		r = x | rhs
	case OpXor:
		r = x ^ rhs
	case OpAdd:
		r = x + rhs
	case OpSub:
		r = x - rhs
	}
	v := r
	if c.testOperand {
		v = x
	}
	var holds bool
	switch c.cond {
	case CmpEq, CmpUle:
		holds = v == 0
	case CmpNe, CmpUgt:
		holds = v != 0
	case CmpUlt:
		holds = false
	case CmpUge:
		holds = true
	case CmpLe:
		holds = int8(v) <= 0
	case CmpGt:
		holds = int8(v) > 0
	case CmpLt:
		holds = int8(v) < 0
	case CmpGe:
		holds = int8(v) >= 0
	}
	// A comparison without an operand type orders unsigned (isSignedOrdering).
	if c.srcTy == nil || !IsSigned(c.srcTy) {
		switch c.cond {
		case CmpLe:
			holds = v == 0
		case CmpGt:
			holds = v != 0
		case CmpLt:
			holds = false
		case CmpGe:
			holds = true
		}
	}
	switch {
	case holds:
		return x
	case c.clobber && c.shiftClob:
		return x << 1
	case c.clobber:
		return x + y
	case c.noReturnsR:
		return r
	}
	return x + 1
}

var zeroTestRe = regexp.MustCompile(`(?m)^\s+(AND A|OR A|CP 0|CP [A-L]|BIT )`)

// testedAfterProducer reports whether the body tests a value after the
// producer's own flag writer (the first AND/OR/XOR/ADD/SUB/INC/DEC line).
func testedAfterProducer(body string) bool {
	return zeroTestRe.MatchString(body)
}

func zeroTestName(c zeroTestFn) string {
	return fmt.Sprintf("%v_%v_%v_k%d_%s", c.op, c.cond, c.srcTy, c.constRHS, c.rHome)
}

// Positive: the comparison takes Z from the producer, and a result read by
// nothing but the comparison is not copied to its home.
func TestZeroResultCmpReusesProducerFlags(t *testing.T) {
	var cases []zeroTestFn
	for _, op := range []Op{OpAnd, OpOr, OpXor, OpAdd, OpSub} {
		for _, cond := range []CmpCond{CmpEq, CmpNe, CmpUgt, CmpUle, CmpGt, CmpLe} {
			cases = append(cases, zeroTestFn{op: op, cond: cond, srcTy: TyU8, rHome: "D"})
		}
	}
	// INC/DEC of the result's home (byteSmallStep) set Z from the result too.
	for _, op := range []Op{OpAdd, OpSub} {
		for _, cond := range []CmpCond{CmpEq, CmpNe} {
			cases = append(cases, zeroTestFn{op: op, constRHS: 1, cond: cond, srcTy: TyU8, rHome: "D"})
		}
	}
	for _, c := range cases {
		t.Run(zeroTestName(c), func(t *testing.T) {
			m, locs := c.build()
			asm := flagCopyRun(t, m, locs, c.want)
			body := funcText(asm, "flagfn")
			if testedAfterProducer(body) {
				t.Fatalf("zero test emitted although the producer set Z:\n%s", body)
			}
			// INC/DEC step the copy in its home; only a copy after an
			// accumulator op is removable.
			if c.constRHS == 0 && strings.Contains(body, "LD D, A") {
				t.Fatalf("dead copy of the result kept:\n%s", body)
			}
		})
	}
}

// The result is read after the comparison: Z is still reused, the copy stays.
func TestZeroResultCmpKeepsLiveResultCopy(t *testing.T) {
	for _, op := range []Op{OpAnd, OpOr, OpXor} {
		for _, cond := range []CmpCond{CmpEq, CmpNe} {
			c := zeroTestFn{op: op, cond: cond, srcTy: TyU8, rHome: "D", noReturnsR: true}
			t.Run(zeroTestName(c), func(t *testing.T) {
				m, locs := c.build()
				asm := flagCopyRun(t, m, locs, c.want)
				body := funcText(asm, "flagfn")
				if testedAfterProducer(body) {
					t.Fatalf("zero test emitted although the producer set Z:\n%s", body)
				}
				if !strings.Contains(body, "LD D, A") {
					t.Fatalf("copy of a live result dropped:\n%s", body)
				}
			})
		}
	}
}

// Negative cases: each must emit its own test and compute the right answer.
func TestZeroResultCmpNegative(t *testing.T) {
	cases := []struct {
		name string
		c    zeroTestFn
	}{
		// A flag-writing instruction (ADD) between producer and comparison.
		{"clobber", zeroTestFn{op: OpAnd, cond: CmpEq, srcTy: TyU8, rHome: "D", clobber: true}},
		{"clobber-ne", zeroTestFn{op: OpOr, cond: CmpNe, srcTy: TyU8, rHome: "D", clobber: true}},
		// A flag writer that is not itself a published producer (a shift).
		{"clobber-shift", zeroTestFn{op: OpAnd, cond: CmpEq, srcTy: TyU8, rHome: "D", clobber: true, shiftClob: true}},
		{"clobber-shift-ne", zeroTestFn{op: OpXor, cond: CmpNe, srcTy: TyU8, rHome: "D", clobber: true, shiftClob: true}},
		// The comparison tests the operand, not the result.
		{"operand", zeroTestFn{op: OpAnd, cond: CmpEq, srcTy: TyU8, rHome: "D", testOperand: true}},
		{"operand-ne", zeroTestFn{op: OpXor, cond: CmpNe, srcTy: TyU8, rHome: "D", testOperand: true}},
		// Carry predicates: INC/DEC leave C alone, so Ult/Uge must not reuse.
		{"carry-ult-inc", zeroTestFn{op: OpAdd, constRHS: 1, cond: CmpUlt, srcTy: TyU8, rHome: "D"}},
		{"carry-uge-dec", zeroTestFn{op: OpSub, constRHS: 1, cond: CmpUge, srcTy: TyU8, rHome: "D"}},
		{"carry-ult-and", zeroTestFn{op: OpAnd, cond: CmpUlt, srcTy: TyU8, rHome: "D"}},
		// Signed orderings read S and P/V, not Z.
		{"signed-gt", zeroTestFn{op: OpAnd, cond: CmpGt, srcTy: TyI8, rHome: "D"}},
		{"signed-le", zeroTestFn{op: OpSub, cond: CmpLe, srcTy: TyI8, rHome: "D"}},
		{"signed-lt", zeroTestFn{op: OpXor, cond: CmpLt, srcTy: TyI8, rHome: "D"}},
		{"signed-ge-inc", zeroTestFn{op: OpAdd, constRHS: 1, cond: CmpGe, srcTy: TyI8, rHome: "D"}},
		// Unknown signedness: Gt/Le are not assumed unsigned.
		{"nil-type-gt", zeroTestFn{op: OpAnd, cond: CmpGt, rHome: "D"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, locs := tc.c.build()
			asm := flagCopyRun(t, m, locs, tc.c.want)
			body := funcText(asm, "flagfn")
			if tc.c.cond == CmpUlt || tc.c.cond == CmpUge || tc.c.srcTy == nil && tc.c.cond != CmpEq {
				return // the answer is what matters; the test may be any form
			}
			if !testedAfterProducer(body) {
				t.Fatalf("no zero test emitted:\n%s", body)
			}
		})
	}
}

// A comparison with a nonzero constant is not a zero test.
func TestZeroResultCmpNonzeroConstant(t *testing.T) {
	m := &Module{Name: "zeroflags"}
	f := m.AddFunc("flagfn")
	f.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}
	b := NewBuilder(f)
	x := b.Param("x", TyU8, ClassAcc)
	y := b.Param("y", TyU8, ClassGeneral)
	b.SwitchToNewBlock("entry")
	r := b.And(x, y, TyU8, ClassGeneral)
	k := b.Const(1, TyU8, ClassGeneral)
	p := b.Cmp(CmpEq, r, k, ClassFlag, false)
	b.Cur.Insts[len(b.Cur.Insts)-1].SrcTy = TyU8
	b.BrIf(p, "yes", nil, "no", nil)
	b.SwitchToNewBlock("yes")
	b.Ret(x)
	b.SwitchToNewBlock("no")
	b.Ret(r)
	locs := map[Reg]PhysLoc{x: reg8("A"), y: reg8("C"), r: reg8("D"), k: reg8("L"), p: {Kind: LocFlag, Name: "F"}}
	flagCopyRun(t, m, locs, func(x, y byte) byte {
		if x&y == 1 {
			return x
		}
		return x & y
	})
}

// A 16-bit AND sets no flags for its result (AND works on bytes): its zero
// test must be emitted.
func TestZeroResultCmpWordNotReused(t *testing.T) {
	for _, cond := range []CmpCond{CmpEq, CmpNe} {
		m := &Module{Name: "zeroflags"}
		f := m.AddFunc("flagfn")
		f.Contract.Returns = []Return{{Ty: TyU16, Class: ClassGeneral}}
		b := NewBuilder(f)
		x := b.Param("x", TyU16, ClassGeneral)
		y := b.Param("y", TyU16, ClassGeneral)
		b.SwitchToNewBlock("entry")
		r := b.And(x, y, TyU16, ClassGeneral)
		z := b.Const(0, TyU16, ClassGeneral)
		p := b.Cmp(cond, r, z, ClassFlag, false)
		b.Cur.Insts[len(b.Cur.Insts)-1].SrcTy = TyU16
		b.BrIf(p, "yes", nil, "no", nil)
		b.SwitchToNewBlock("yes")
		b.Ret(x)
		b.SwitchToNewBlock("no")
		b.Ret(r)
		locs := map[Reg]PhysLoc{x: {Kind: LocReg, Name: "HL"}, y: {Kind: LocReg, Name: "DE"}, r: {Kind: LocReg, Name: "BC"},
			z: {Kind: LocReg, Name: "BC"}, p: {Kind: LocFlag, Name: "F"}}
		asm, err := Z80Codegen(m, &AllocResult{Locs: locs})
		if err != nil {
			t.Fatal(err)
		}
		bin, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\nCALL flagfn\nHALT\n" + asm)
		if err != nil || len(bin.Errors) > 0 {
			t.Fatalf("assemble: %v %v\n%s", err, bin.Errors, asm)
		}
		for _, xv := range []uint16{0, 1, 0x00FF, 0x0100, 0x8000, 0xFF00, 0xFFFF, 0x1234} {
			for _, yv := range []uint16{0, 1, 0x00FF, 0x0100, 0x8000, 0xFF00, 0xFFFF, 0xEDCB} {
				z := emulator.NewRemogattoZ80()
				z.Reset()
				z.LoadMemory(0x8000, bin.Binary)
				z.SetRegisters(emulator.Registers{PC: 0x8000, SP: 0xff00, HL: xv, DE: yv, BC: 0x5555})
				for n := 0; !z.IsHalted(); n++ {
					if n >= 2000 {
						t.Fatalf("no HALT\n%s", asm)
					}
					z.Step()
				}
				r := xv & yv
				holds := r == 0
				if cond == CmpNe {
					holds = !holds
				}
				want := r
				if holds {
					want = xv
				}
				if got := z.GetRegisters().HL; got != want {
					t.Fatalf("cond %v x=%04x y=%04x: HL=%04x want %04x\n%s", cond, xv, yv, got, want, asm)
				}
			}
		}
	}
}
