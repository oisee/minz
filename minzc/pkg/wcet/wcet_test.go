package wcet

import (
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80asm"
)

const origin = 0x8000

func build(t *testing.T, asm string) (*Program, string) {
	t.Helper()
	source := "ORG 0x8000\n" + asm
	r, err := z80asm.NewAssembler().AssembleString(source)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) > 0 {
		t.Fatal(r.Errors)
	}
	p, err := Build(source, r, origin, false)
	if err != nil {
		t.Fatal(err)
	}
	return p, source
}

// at returns the address of a symbol given by name or by local suffix.
func at(t *testing.T, p *Program, name string) int {
	t.Helper()
	if pc, ok := p.Symbols[name]; ok {
		return pc
	}
	found := -1
	for symbol, pc := range p.Symbols {
		if strings.HasSuffix(symbol, name) && strings.Contains(symbol, ".") {
			if found >= 0 && found != pc {
				t.Fatalf("ambiguous label %s", name)
			}
			found = pc
		}
	}
	if found < 0 {
		t.Fatalf("no label %s", name)
	}
	return found
}

func analyze(t *testing.T, asm string, loops map[string]LoopBound, guards map[string]string) (*Report, *Program) {
	t.Helper()
	p, _ := build(t, asm)
	facts := Facts{Loops: map[int]LoopBound{}, Guards: map[int]int{}}
	for label, b := range loops {
		facts.Loops[at(t, p, label)] = b
	}
	for s, h := range guards {
		facts.Guards[at(t, p, s)] = at(t, p, h)
	}
	return Analyze(p, facts, "z80"), p
}

func get(t *testing.T, r *Report, name string) FuncCost {
	t.Helper()
	f, ok := r.Function(name)
	if !ok {
		t.Fatalf("no function %s in %+v", name, r.Functions)
	}
	return f
}

// expect checks [min, max]; max < 0 expects an unbounded function whose
// reasons contain reason.
func expect(t *testing.T, f FuncCost, min, max int64, reason string) {
	t.Helper()
	if f.Min != min {
		t.Errorf("%s: min %d, want %d (%+v)", f.Name, f.Min, min, f)
	}
	if max >= 0 {
		if f.Max == nil || *f.Max != max || f.Status != "bounded" || len(f.Reasons) != 0 {
			t.Errorf("%s: want bounded max %d, got %+v", f.Name, max, f)
		}
		return
	}
	if f.Max != nil || f.Status != "unbounded" {
		t.Errorf("%s: want unbounded, got %+v", f.Name, f)
	}
	found := false
	for _, r := range f.Reasons {
		if strings.Contains(r, reason) {
			found = true
		}
	}
	if !found {
		t.Errorf("%s: reasons %q lack %q", f.Name, f.Reasons, reason)
	}
}

// measure runs the function at entry on the emulator until it returns and
// returns its T-states, first instruction to RET inclusive.
func measure(t *testing.T, p *Program, entry int, setup func(*emulator.RemogattoZ80)) int {
	t.Helper()
	z := emulator.NewRemogattoZ80()
	mem := z.Memory()
	for i := range mem {
		mem[i] = 0
	}
	copy(mem[origin:], p.Binary)
	mem[0xeffe], mem[0xefff] = 0x00, 0xf1
	z.SetRegisters(emulator.Registers{PC: uint16(entry), SP: 0xeffe})
	if setup != nil {
		setup(z)
	}
	start := z.GetCycles()
	for steps := 0; z.GetPC() != 0xf100; steps++ {
		if steps > 1_000_000 {
			t.Fatal("no return")
		}
		z.Step()
	}
	return z.GetCycles() - start
}

func within(t *testing.T, f FuncCost, got int) {
	t.Helper()
	if int64(got) < f.Min || f.Max != nil && int64(got) > *f.Max {
		t.Fatalf("%s: measured %d T outside [%d, %v]", f.Name, got, f.Min, f.Max)
	}
}

func TestStraightLine(t *testing.T) {
	r, _ := analyze(t, "; fun f()\nf:\n    LD A, 1\n    RET\n", nil, nil)
	expect(t, get(t, r, "f"), 17, 17, "")
}

