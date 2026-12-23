package wcet

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80effects"
)

// TestDispatchJump: the cost report follows a resume JP to every chunk its
// "; @dispatch" line names, and accepts stores into its operand only when
// they load one of them; any other store is an opcode patch.
func TestDispatchJump(t *testing.T) {
	prog := func(store string) string {
		return "; fun c0()\nc0:\n    NOP\n" + store + "    RET\n" +
			"; fun c1()\nc1:\n    LD HL, c0\n    LD (r_jp+1), HL\n    NOP\n    RET\n" +
			"; fun r()\nr:\n    EXX\n    ; @dispatch r_jp c0 c1\nr_jp:\n    JP c0\n"
	}
	p, _ := build(t, prog("    LD HL, c1\n    LD (r_jp+1), HL\n"))
	rep := Analyze(p, Facts{}, "z80")
	c, _ := rep.Function("r")
	if c.Max == nil || c.Min != 4+10+4+10+16+10 || *c.Max != 4+10+10+16+4+10 {
		t.Fatalf("r: %d..%v %v", c.Min, c.Max, c.Reasons)
	}
	// A store of a value the analysis does not know is a patch.
	p, _ = build(t, prog("    LD HL, 0x1234\n    INC HL\n    LD (r_jp+1), HL\n"))
	rep = Analyze(p, Facts{}, "z80")
	if c, _ := rep.Function("r"); c.Max != nil || !strings.Contains(strings.Join(c.Reasons, ";"), "opcode patched") {
		t.Fatalf("r: %d..%v %v", c.Min, c.Max, c.Reasons)
	}
}

// TestLivenessThroughBankSwap: what is live after EXX is live before it
// in the other bank.
func TestLivenessThroughBankSwap(t *testing.T) {
	p, _ := build(t, "; fun f()\nf:\n    EXX\n    EX AF, AF'\n    LD A, (HL)\n    RET\n")
	a := newAnalyzer(p, Facts{})
	f := p.Func("f")
	live := a.liveIn(f, 0)[f.Entry]
	if live&z80effects.HLAlt != z80effects.HLAlt || live&z80effects.HL != 0 || live&z80effects.AAlt != 0 {
		t.Fatalf("live before EXX: %#x", live)
	}
}

// TestCheckAltSetFree: the check follows calls and tail jumps, names the
// callee that swaps banks, refuses unknown targets and skips the job.
func TestCheckAltSetFree(t *testing.T) {
	asm := func(body string) string {
		return "; fun f()\nf:\n" + body + "    RET\n" +
			"; fun hop()\nhop:\n    NOP\n    JP kid\n" +
			"; fun kid()\nkid:\n    EX AF, AF'\n    RET\n" +
			"; fun res()\nres:\n    EXX\n    RET\n"
	}
	cases := []struct{ body, want string }{
		{"    CALL res\n", ""},
		{"    CALL hop\n", "calls kid (from hop), which uses EX AF,AF' at kid"},
		{"    JP (HL)\n", "no known target"},
		{"    EXX\n", "uses EXX at f"},
	}
	for _, c := range cases {
		p, _ := build(t, asm(c.body))
		err := CheckAltSetFree(p, "f", map[string]bool{"res": true})
		if c.want == "" && err != nil || c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Fatalf("%q: got %v, want %q", c.body, err, c.want)
		}
	}
}
