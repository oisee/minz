package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
)

// A 16-bit integer that the source uses as a pointer without a conversion
// is a bank-0 address in ADL (ADR 0054 §2): its bits 16-23 must be zeroed,
// not taken from the pair's unspecified upper byte. Two frontend shapes
// skipped the widening that RepairADLPointerTypes gives an address
// operand: a move of the integer into a pointer (for x in a[0..n] with
// a: u16), a conversion that names the pointer source type while its
// register is the integer (let p: ^u8 = a; u32(p)), and the integer passed
// as a pointer argument, block argument or return value (via_arg, via_phi).
// With poisoned registers bank_of and via_arg returned the poison byte
// ($5A) instead of 0.
func TestADLNarrowIntegerAsPointerIsZeroExtended(t *testing.T) {
	src := `fun bank_of(a: u16) -> u8 {
    let p: ^u8 = a
    let w: u32 = u32(p)
    return u8(w >> 16)
}
fun first(a: u16, n: u8) -> u8 {
    var s: u8 = 0
    for x: u8 in a[0..n] {
        s = s + x
    }
    return s
}
fun bank_arg(p: ^u8) -> u8 {
    let w: u32 = u32(p)
    return u8(w >> 16)
}
fun via_arg(a: u16) -> u8 {
    return bank_arg(a + 1)
}
fun row_addr(r: u8) -> u16 {
    return 4096 + u16(r)
}
fun via_phi(r: u8, n: u8) -> u8 {
    var k: u8 = n
    var b: u8 = 0
    while k > 0 {
        var p: ^u8 = row_addr(r)
        b = b + bank_arg(p)
        k = k - 1
    }
    return b
}
assert bank_of(4660) == 0
assert bank_of(65535) == 0
assert via_arg(4660) == 0
assert via_phi(3, 2) == 0
`
	hm, err := nanz.ParseWithOpts(src, "narrow_address.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "ez80"
	s, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range s.MIR2Module.Funcs {
		if f.Name != "first" {
			continue
		}
		for _, b := range f.Blocks {
			for _, inst := range b.Insts {
				if inst.Op == mir2.OpMove && mir2.IsPointer(inst.Ty) {
					t.Fatalf("first: u16 moved into a pointer without a widening: %s", mir2.DumpInst(inst))
				}
			}
		}
	}
}