func TestBranchCosts(t *testing.T) {
	asm := `; fun f()
f:
    AND A
    JR Z, .z
    LD A, 1
    RET
.z:
    XOR A
    RET
; fun g()
g:
    AND A
    RET Z
    INC A
    RET
; fun h()
h:
    AND A
    JP NZ, .n
    NOP
.n:
    RET
`
	r, p := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "f"), 4+7+7+10, 4+12+4+10, "")
	expect(t, get(t, r, "g"), 4+11, 4+5+4+10, "")
	expect(t, get(t, r, "h"), 4+10+10, 4+10+4+10, "")
	for _, a := range []byte{0, 1, 255} {
		for _, name := range []string{"f", "g", "h"} {
			within(t, get(t, r, name), measure(t, p, at(t, p, name), func(z *emulator.RemogattoZ80) { setReg8(t, z, "A", a) }))
		}
	}
}

const topTested = `; fun f()
f:
    LD B, 0
.h:
    LD A, B
    CP 10
    JR NC, .x
    INC B
    JR .h
.x:
    RET
`

func TestLoopWithProvedTrips(t *testing.T) {
	r, p := analyze(t, topTested, map[string]LoopBound{".h": {Trips: 10}}, nil)
	f := get(t, r, "f")
	want := int64(7 + 10*(4+7+7+4+12) + 4 + 7 + 12 + 10)
	expect(t, f, want, want, "")
	within(t, f, measure(t, p, at(t, p, "f"), nil))
	if len(f.Loops) != 1 || f.Loops[0].Label != ".h" || f.Loops[0].Trips == nil || *f.Loops[0].Trips != [2]int64{10, 10} || *f.Loops[0].Iter[0] != 34 || *f.Loops[0].Iter[1] != 34 {
		t.Fatalf("loop report %+v", f.Loops)
	}
}

func TestLoopWithoutProofIsUnbounded(t *testing.T) {
	r, _ := analyze(t, topTested, nil, nil)
	f := get(t, r, "f")
	// The minimum takes the exit at the first test.
	expect(t, f, 7+4+7+12+10, -1, "loop at .h: trip count not proved")
	if len(f.Loops) != 1 || f.Loops[0].Trips != nil {
		t.Fatalf("loop report %+v", f.Loops)
	}
}

func TestCountedDJNZLoop(t *testing.T) {
	asm := "; fun f()\nf:\n    LD B, 5\n.l:\n    NOP\n    DJNZ .l\n    RET\n"
	r, p := analyze(t, asm, map[string]LoopBound{".l": {Trips: 5, Counted: true}}, nil)
	f := get(t, r, "f")
	want := int64(7 + 4*(4+13) + 4 + 8 + 10)
	expect(t, f, want, want, "")
	if got := measure(t, p, at(t, p, "f"), nil); int64(got) != want {
		t.Fatalf("emulator %d, model %d", got, want)
	}
}

func TestEarlyExitMinAndMax(t *testing.T) {
	asm := `; fun f()
f:
    LD B, 8
.l:
    LD A, (HL)
    INC HL
    CP C
    RET Z
    DJNZ .l
    XOR A
    RET
`
	r, p := analyze(t, asm, map[string]LoopBound{".l": {Trips: 8, Counted: true}}, nil)
	f := get(t, r, "f")
	// Min: the early return in the first iteration. Max: seven full
	// iterations, then the longer of the two ways out.
	min := int64(7 + 7 + 6 + 4 + 11)
	max := int64(7 + 7*(7+6+4+5+13) + 7 + 6 + 4 + 5 + 8 + 4 + 10)
	expect(t, f, min, max, "")
	if lp := f.Loops[0]; *lp.Trips != [2]int64{1, 8} {
		t.Fatalf("loop report %+v", lp)
	}
	rng := rand.New(rand.NewSource(1))
	for i := 0; i < 50; i++ {
		c := byte(rng.Intn(4))
		data := make([]byte, 8)
		for k := range data {
			data[k] = byte(rng.Intn(6))
		}
		within(t, f, measure(t, p, at(t, p, "f"), func(z *emulator.RemogattoZ80) {
			copy(z.Memory()[0x9000:], data)
			z.SetRegisters(emulator.Registers{PC: uint16(at(t, p, "f")), SP: 0xeffe, HL: 0x9000, BC: uint16(c)})
		}))
	}
}

