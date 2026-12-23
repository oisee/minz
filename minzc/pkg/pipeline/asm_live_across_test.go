package pipeline

import (
	"strings"
	"testing"
)

// asmLiveAcrossCases keep values live across inline-asm blocks that write a
// few registers and declare no operands or result. The MIR2 VM treats such a
// block as a no-op, which is right: none of them changes a program value, so
// the VM's answer is the oracle and the Z80 must agree. Each template writes a
// different register set; the allocator may keep live values in every register
// the template does not write, and must keep them out of those it does.
var asmLiveAcrossCases = map[string]asmOperandCase{
	// Writes A only (the @exact border pattern). Counter, bound, a byte sum and
	// a word sum are all live across it.
	"acc_write": {
		src: `global n: u8
global x: u8
global result: u16
fun execute() {
    var s: u8 = 1
    var w: u16 = 300
    for i in 0..n {
        asm z80 { LD A, (x) / OUT (0xFE), A }
        s = s + i
        w = w + u16(s)
    }
    result = w + u16(s)
}
`,
		globals: map[string][]byte{"n": {9}, "x": {0x55}, "result": {0xef, 0xbe}},
	},
	// Writes A and F.
	"acc_flags_write": {
		src: `global n: u8
global result: u16
fun execute() {
    var s: u8 = 3
    var w: u16 = 1000
    for i in 0..n {
        asm z80 { XOR A / ADD A, 0x7F }
        if s > i {
            w = w + 7
        }
        s = s + 2
    }
    result = w + u16(s)
}
`,
		globals: map[string][]byte{"n": {11}, "result": {0xef, 0xbe}},
	},
	// Writes HL (and A, F): values must stay out of H, L and HL.
	"hl_write": {
		src: `global n: u8
global g: u16
global result: u16
fun execute() {
    var s: u8 = 1
    var w: u16 = 300
    var v: u16 = 7
    for i in 0..n {
        asm z80 { LD HL, 0x1234 / LD (g), HL / LD A, L / ADD A, H }
        s = s + i
        w = w + u16(s)
        v = v + w
    }
    result = w + v + u16(s)
}
`,
		globals: map[string][]byte{"n": {6}, "g": {0, 0}, "result": {0xef, 0xbe}},
	},
	// Writes B, E and IXL: pairs containing them and the halves are excluded.
	"b_e_ixl_write": {
		src: `global n: u8
global result: u16
fun execute() {
    var s: u8 = 1
    var t: u8 = 200
    var w: u16 = 300
    for i in 0..n {
        asm z80 { LD B, 0xA5 / LD E, 0x5A / LD IXL, 0x33 }
        s = s + i
        t = t - s
        w = w + u16(t)
    }
    result = w + u16(s) + u16(t)
}
`,
		globals: map[string][]byte{"n": {8}, "result": {0xef, 0xbe}},
	},
	// Writes everything but memory: every live value must leave the registers.
	"all_write": {
		src: `global n: u8
global result: u16
fun execute() {
    var s: u8 = 1
    var w: u16 = 300
    for i in 0..n {
        asm z80 { LD A, 1 / LD BC, 2 / LD DE, 3 / LD HL, 4 / LD IX, 5 / LD IY, 6 / OR A }
        s = s + i
        w = w + u16(s)
    }
    result = w + u16(s)
}
`,
		globals: map[string][]byte{"n": {5}, "result": {0xef, 0xbe}},
	},
}

// TestAsmLiveAcrossValue: values live across a template keep their value on
// the Z80 whatever registers the allocator now leaves them in.
func TestAsmLiveAcrossValue(t *testing.T) {
	for name, c := range asmLiveAcrossCases {
		t.Run(name, func(t *testing.T) {
			b := asmOperandBuildCase(t, c)
			want := asmOperandVMResult(t, b.raw, c.globals)
			if got := asmOperandVMResult(t, b.final, c.globals); got != want {
				t.Fatalf("MIR2 VM disagrees with itself: raw=%d final=%d", want, got)
			}
			if got := asmOperandZ80Result(t, b, c.globals); got != want {
				t.Fatalf("Z80=%d, MIR2 VM=%d — a value live across the asm block was overwritten", got, want)
			}
		})
	}
}

// TestAsmAccWriteKeepsLoopInRegisters: a loop whose body is an asm block that
// writes only A keeps its counter and bound in registers. Before the
// allocator excluded exact physical homes, a write of A excluded every home of
// every class that could hold A, which is every register, and both were
// spilled to memory (about 105 T of loop control per iteration).
func TestAsmAccWriteKeepsLoopInRegisters(t *testing.T) {
	src := `global x: u8 = 3
@exact
fun stripes() {
  @exact(224) for i in 0..192 {
    asm z80 { LD A, (x) / OUT (0xFE), A }
  }
}
fun main() { stripes() }
`
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	body := s.Assembly[strings.Index(s.Assembly, "stripes:"):]
	body = body[:strings.Index(body, "RET\n")]
	if strings.Contains(body, "_spill_") {
		t.Fatalf("loop control spilled across an asm block that writes only A:\n%s", body)
	}
}
