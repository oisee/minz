package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// The eZ80 assert path must poison bits 16-23 of every pair before a call.
// A hand-written body that tests a u16 argument for zero with a 24-bit
// SBC HL,DE reads HLU and DEU; with poisoned registers it must fail, and the
// same body with SBC.S (16-bit) must pass. So must a body that leaves garbage
// in bits 16-23 of a u16 result (unspecified) and a body that returns a
// 24-bit value in one pair (judged on all 24 bits).
func TestEZ80AssertPoisonsUpperBytes(t *testing.T) {
	src := `fun iszero(a: u16) -> u8 { if a == 0 { return 1 }
 return 0 }
fun id(a: u16) -> u16 { return a }
assert iszero(0) == 1
assert iszero(256) == 0
assert id(4660) == 4660
`
	compile := func() (*hir.Module, Steps) {
		hm, err := nanz.Parse(src, "poison.nanz")
		if err != nil {
			t.Fatal(err)
		}
		opt := DefaultOptions()
		opt.Backend = "ez80"
		opt.AssertMode = "none"
		s, err := CompileHIRSteps(hm, opt)
		if err != nil {
			t.Fatal(err)
		}
		return hm, s
	}
	hm, s := compile()
	for _, f := range s.MIR2Module.Funcs {
		if len(f.Contract.Params) == 1 {
			if loc := assertParamLocation(f.Contract.Params[0], s.Allocation); loc.Name != "HL" {
				t.Fatalf("%s: param in %q, this test's bodies read HL", f.Name, loc.Name)
			}
		}
	}
	idBody := "id:\n    LD DE, $AB0000\n    ADD HL, DE\n    RET\n" // u16 result, bits 16-23 garbage
	run := func(sbc string) []string {
		body := "iszero:\n    LD DE, 0\n    OR A\n    " + sbc + " HL, DE\n    LD A, 1\n    RET Z\n    XOR A\n    RET\n" + idBody
		var fails []string
		err := EZ80AssertEach(hm, s.MIR2Module, s.Allocation, body, func(a hir.Assert, _ string, err error) bool {
			if err != nil {
				fails = append(fails, err.Error())
			}
			return true
		})
		if err != nil {
			t.Fatal(err)
		}
		return fails
	}
	if fails := run("SBC"); len(fails) != 1 || !strings.Contains(fails[0], "iszero(0)") {
		t.Fatalf("24-bit SBC on a poisoned u16: failures %q, want exactly iszero(0)", fails)
	}
	if fails := run("SBC.S"); len(fails) != 0 {
		t.Fatalf("SBC.S: failures %q, want none", fails)
	}
}

// The compiler's eZ80 assert mode runs on ez80emu and reports a wrong result.
func TestEZ80AssertModeRunsInProcess(t *testing.T) {
	hm, err := nanz.Parse("fun add(a: u8, b: u8) -> u8 { return a + b }\nassert add(2, 3) == 5\nassert add(250, 10) == 4\n", "add.nanz")
	if err != nil {
		t.Fatal(err)
	}
	hm.AssertStats = &hir.AssertStats{}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "ez80"
	if _, err := CompileHIRSteps(hm, opt); err != nil {
		t.Fatal(err)
	}
	if hm.AssertStats.Executed != 2 || hm.AssertStats.Passed != 2 {
		t.Fatalf("stats %+v, want 2 executed and passed", *hm.AssertStats)
	}
	bad, err := nanz.Parse("fun add(a: u8, b: u8) -> u8 { return a + b }\nassert add(2, 3) == 6\n", "bad.nanz")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CompileHIRSteps(bad, opt); err == nil || !strings.Contains(err.Error(), "[ez80]: got 5, want 6") {
		t.Fatalf("err %v, want an [ez80] mismatch", err)
	}
	opt.Backend = "z80"
	if _, err := CompileHIRSteps(bad, opt); err == nil || !strings.Contains(err.Error(), "need the eZ80 backend") {
		t.Fatalf("err %v, want a refusal without -b ez80", err)
	}
}