func TestNestedLoops(t *testing.T) {
	asm := `; fun f()
f:
    LD C, 3
.o:
    LD B, 4
.i:
    NOP
    DJNZ .i
    DEC C
    JR NZ, .o
    RET
`
	r, p := analyze(t, asm, map[string]LoopBound{".o": {Trips: 3, Counted: true}, ".i": {Trips: 4, Counted: true}}, nil)
	f := get(t, r, "f")
	inner := int64(3*(4+13) + 4 + 8)
	iter := 7 + inner + 4
	want := 7 + 2*(iter+12) + iter + 7 + 10
	expect(t, f, want, want, "")
	if got := measure(t, p, at(t, p, "f"), nil); int64(got) != want {
		t.Fatalf("emulator %d, model %d", got, want)
	}
	// The image alone proves both counters (counter loops).
	r, _ = analyze(t, asm, nil, nil)
	expect(t, get(t, r, "f"), want, want, "")
	// One proof missing: the function is unbounded, naming that loop.
	r, _ = analyze(t, strings.Replace(asm, "LD B, 4", "LD B, (HL)", 1), map[string]LoopBound{".o": {Trips: 3, Counted: true}}, nil)
	expect(t, get(t, r, "f"), get(t, r, "f").Min, -1, "loop at .i: trip count not proved")
}

func TestCalls(t *testing.T) {
	asm := `; fun g()
g:
    LD A, 1
    RET
; fun fa()
fa:
    CALL g
    RET
; fun cz()
cz:
    AND A
    CALL Z, g
    RET
; fun tail()
tail:
    LD A, 2
    JP g
; fun two()
two:
    CALL fa
    CALL cz
    RET
`
	r, p := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "g"), 17, 17, "")
	expect(t, get(t, r, "fa"), 17+17+10, 17+17+10, "")
	expect(t, get(t, r, "cz"), 4+10+10, 4+17+17+10, "")
	expect(t, get(t, r, "tail"), 7+10+17, 7+10+17, "")
	expect(t, get(t, r, "two"), 17+44+17+24+10, 17+44+17+48+10, "")
	if cs := get(t, r, "two").Callees; strings.Join(cs, ",") != "cz,fa" {
		t.Fatalf("callees %v", cs)
	}
	if cs := get(t, r, "tail").Callees; strings.Join(cs, ",") != "g" {
		t.Fatalf("callees %v", cs)
	}
	for _, a := range []byte{0, 1} {
		for _, name := range []string{"fa", "cz", "tail", "two"} {
			within(t, get(t, r, name), measure(t, p, at(t, p, name), func(z *emulator.RemogattoZ80) { setReg8(t, z, "A", a) }))
		}
	}
}

func TestFallThroughIntoEntry(t *testing.T) {
	asm := "; runtime: sled\n__r2:  RLCA\n__r1:  RLCA\n__r0:  RET\n; fun f()\nf:\n    CALL __r2\n    RET\n"
	r, _ := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "__r0"), 10, 10, "")
	expect(t, get(t, r, "__r2"), 18, 18, "")
	expect(t, get(t, r, "f"), 17+18+10, 17+18+10, "")
}

func TestRecursion(t *testing.T) {
	asm := `; fun rec()
rec:
    AND A
    RET Z
    DEC A
    CALL rec
    RET
; fun gg()
gg:
    CALL hh
    RET
; fun hh()
hh:
    AND A
    RET Z
    CALL gg
    RET
; fun kk()
kk:
    CALL gg
    RET
`
	r, _ := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "rec"), 4+11, -1, "recursion: rec calls itself")
	expect(t, get(t, r, "gg"), 17+0+10, -1, "recursion through [gg hh]")
	expect(t, get(t, r, "hh"), 15, -1, "recursion through [gg hh]")
	expect(t, get(t, r, "kk"), 17+27+10, -1, "call gg: no bound")
}

