package pipeline

import (
	"fmt"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/z80asm"
)

// An unsigned compare carries no SrcTy and may mix widths: the frontend
// compares a u8 with a u16 without extending it, and Grace narrow-arith
// narrows a compared or/and/xor of zero-extended bytes to u8. genCmp took its
// byte CP path from the non-constant operand types alone, so a u16 constant
// >= 256 that was not in a register pair (a spill slot, under pressure) was
// compared by its low byte: `(a + b) > 32768` became SCF / SBC A,0, and
// `256 <= (a2 | a2)` became CP H with H = 0 (the latter reachable through
// #351's byteResultStaysInA, which made the same guess). Now one predicate,
// cmpBytePath, decides the byte path for genCmp and for every look-ahead.
func TestByteCompareWithWordOperandNative(t *testing.T) {
	type input [4]uint16
	pressure := `
  var q0: u16 = w + (254 as u16)
  var q1: u16 = (c as u16) xor (1000 as u16)
  var q2: u16 = q1 + (65535 as u16)
  var q3: u16 = (a as u16) - (41565 as u16)
  var q4: u16 = (c as u16) + (65534 as u16)
  var q5: u16 = (a as u16) xor (1000 as u16)`
	pressureSum := func(in input) uint16 {
		a, c, w := in[0]&0xff, in[2]&0xff, in[3]
		q0 := w + 254
		q1 := c ^ 1000
		q2 := q1 + 65535
		q3 := a - 41565
		q4 := c + 65534
		q5 := a ^ 1000
		return q0 + q1 + q2 + q3 + q4 + q5
	}
	call := `
fun execute() {
  out = t((AV[0] as u8), (AV[1] as u8), (AV[2] as u8), AV[3])
}`
	head := "global AV: [u16; 4] = [0, 0, 0, 0]\nglobal out: u16 = 0\n"
	cases := []struct {
		name, lang, src string
		want            func(input) uint16
	}{
		// W17 hunter's program: %r42 = or (ext a2), (ext a2) : u8 (narrowed);
		// %r43 = cmp.ule const 256 : u16, %r42.
		{"narrowed-or-vs-256", "nanz", head + `struct S { a: u8, b: u16 }
global gs: [S; 4]
fun h0(a0: i16, a1: u8) -> u16 {
  return (a0 as u16)
}
fun t1(a0: u16, a1: u8, a2: u8) -> u16 {
  var v0: u8 = (a0 as u8)
  var v1: u16 = (a2 as i16)
  var v2: i8 = ((a2 as u8) & (7 as u8))
  var v4: i16 = (gs[(7 as u8) & (3 as u8)].a as i16)
  var v5: u16 = (v2 as u16)
  if (h0((256 as u16), (0 as i8)) <= ((a2 as u16) | (a2 as u16))) && (v0 as i16) {
    if (a2 as u16) <= (v5 as u8) {
    } else {
      if ((128 as u16) + v4) || (0 as u16) {
        if (5 as u8) != (v1 as i8) { return (0 as u16) }
      }
    }
  }
  return (a1 as u16)
}
fun execute() {
  out = t1(AV[0], (AV[1] as u8), (AV[2] as u8))
}`, func(in input) uint16 { return in[1] & 0xff }},
		{"byte-sum-gt-32768", "nanz", head + `fun t(a: u8, b: u8, c: u8, w: u16) -> u16 {` + pressure + `
  if (a + b) > (32768 as u16) { return (45867 as u16) + q0 + q1 + q2 + q3 + q4 + q5 }
  return (21051 as u16) - (q0 + q1 + q2 + q3 + q4 + q5)
}` + call, func(in input) uint16 { return 21051 - pressureSum(in) }},
		{"word-const-ge-narrowed-xor", "nanz", head + `fun t(a: u8, b: u8, c: u8, w: u16) -> u16 {` + pressure + `
  if (257 as u16) >= ((a as u16) xor (b as u16)) { return (45867 as u16) + q0 + q1 + q2 + q3 + q4 + q5 }
  return (21051 as u16) - (q0 + q1 + q2 + q3 + q4 + q5)
}` + call, func(in input) uint16 { return 45867 + pressureSum(in) }},
		{"byte-or-lt-511", "nanz", head + `fun t(a: u8, b: u8, c: u8, w: u16) -> u16 {` + pressure + `
  if (a | b) < (511 as u16) { return (45867 as u16) + q0 + q1 + q2 + q3 + q4 + q5 }
  return (21051 as u16) - (q0 + q1 + q2 + q3 + q4 + q5)
}` + call, func(in input) uint16 { return 45867 + pressureSum(in) }},
		// Generated C (gen18c seed 6): the or of two bytes against 32768u.
		{"c-word-const-ge-byte-or", "c", `unsigned AV[4];
unsigned out;
unsigned t(unsigned char a, unsigned char b, unsigned char c, unsigned w) {
  unsigned q0 = (unsigned)c - 511u;
  unsigned q1 = q0 ^ 512u;
  unsigned q2 = w - 300u;
  unsigned q3 = (unsigned)c ^ 65535u;
  unsigned q4 = w | 1u;
  unsigned q5 = (unsigned)a ^ 300u;
  if (32768u >= (c | b)) return 31117u + q0 + q1 + q2 + q3 + q4 + q5;
  return 8823u - (q0 + q1 + q2 + q3 + q4 + q5);
}
void execute(void) { out = t((unsigned char)AV[0], (unsigned char)AV[1], (unsigned char)AV[2], AV[3]); }`,
			func(in input) uint16 {
				a, c, w := in[0]&0xff, in[2]&0xff, in[3]
				q0 := c - 511
				return 31117 + q0 + (q0 ^ 512) + (w - 300) + (c ^ 65535) + (w | 1) + (a ^ 300)
			}},
	}
	inputs := []input{{12783, 236, 255, 0}, {219, 92, 123, 1}, {0, 0, 0, 0}, {255, 255, 255, 65535}, {1, 128, 7, 256}}
	for _, tc := range cases {
		for _, cfg := range []struct {
			name       string
			size, hirG bool
		}{{"default", false, false}, {"size", true, false}, {"hir-grace", false, true}} {
			t.Run(fmt.Sprintf("%s/%s", tc.name, cfg.name), func(t *testing.T) {
				var h *hir.Module
				var err error
				if tc.lang == "c" {
					h, err = c89.CompileWithOpts(tc.src, tc.name+".c", c89.CompileOpts{NoLibc: true})
				} else {
					h, err = nanz.Parse(tc.src, tc.name+".nanz")
				}
				if err != nil {
					t.Fatal(err)
				}
				opts := DefaultOptions()
				opts.OptSize = cfg.size
				opts.UseHIRGrace = cfg.hirG
				s, err := CompileHIRSteps(h, opts)
				if err != nil {
					t.Fatal(err)
				}
				a, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n" + s.Assembly)
				if err != nil || len(a.Errors) > 0 {
					t.Fatal(err, a.Errors)
				}
				sym := func(n string) int {
					if p := a.Symbols["v_"+n]; p != 0 {
						return p
					}
					if p := a.Symbols[n]; p != 0 {
						return p
					}
					t.Fatal("missing symbol", n)
					return 0
				}
				vm := mir2.NewVM(s.MIR2Module)
				z := emulator.NewRemogattoZ80()
				mem := z.Memory()
				copy(mem[0x8000:], a.Binary)
				av, out, entry := sym("AV"), sym("out"), sym("execute")
				for _, in := range inputs {
					w := tc.want(in)
					var bytes []byte
					for _, v := range in {
						bytes = append(bytes, byte(v), byte(v>>8))
					}
					vm.WriteHeapSlice(vm.GlobalAddr("AV"), bytes)
					if _, err := vm.Call("execute", nil); err != nil {
						t.Fatal(err)
					}
					if b := vm.ReadHeap(vm.GlobalAddr("out"), 2); uint16(b[0])|uint16(b[1])<<8 != w {
						t.Fatalf("VM %v: out=%v, want %d", in, b, w)
					}
					copy(mem[av:], bytes)
					mem[out], mem[out+1] = 0xa5, 0xa5
					mem[0xeffe], mem[0xefff] = 0, 0xf1
					z.SetRegisters(emulator.Registers{PC: uint16(entry), SP: 0xeffe})
					for step := 0; step < 20000 && z.GetPC() != 0xf100; step++ {
						z.Step()
					}
					if got := uint16(mem[out]) | uint16(mem[out+1])<<8; z.GetPC() != 0xf100 || got != w {
						t.Fatalf("Z80 %v: out=%d pc=%04x, want %d\n%s", in, got, z.GetPC(), w, s.Assembly)
					}
				}
			})
		}
	}
}
