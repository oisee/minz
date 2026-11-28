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

// A latch reads the loop header's parameter i (home C) and passes i+1 back
// to that same parameter. An ALU in the latch found A holding a copy of i,
// "saved" i into B and relocated i there (physOverride). The back-edge copy
// then took the parameter's destination from g.loc, which follows that
// block-local relocation, so i+1 went to B while the header tested C: the
// loop never ended. Edge copy destinations are the target's entry state,
// where no relocation exists.
func TestLoopParamEdgeCopyIgnoresLatchRelocationNative(t *testing.T) {
	cases := []struct{ name, lang, src string }{
		{"c", "c", `unsigned char i0;
unsigned int out;
unsigned char G0, G1;
unsigned char f2(unsigned char p0, unsigned char p1) { if (G0 > 122) return G1; return p1; }
unsigned int c2(unsigned char a, unsigned char b) { unsigned char x = 0; unsigned int s = 0; unsigned char k; for (k = 0; k < 1; k++) { x = f2(b != x ? x : b, b != x ? x : 243); s += x; a += 3; } return s; }
void execute(void) { unsigned char i; unsigned int acc = i0; for (i = 0; i < 4; i++) { G0 = i * 50; G1 = i; acc = acc * 3 + c2(i, i ^ 3); } out = acc; }`},
		{"nanz", "nanz", `global i0: u8 = 0
global out: u16 = 0
global G0: u8 = 0
global G1: u8 = 0
fun f2(p0: u8, p1: u8) -> u8 {
  if G0 > 122 { return G1 }
  return p1
}
fun c2(a: u8, b: u8) -> u16 {
  var x: u8 = 0
  var p: u8 = x
  if b != x { p = x } else { p = b }
  var q: u8 = 243
  if b != x { q = x }
  x = f2(p, q)
  return x as u16
}
fun execute() {
  var i: u8 = 0
  var acc: u16 = i0 as u16
  while i < 4 {
    G0 = i * 50
    G1 = i
    acc = acc * 3 + c2(i, i xor 3)
    i = i + 1
  }
  out = acc
}`},
	}
	// c2 returns G1 = i once G0 = i*50 exceeds 122 (i = 3), else 0.
	want := func(i0 byte) uint16 { return uint16(i0)*81 + 3 }
	for _, tc := range cases {
		for _, cfg := range []struct {
			size, noRot bool
		}{{false, false}, {true, false}, {false, true}} {
			t.Run(fmt.Sprintf("%s/size=%t/norot=%t", tc.name, cfg.size, cfg.noRot), func(t *testing.T) {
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
				opts.DisableLoopRotation = cfg.noRot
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
				in, out, entry := sym("i0"), sym("out"), sym("execute")
				for _, i0 := range []byte{0, 1, 7, 128, 255} {
					w := want(i0)
					vm.WriteHeapSlice(vm.GlobalAddr("i0"), []byte{i0})
					if _, err := vm.Call("execute", nil); err != nil {
						t.Fatal(err)
					}
					if b := vm.ReadHeap(vm.GlobalAddr("out"), 2); uint16(b[0])|uint16(b[1])<<8 != w {
						t.Fatalf("VM i0=%d: out=%v, want %d", i0, b, w)
					}
					mem[in] = i0
					mem[out], mem[out+1] = 0xa5, 0xa5
					mem[0xeffe], mem[0xefff] = 0, 0xf1
					z.SetRegisters(emulator.Registers{PC: uint16(entry), SP: 0xeffe})
					for step := 0; step < 20000 && z.GetPC() != 0xf100; step++ {
						z.Step()
					}
					if got := uint16(mem[out]) | uint16(mem[out+1])<<8; z.GetPC() != 0xf100 || got != w {
						t.Fatalf("Z80 i0=%d: out=%d pc=%04x, want %d\n%s", i0, got, z.GetPC(), w, s.Assembly)
					}
				}
			})
		}
	}
}
