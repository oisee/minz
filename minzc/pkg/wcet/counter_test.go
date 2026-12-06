package wcet

import (
	"math/rand"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80effects"
)

// TestSeqWritesMatchesEmulator runs every fall-through opcode of every
// prefix, with random operands, in random machine states on the emulator and
// requires each changed main register (A, B, C, D, E, H, L) to be among the
// registers seqWrites reports. Counter-loop proofs rely on it.
func TestSeqWritesMatchesEmulator(t *testing.T) {
	rng := rand.New(rand.NewSource(57))
	var all [][]byte
	for op := 0; op < 256; op++ {
		all = append(all, []byte{byte(op)})
	}
	for _, prefix := range []byte{0xcb, 0xed, 0xdd, 0xfd} {
		for op := 0; op < 256; op++ {
			all = append(all, []byte{prefix, byte(op)})
		}
	}
	for _, prefix := range []byte{0xdd, 0xfd} {
		for op := 0; op < 256; op++ {
			all = append(all, []byte{prefix, 0xcb, byte(rng.Intn(256)), byte(op)})
		}
	}
	z := emulator.NewRemogattoZ80()
	mem := z.Memory()
	for i := range mem {
		mem[i] = byte(rng.Intn(256))
	}
	checked := 0
	for _, enc := range all {
		code := append([]byte{}, enc...)
		for len(code) < 4 {
			code = append(code, byte(rng.Intn(256)))
		}
		var w z80effects.Registers
		size := 0
		for n := 1; n <= 4; n++ {
			if got, ok := seqWrites(code[:n], false); ok {
				w, size = got, n
				break
			}
		}
		if size == 0 {
			continue // refused: never trusted by a proof
		}
		checked++
		for state := 0; state < 24; state++ {
			copy(mem[0x8000:], code)
			regs := emulator.Registers{
				A: byte(rng.Intn(256)), F: byte(rng.Intn(256)),
				BC: uint16(rng.Intn(65536)), DE: uint16(rng.Intn(65536)), HL: uint16(rng.Intn(65536)),
				IX: uint16(rng.Intn(65536)), IY: uint16(rng.Intn(65536)), SP: 0xe000, PC: 0x8000,
			}
			// Keep pointers away from the code under test.
			for _, p := range []*uint16{&regs.BC, &regs.DE, &regs.HL, &regs.IX, &regs.IY} {
				if *p >= 0x7f00 && *p < 0x8100 {
					*p ^= 0x4000
				}
			}
			z.SetRegisters(regs)
			z.Step()
			got := z.GetRegisters()
			if got.PC != uint16(0x8000+size) && got.PC != 0x8000 { // block repeats stay
				t.Errorf("% x: fall-through instruction moved PC to %04x", code[:size], got.PC)
				break
			}
			changed := []struct {
				r      z80effects.Registers
				before byte
				after  byte
			}{
				{z80effects.A, regs.A, got.A},
				{z80effects.B, byte(regs.BC >> 8), byte(got.BC >> 8)},
				{z80effects.C, byte(regs.BC), byte(got.BC)},
				{z80effects.D, byte(regs.DE >> 8), byte(got.DE >> 8)},
				{z80effects.E, byte(regs.DE), byte(got.DE)},
				{z80effects.H, byte(regs.HL >> 8), byte(got.HL >> 8)},
				{z80effects.L, byte(regs.HL), byte(got.HL)},
			}
			for _, c := range changed {
				if c.before != c.after && w&c.r == 0 {
					t.Errorf("% x: register %x changed %02x -> %02x, writes %x", code[:size], c.r, c.before, c.after, w)
				}
			}
		}
	}
	if checked < 700 {
		t.Fatalf("only %d encodings checked", checked)
	}
}

// counterCase is one assembly function f with its expected bounds; max < 0
// expects "trip count not proved".
type counterCase struct {
	name     string
	asm      string
	min, max int64
	trips    [2]int64
}