func TestRefusals(t *testing.T) {
	asm := `; fun rst()
rst:
    RST 0x38
    RET
; fun ind()
ind:
    JP (HL)
; fun ix()
ix:
    JP (IX)
; fun halt()
halt:
    DI
    HALT
; fun ldir()
ldir:
    LDIR
    RET
; fun cpir()
cpir:
    CPIR
    RET
; fun otir()
otir:
    OTIR
    RET
; fun rom()
rom:
    CALL 0x0010
    RET
; fun into()
into:
    JP rom+3
; fun user()
user:
    CALL ldir
    RET
`
	r, _ := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "rst"), 11+10, -1, "RST $38 at rst:")
	expect(t, get(t, r, "ind"), 4, -1, "indirect jump at ind")
	expect(t, get(t, r, "ix"), 8, -1, "indirect jump at ix")
	expect(t, get(t, r, "halt"), 8, -1, "HALT at halt+1")
	expect(t, get(t, r, "ldir"), 16+10, -1, "LDIR at ldir: repeat count not proved")
	expect(t, get(t, r, "cpir"), 16+10, -1, "CPIR at cpir:")
	expect(t, get(t, r, "otir"), 16+10, -1, "OTIR at otir:")
	expect(t, get(t, r, "rom"), 17+10, -1, "call to $0010: not a function of the image")
	expect(t, get(t, r, "into"), 10, -1, "jump into the body of rom")
	expect(t, get(t, r, "user"), 17+26+10, -1, "call ldir: no bound")
}

func TestHelperNoBound(t *testing.T) {
	asm := "; fun f()\nf:\n    CALL __loop\n    RET\n; runtime: a loop\n__loop:\n    DEC A\n    JR NZ, __loop\n    RET\n"
	r, _ := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "f"), 17+4+7+10+10, -1, "helper __loop: no bound")
	expect(t, get(t, r, "__loop"), 4+7+10, -1, "loop at __loop: trip count not proved")
}

func TestOpcodePatched(t *testing.T) {
	asm := `; fun g()
g:
    NOP
    RET
; fun hf()
hf:
    LD A, 0
himm:
    LD B, 0
    RET
; fun j()
j:
    JP g
; fun f()
f:
    LD A, 0xC9
    LD (g), A
    LD (himm+1), A
    LD HL, hf
    LD (j+1), HL
    RET
`
	r, _ := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "g"), 0, -1, "opcode patched: f stores into the instruction at g")
	expect(t, get(t, r, "hf"), 7+7+10, 7+7+10, "") // immediate patching keeps the timing
	expect(t, get(t, r, "j"), 0, -1, "opcode patched")
	expect(t, get(t, r, "f"), 7+13+13+10+16+10, 7+13+13+10+16+10, "")
}

func TestIrreducible(t *testing.T) {
	asm := `; fun f()
f:
    AND A
    JR Z, .b
.a:
    DEC C
    JR NZ, .b
    RET
.b:
    DEC D
    JR NZ, .a
    RET
`
	r, _ := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "f"), 4+7+4+7+10, -1, "irreducible control flow")
}

func TestByteMultiplyHelper(t *testing.T) {
	asm := `; fun f()
f:
    LD B, C
    CALL __mul8
    RET
; runtime: 8-bit multiply
__mul8:
    LD C, 0
    LD D, 8
.__mul8_loop:
    SRL B
    JR NC, .__mul8_noadd
    LD E, A
    LD A, C
    ADD A, E
    LD C, A
    LD A, E
.__mul8_noadd:
    ADD A, A
    DEC D
    JR NZ, .__mul8_loop
    LD A, C
    RET
`
	r, p := analyze(t, asm, nil, nil)
	expect(t, get(t, r, "__mul8"), 343, 463, "")
	expect(t, get(t, r, "f"), 4+17+343+10, 4+17+463+10, "")
	for _, c := range []byte{0, 1, 0x80, 0xff, 0x5a} {
		within(t, get(t, r, "f"), measure(t, p, at(t, p, "f"), func(z *emulator.RemogattoZ80) { setReg8(t, z, "C", c) }))
	}
	// A changed body is no longer the checked helper; it is analysed like
	// any code: a constant counter is still a proof (counter loops), a
	// counter from a register is not.
	r, p = analyze(t, strings.Replace(asm, "LD D, 8", "LD D, 9", 1), nil, nil)
	if f := get(t, r, "__mul8"); !f.Bounded() || f.Loops[0].Trips == nil || *f.Loops[0].Trips != [2]int64{9, 9} {
		t.Fatalf("changed helper: %+v", f)
	}
	for _, c := range []byte{0, 1, 0x80, 0xff, 0x5a} {
		within(t, get(t, r, "f"), measure(t, p, at(t, p, "f"), func(z *emulator.RemogattoZ80) { setReg8(t, z, "C", c) }))
	}
	r, _ = analyze(t, strings.Replace(asm, "LD D, 8", "LD D, A", 1), nil, nil)
	expect(t, get(t, r, "f"), get(t, r, "f").Min, -1, "helper __mul8: no bound")
}

