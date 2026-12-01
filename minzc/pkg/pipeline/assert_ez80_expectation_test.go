package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/nanz"
)

// A target-aware expectation runs each backend against its own fact: the Z80
// runners see Expected, the eZ80 runners see ExpectedEZ80. The corpus case is
// sizeof(ptr) == 2 on the Z80 and 3 under the eZ80 ADL pointer ABI
// (examples/c89/sizeof_test.c, examples/c/c99_pointers.c,
// examples/c/c99_enum_typedef.c).
func TestEZ80AssertTargetExpectation(t *testing.T) {
	src := `
int size_ptr(void) {
    return sizeof(int *);
}
// assert size_ptr() == 2 ez80 = 3
`
	// Z80 (16-bit pointers): Expected == 2 must pass.
	hmz, err := c89.Compile(src, "size_ptr.c")
	if err != nil {
		t.Fatal(err)
	}
	sz, err := CompileHIRSteps(hmz, Options{AssertMode: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if err := RunAssertsZ80(hmz, sz.MIR2Module, sz.Allocation, sz.Assembly); err != nil {
		t.Fatalf("z80 assert with Expected == 2: %v", err)
	}

	// eZ80 (24-bit pointers): ExpectedEZ80 == 3 must pass — and it is the
	// override that runs, not Expected == 2.
	hme, err := c89.CompileWithOpts(src, "size_ptr.c", c89.CompileOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "none"
	se, err := CompileHIRSteps(hme, opt)
	if err != nil {
		t.Fatal(err)
	}
	if hme.Asserts[0].ExpectedEZ80 == nil || *hme.Asserts[0].ExpectedEZ80 != 3 {
		t.Fatalf("eZ80 override lost in the C frontend: %+v", hme.Asserts[0])
	}
	if err := RunAssertsEZ80(hme, se.MIR2Module, se.Allocation, se.EZ80Body()); err != nil {
		t.Fatalf("eZ80 assert with ez80 = 3: %v", err)
	}

	// The Nanz parser carries the same clause.
	hmn, err := nanz.Parse("fun size() -> u8 { return 2 }\nassert size() == 2 ez80 = 3\n", "size.nanz")
	if err != nil {
		t.Fatal(err)
	}
	if hmn.Asserts[0].ExpectedEZ80 == nil || *hmn.Asserts[0].ExpectedEZ80 != 3 {
		t.Fatalf("nanz override: %+v", hmn.Asserts[0])
	}
}
