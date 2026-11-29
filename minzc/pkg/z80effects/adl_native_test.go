package z80effects

import (
	"testing"

	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/z80asm"
)

// The eZ80 forms the decoder accepts (MLT, LEA, word LD through (HL), (IX+d),
// (IY+d)) are executed on ez80emu in ADL mode from several register states:
// every changed byte, including the upper byte of a pair, must belong to a
// declared write, and memory traffic must match the declaration.
func TestADLFormsCoverNativeChanges(t *testing.T) {
	for _, code := range []string{
		"MLT BC", "MLT DE", "MLT HL",
		"LD BC, (HL)", "LD DE, (HL)", "LD HL, (HL)", "LD IX, (HL)", "LD IY, (HL)",
		"LD DE, (IX+3)", "LD HL, (IY-2)", "LD IY, (IX+0)", "LD IX, (IY+1)", "LD BC, (IX-1)",
		"LD (HL), DE", "LD (HL), BC", "LD (IX+3), BC", "LD (IY-2), HL", "LD (IX+0), IY",
		"LEA DE, IX+5", "LEA BC, IY-2", "LEA IY, IX-2", "LEA HL, IY+0",
	} {
		e := Instruction(code)
		if !e.Known {
			t.Fatalf("%s: unknown: %s", code, e.Reason)
		}
		src := "    .ASSUME ADL=1\n    ORG $040000\n    " + code + "\n    OUT ($00), A\n"
		res, err := z80asm.NewAssembler().AssembleString(src)
		if err != nil || len(res.Errors) > 0 {
			t.Fatalf("%s: %v %v", code, err, res.Errors)
		}
		for seed := uint32(0); seed < 6; seed++ {
			bus := &ez80emu.FlatBus{}
			bus.Load(0x040000, res.Binary)
			for a := uint32(0x050000); a < 0x050200; a++ {
				bus.Load(a, []byte{byte(a*7 + seed*13)})
			}
			done := false
			bus.Out = func(uint16, byte) { done = true }
			c := ez80emu.New(bus)
			c.ADL, c.PC, c.SPL = true, 0x040000, 0x0A0000
			c.A, c.F = byte(0x5A+seed), byte(0xA5^seed*0x11)
			c.BC, c.DE = 0x1B2C3D+seed*0x010101, 0x4E5F60+seed*0x030303
			c.HL, c.IX, c.IY = 0x050100+seed*3, 0x050080+seed*5, 0x050140+seed
			mem := func() []byte {
				out := make([]byte, 0x200)
				for i := range out {
					out[i] = bus.ReadMem(0x050000 + uint32(i))
				}
				return out
			}
			type state struct {
				r map[Registers]uint32
				m []byte
			}
			snap := func() state {
				return state{map[Registers]uint32{A: uint32(c.A), F: uint32(c.F), BC: c.BC, DE: c.DE, HL: c.HL, IX: c.IX, IY: c.IY}, mem()}
			}
			before := snap()
			for i := 0; i < 100 && !done; i++ {
				c.Step()
			}
			if !done {
				t.Fatalf("%s: did not finish", code)
			}
			after := snap()
			for r, v := range before.r {
				if after.r[r] != v && e.Writes&r == 0 {
					t.Fatalf("%s seed %d: %v changed %06X -> %06X but writes are %v", code, seed, r, v, after.r[r], e.Writes)
				}
				if r == F && after.r[r] != v && e.FlagsWrite == 0 {
					t.Fatalf("%s: flags changed", code)
				}
			}
			changed := false
			for i := range before.m {
				changed = changed || before.m[i] != after.m[i]
			}
			if changed && !e.MemoryWrite {
				t.Fatalf("%s: memory changed but no MemoryWrite", code)
			}
		}
	}
}