// TestByteMultiplyHelperExhaustive establishes the checked helper bounds by
// running the body for all 65536 inputs.
func TestByteMultiplyHelperExhaustive(t *testing.T) {
	h := byteMultiply
	z := emulator.NewRemogattoZ80()
	mem := z.Memory()
	copy(mem[origin:], h.Body)
	lo, hi := 1<<30, 0
	for a := 0; a < 256; a++ {
		for b := 0; b < 256; b++ {
			mem[0xeffe], mem[0xefff] = 0x00, 0xf1
			z.SetRegisters(emulator.Registers{A: byte(a), BC: uint16(b) << 8, PC: origin, SP: 0xeffe})
			start := z.GetCycles()
			for z.GetPC() != 0xf100 {
				z.Step()
			}
			got := z.GetCycles() - start
			if r := z.GetRegisters(); r.A != byte(a*b) {
				t.Fatalf("%d*%d = %d", a, b, r.A)
			}
			lo, hi = min(lo, got), max(hi, got)
		}
	}
	if lo != h.Min || hi != h.Max {
		t.Fatalf("exhaustive range [%d, %d], table [%d, %d]", lo, hi, h.Min, h.Max)
	}
}

func TestRotatedGuardAndOvershoot(t *testing.T) {
	// A rotated while loop: the entry test at .h only guards entry into .s.
	asm := `; fun f()
f:
    LD B, 0
.h:
    LD A, B
    CP 4
    RET NC
.s:
    INC B
    LD A, B
    CP 4
    JR C, .s
    RET
`
	loops := map[string]LoopBound{".s": {Trips: 4, Counted: true}}
	r, p := analyze(t, asm, loops, map[string]string{".s": ".h"})
	f := get(t, r, "f")
	want := int64(7 + 4 + 7 + 5 + 3*(4+4+7+12) + 4 + 4 + 7 + 7 + 10)
	expect(t, f, want, want, "")
	if got := measure(t, p, at(t, p, "f"), nil); int64(got) != want {
		t.Fatalf("emulator %d, model %d", got, want)
	}
	// Without the guard fact the minimum is the skipping return.
	r, _ = analyze(t, asm, loops, nil)
	expect(t, get(t, r, "f"), 7+4+7+11, want, "")

	// Overshoot: CP; JR Z,exit; JR C,exit in a proved top-tested +1 loop.
	asm = `; fun g()
g:
    LD B, 0
.t:
    LD A, 6
    CP B
    JR Z, .x
    JR C, .x
    INC B
    JR .t
.x:
    RET
`
	r, p = analyze(t, asm, map[string]LoopBound{".t": {Trips: 6}}, nil)
	g := get(t, r, "g")
	want = int64(7 + 6*(7+4+7+7+4+12) + 7 + 4 + 12 + 10)
	expect(t, g, want, want, "")
	if got := measure(t, p, at(t, p, "g"), nil); int64(got) != want {
		t.Fatalf("emulator %d, model %d", got, want)
	}
}

func TestAnnotate(t *testing.T) {
	asm := "; fun f() ; clobbers: A\nf:\n    LD A, 1\n    RET\n; fun g()\ng:\n    HALT\n"
	r, _ := analyze(t, asm, nil, nil)
	got := Annotate(asm, r)
	want := "; fun f() ; clobbers: A\n; cost: 17..17 T\nf:\n    LD A, 1\n    RET\n; fun g()\n; cost: 4..? T (HALT at g)\ng:\n    HALT\n"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// setReg8 sets an 8-bit register and fails the test on an unknown name.
func setReg8(t *testing.T, z *emulator.RemogattoZ80, name string, v byte) {
	t.Helper()
	if err := z.SetRegister8(name, v); err != nil {
		t.Fatal(err)
	}
}
