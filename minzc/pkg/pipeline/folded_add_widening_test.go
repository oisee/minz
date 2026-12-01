package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// blob[5 + u16(k >> 3)]: the add of the constant is folded into the
// address (blob+5) + ext(k >> 3), so it emits nothing and the ptr_add reads
// the extension's home as its index. The widening byte add fused the
// extension into that add instead (the extension never reached its home),
// so the address used whatever the home's high byte held: B = 3 from the
// caller wrote blob+5+0x305 (got 0, want 90). Z80 and eZ80.
const foldedAddWideningSrc = `global blob: [u8; 64]
fun st(k: u8) -> void {
    blob[5 + u16(k >> 3)] = 0x5A
}
fun t() -> u8 {
    asm z80 (clob B, F) {
        LD B, 3
    }
    st(40)
    return blob[10]
}
assert t() == 90
`

func TestFoldedAddIsNotFusedIntoWideningByteAdd(t *testing.T) {
	for _, size := range []bool{false, true} {
		hm, err := nanz.Parse(foldedAddWideningSrc, "folded_add_widening.nanz")
		if err != nil {
			t.Fatal(err)
		}
		hm.AssertStats = &hir.AssertStats{}
		for i := range hm.Asserts {
			hm.Asserts[i].Via = "z80"
		}
		opt := DefaultOptions()
		opt.AssertMode = "z80"
		opt.OptSize = size
		if _, err := CompileHIRSteps(hm, opt); err != nil {
			t.Fatalf("Z80 (OptSize=%v): %v", size, err)
		}
		if hm.AssertStats.Executed == 0 || hm.AssertStats.Failed != 0 {
			t.Fatalf("Z80 (OptSize=%v): asserts %+v", size, *hm.AssertStats)
		}
	}
	runEZ80Native(t, "folded_add_widening.nanz", foldedAddWideningSrc)
}