func TestCounterLoops(t *testing.T) {
	cases := []counterCase{
		{
			name: "djnz",
			asm:  "; fun f()\nf:\n    LD B, 5\n.l:\n    NOP\n    DJNZ .l\n    RET\n",
			min:  7 + 4*(4+13) + 4 + 8 + 10, max: 7 + 4*(4+13) + 4 + 8 + 10, trips: [2]int64{5, 5},
		},
		{
			name: "zero means 256",
			asm:  "; fun f()\nf:\n    LD B, 0\n.l:\n    DJNZ .l\n    RET\n",
			min:  7 + 255*13 + 8 + 10, max: 7 + 255*13 + 8 + 10, trips: [2]int64{256, 256},
		},
		{
			name: "dec d jr nz",
			asm:  "; fun f()\nf:\n    XOR A\n    LD D, 8\n.l:\n    ADD A, C\n    DEC D\n    JR NZ, .l\n    RET\n",
			min:  4 + 7 + 7*(4+4+12) + 4 + 4 + 7 + 10, max: 4 + 7 + 7*(4+4+12) + 4 + 4 + 7 + 10, trips: [2]int64{8, 8},
		},
		{
			name: "dec a jp nz from a pair load",
			asm:  "; fun f()\nf:\n    LD HL, 0x0300\n.l:\n    INC C\n    DEC H\n    JP NZ, .l\n    RET\n",
			min:  10 + 2*(4+4+10) + 4 + 4 + 10 + 10, max: 10 + 2*(4+4+10) + 4 + 4 + 10 + 10, trips: [2]int64{3, 3},
		},
		{
			// Two latches, as in the inline 16-bit divide: both fall-throughs
			// leave the loop, so every execution makes all four passes.
			name: "two latches",
			asm: `; fun f()
f:
    LD A, 4
.l:
    SRL C
    JR C, .s
    OR A
    DEC A
    JR NZ, .l
    JR .d
.s:
    DEC A
    JR NZ, .l
.d:
    RET
`,
			min:   7 + 3*(8+7+4+4+12) + 8 + 12 + 4 + 7 + 10,
			max:   7 + 3*(8+12+4+12) + 8 + 7 + 4 + 4 + 7 + 12 + 10,
			trips: [2]int64{4, 4},
		},
		{
			// An early exit: the maximum still holds, the minimum assumes
			// the exit in the first pass.
			name: "second exit",
			asm:  "; fun f()\nf:\n    LD B, 8\n.l:\n    LD A, (HL)\n    INC HL\n    CP C\n    RET Z\n    DJNZ .l\n    XOR A\n    RET\n",
			min:  7 + 7 + 6 + 4 + 11, max: 7 + 7*(7+6+4+5+13) + 7 + 6 + 4 + 5 + 8 + 4 + 10, trips: [2]int64{1, 8},
		},
		{
			name: "two entries with the same constant",
			asm:  "; fun f()\nf:\n    OR A\n    JR Z, .z\n    LD B, 3\n    JR .l\n.z:\n    LD B, 3\n.l:\n    DJNZ .l\n    RET\n",
			min:  4 + 12 + 7 + 2*13 + 8 + 10, max: 4 + 7 + 7 + 12 + 2*13 + 8 + 10, trips: [2]int64{3, 3},
		},
		{
			name: "counter set before code that keeps it",
			asm:  "; fun f()\nf:\n    LD B, 2\n    LD A, B\n    OR A\n.l:\n    DJNZ .l\n    RET\n",
			min:  7 + 4 + 4 + 13 + 8 + 10, max: 7 + 4 + 4 + 13 + 8 + 10, trips: [2]int64{2, 2},
		},
		// Refusals.
		{name: "b written in the loop", asm: "; fun f()\nf:\n    LD B, 5\n.l:\n    LD B, A\n    DJNZ .l\n    RET\n", max: -1},
		{name: "inc bc in the loop", asm: "; fun f()\nf:\n    LD B, 5\n.l:\n    INC BC\n    DJNZ .l\n    RET\n", max: -1},
		{name: "exx in the loop", asm: "; fun f()\nf:\n    LD B, 5\n.l:\n    EXX\n    DJNZ .l\n    RET\n", max: -1},
		{name: "pop bc in the loop", asm: "; fun f()\nf:\n    LD B, 5\n.l:\n    PUSH HL\n    POP BC\n    DJNZ .l\n    RET\n", max: -1},
		{name: "ldi in the loop", asm: "; fun f()\nf:\n    LD B, 5\n.l:\n    LDI\n    DJNZ .l\n    RET\n", max: -1},
		{name: "call in the loop", asm: "; fun g()\ng:\n    RET\n; fun f()\nf:\n    LD B, 5\n.l:\n    CALL g\n    DJNZ .l\n    RET\n", max: -1},
		{name: "two entries with different constants", asm: "; fun f()\nf:\n    OR A\n    JR Z, .z\n    LD B, 3\n    JR .l\n.z:\n    LD B, 4\n.l:\n    DJNZ .l\n    RET\n", max: -1},
		{name: "one entry without a constant", asm: "; fun f()\nf:\n    OR A\n    JR Z, .l\n    LD B, 3\n.l:\n    DJNZ .l\n    RET\n", max: -1},
		{name: "counter from the caller", asm: "; fun f()\nf:\n    NOP\n.l:\n    DJNZ .l\n    RET\n", max: -1},
		{name: "counter changed after the load", asm: "; fun f()\nf:\n    LD B, 5\n    INC B\n.l:\n    DJNZ .l\n    RET\n", max: -1},
		{name: "counter loaded from memory", asm: "; fun f()\nf:\n    LD B, (IX+0)\n.l:\n    DJNZ .l\n    RET\n", max: -1},
		{name: "decrement of another register", asm: "; fun f()\nf:\n    LD B, 5\n.l:\n    DEC C\n    JR NZ, .l\n    RET\n", max: -1},
		{name: "latch flags not from the decrement", asm: "; fun f()\nf:\n    LD D, 5\n.l:\n    CP C\n    JR Z, .t\n    DEC D\n.t:\n    JR NZ, .l\n    RET\n", max: -1},
		{name: "latch fall-through stays in the loop", asm: "; fun f()\nf:\n    LD D, 5\n.l:\n    DEC D\n    JR NZ, .l\n    DEC D\n    JR NZ, .l\n    RET\n", max: -1},
		{name: "back edge that is not a latch", asm: "; fun f()\nf:\n    LD D, 5\n.l:\n    CP C\n    JR Z, .l\n    DEC D\n    JR NZ, .l\n    RET\n", max: -1},
		{name: "counter patched by the program", asm: "; fun f()\nf:\n    LD (.k+1), A\n.k:\n    LD B, 5\n.l:\n    DJNZ .l\n    RET\n", max: -1},
		{name: "decrement by another prefix", asm: "; fun f()\nf:\n    LD D, 5\n.l:\n    DEC (HL)\n    JR NZ, .l\n    RET\n", max: -1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r, p := analyze(t, c.asm, nil, nil)
			f := get(t, r, "f")
			if c.max < 0 {
				if f.Bounded() {
					t.Fatalf("want unbounded, got %+v", f)
				}
				found := false
				for _, reason := range f.Reasons {
					if len(reason) > 4 && reason[:4] == "loop" {
						found = true
					}
				}
				if !found {
					t.Fatalf("reasons %q lack a loop", f.Reasons)
				}
				return
			}
			expect(t, f, c.min, c.max, "")
			if len(f.Loops) != 1 || f.Loops[0].Trips == nil || *f.Loops[0].Trips != c.trips {
				t.Fatalf("loop report %+v, want trips %v", f.Loops, c.trips)
			}
			rng := rand.New(rand.NewSource(3))
			for i := 0; i < 40; i++ {
				regs := emulator.Registers{A: byte(rng.Intn(256)), BC: uint16(rng.Intn(65536)), HL: 0x9000, SP: 0xeffe, PC: uint16(at(t, p, "f"))}
				data := make([]byte, 8)
				for k := range data {
					data[k] = byte(rng.Intn(4))
				}
				within(t, f, measure(t, p, at(t, p, "f"), func(z *emulator.RemogattoZ80) {
					copy(z.Memory()[0x9000:], data)
					z.SetRegisters(regs)
				}))
			}
		})
	}
}

// TestCounterLoopKeepsSmallerFact: a compiler fact and the image proof agree
// in practice; when a fact is smaller, it bounds the maximum.
func TestCounterLoopKeepsSmallerFact(t *testing.T) {
	asm := "; fun f()\nf:\n    LD B, 5\n.l:\n    NOP\n    DJNZ .l\n    RET\n"
	r, _ := analyze(t, asm, map[string]LoopBound{".l": {Trips: 9, Counted: true}}, nil)
	want := int64(7 + 4*(4+13) + 4 + 8 + 10)
	expect(t, get(t, r, "f"), want, want, "")
}
