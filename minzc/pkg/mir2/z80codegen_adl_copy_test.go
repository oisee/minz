package mir2

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/z80asm"
)

// In ADL a mixed pair/half shuffle (a pair copy whose destination overlaps a
// byte copy's source, or the reverse) must still move pairs as 24 bits; the
// Z80 resolution splits pair copies into byte copies. Run on ez80emu with
// distinct 24-bit values in every pair.
func TestADLParallelCopyMixedPairHalf(t *testing.T) {
	for _, copies := range [][]parallelCopy{
		{{srcName: "IY", dstName: "DE", ty: TyPtr}, {srcName: "C", dstName: "IYH", ty: TyU8}},
		{{srcName: "DE", dstName: "BC", ty: TyPtr}, {srcName: "B", dstName: "E", ty: TyU8}},
		{{srcName: "HL", dstName: "DE", ty: TyPtr}, {srcName: "DE", dstName: "HL", ty: TyPtr}, {srcName: "E", dstName: "A", ty: TyU8}},
	} {
		var sb strings.Builder
		g := &z80cg{target: TargetEZ80, sb: &sb, holdsPhys: map[string]string{}}
		g.emitParallelCopy(copies)
		src := "    .ASSUME ADL=1\n    ORG $040000\n" + sb.String() + "    OUT ($00), A\n"
		res, err := z80asm.NewAssembler().AssembleString(src)
		if err != nil || len(res.Errors) > 0 {
			t.Fatalf("%v %v\n%s", err, res.Errors, src)
		}
		bus := &ez80emu.FlatBus{}
		bus.Load(0x040000, res.Binary)
		done := false
		bus.Out = func(uint16, byte) { done = true }
		c := ez80emu.New(bus)
		c.ADL, c.PC, c.SPL = true, 0x040000, 0x0A0000
		c.A, c.BC, c.DE, c.HL, c.IX, c.IY = 0x5A, 0x1B2C3D, 0x4E5F60, 0x718293, 0xA4B5C6, 0xD7E8F9
		before := map[string]uint32{"BC": c.BC, "DE": c.DE, "HL": c.HL, "IX": c.IX, "IY": c.IY, "A": uint32(c.A)}
		for i := 0; i < 10000 && !done; i++ {
			c.Step()
		}
		after := map[string]uint32{"BC": c.BC, "DE": c.DE, "HL": c.HL, "IX": c.IX, "IY": c.IY, "A": uint32(c.A)}
		byteOf := func(m map[string]uint32, r string) uint32 {
			switch r {
			case "A":
				return m["A"]
			case "B", "D", "H":
				return m[map[string]string{"B": "BC", "D": "DE", "H": "HL"}[r]] >> 8 & 0xFF
			case "C", "E", "L":
				return m[map[string]string{"C": "BC", "E": "DE", "L": "HL"}[r]] & 0xFF
			case "IYH":
				return m["IY"] >> 8 & 0xFF
			}
			t.Fatalf("byte %s", r)
			return 0
		}
		for _, cp := range copies {
			if isWholePair(cp.dstName) {
				if after[cp.dstName] != before[cp.srcName] {
					t.Fatalf("%v: %s = %06X, want %06X (old %s)\n%s", copies, cp.dstName, after[cp.dstName], before[cp.srcName], cp.srcName, src)
				}
			} else if byteOf(after, cp.dstName) != byteOf(before, cp.srcName) {
				t.Fatalf("%v: %s = %02X, want %02X\n%s", copies, cp.dstName, byteOf(after, cp.dstName), byteOf(before, cp.srcName), src)
			}
		}
	}
}
