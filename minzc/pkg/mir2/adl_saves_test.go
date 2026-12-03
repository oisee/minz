package mir2

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/z80asm"
)

// adlSaveState is the register file compared by the save-rule tests.
type adlSaveState struct {
	A, F, A_, F_       byte
	BC, DE, HL, IX, IY uint32
	BC_, DE_, HL_      uint32
	cycles             uint64
	mem                [64]byte // the data window at adlSaveData
	sp                 uint32
}

const adlSaveData = 0x0B0000

// runADLSnippet assembles body (ADL) and runs it from st until OUT ($00),A.
func runADLSnippet(t *testing.T, body string, st adlSaveState) adlSaveState {
	t.Helper()
	src := "    .ASSUME ADL=1\n    ORG $040000\n" + body + "\n    OUT ($00), A\n"
	res, err := z80asm.NewAssembler().AssembleString(src)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("%v %v\n%s", err, res.Errors, src)
	}
	bus := &ez80emu.FlatBus{}
	bus.Load(0x040000, res.Binary)
	copy(bus.Mem[adlSaveData:], st.mem[:])
	done := false
	bus.Out = func(p uint16, _ byte) {
		if p&0xFF == 0 {
			done = true
		}
	}
	c := ez80emu.New(bus)
	c.ADL, c.PC, c.SPL = true, 0x040000, 0x0A0000
	c.A, c.F, c.A_, c.F_ = st.A, st.F, st.A_, st.F_
	c.BC, c.DE, c.HL, c.IX, c.IY = st.BC, st.DE, st.HL, st.IX, st.IY
	c.BC_, c.DE_, c.HL_ = st.BC_, st.DE_, st.HL_
	start := c.Cycles
	for i := 0; i < 10000 && !done; i++ {
		c.Step()
	}
	if !done {
		t.Fatalf("snippet did not finish\n%s", src)
	}
	var out adlSaveState
	out.A, out.F, out.A_, out.F_ = c.A, c.F, c.A_, c.F_
	out.BC, out.DE, out.HL, out.IX, out.IY = c.BC, c.DE, c.HL, c.IX, c.IY
	out.BC_, out.DE_, out.HL_ = c.BC_, c.DE_, c.HL_
	out.cycles = c.Cycles - start
	copy(out.mem[:], bus.Mem[adlSaveData:])
	out.sp = c.SPL
	return out
}

// adlRewriteBody runs the ADL text rewrites on one function whose RET reads
// ret, and returns the body (without the label and the RET).
func adlRewriteBody(body string, ret uint64) string {
	text := "fn:\n" + body + "\n    RET\n"
	out := adlRewriteRegion(adlParse(text), ret)
	var lines []string
	for _, l := range out {
		t := strings.TrimSpace(l)
		if t == "fn:" || t == "RET" || t == "" {
			continue
		}
		lines = append(lines, l)
	}
	return strings.Join(lines, "\n")
}

// Each case: the emitter sequence, what the RET reads (registers the case
// declares dead are left out), the text the rules must produce, and the
// registers whose final value need not agree (dead ones). Every case is run
// from random register states and the data window, and every live register,
// the documented flags and the window must agree.
func TestADLSaveRules(t *testing.T) {
	all := uint64(arAll)
	bcDead := all &^ adlPairAll(apBC)
	ptr := fmt.Sprintf("$%06X", adlSaveData+8)
	cases := []struct {
		name, before, want string
		ret                uint64
		dead               string
	}{
		{"sum-bc-imm", "    PUSH HL\n    LD HL, 4660\n    ADD HL, BC\n    EX DE, HL\n    POP HL",
			"EX DE, HL|LD HL, 4660|ADD HL, BC|EX DE, HL", all, ""},
		{"sum-bc-then-ex", "    PUSH HL\n    LD HL, 4660\n    ADD HL, BC\n    EX DE, HL\n    POP HL\n    EX DE, HL",
			"EX DE, HL|LD HL, 4660|ADD HL, BC", all, ""},
		{"sum-bc-lea", "    PUSH HL\n    LEA HL, IX+5\n    ADD HL, BC\n    EX DE, HL\n    POP HL",
			"EX DE, HL|LEA HL, IX+5|ADD HL, BC|EX DE, HL", all, ""},
		{"sum-de-mem-bcdead", "    PUSH HL\n    LD HL, (" + ptr + ")\n    ADD HL, DE\n    EX DE, HL\n    POP HL",
			"EX DE, HL|LD BC, (" + ptr + ")|ADD HL, BC|EX DE, HL", bcDead, "BC"},
		{"sum-de-lea-bcdead", "    PUSH HL\n    LEA HL, IY-3\n    ADD HL, DE\n    EX DE, HL\n    POP HL",
			"EX DE, HL|LEA BC, IY-3|ADD HL, BC|EX DE, HL", bcDead, "BC"},
		{"sum-de-bclive", "    PUSH HL\n    LD HL, 4660\n    ADD HL, DE\n    EX DE, HL\n    POP HL",
			"PUSH HL|LD HL, 4660|ADD HL, DE|EX DE, HL|POP HL", all, ""},
		{"acc-direct-ixh", "    PUSH AF\n    LD A, IXH\n    LD D, 0\n    LD E, A\n    POP AF",
			"LD D, 0|LD E, IXH", all, ""},
		{"acc-direct-mem", "    LD HL, " + ptr + "\n    PUSH AF\n    LD A, (HL)\n    LD B, A\n    POP AF",
			"LD HL, " + ptr + "|LD B, (HL)", all, ""},
		{"acc-direct-imm-pair", "    PUSH AF\n    LD A, 0\n    LD DE, 0\n    LD D, A\n    POP AF\n    LD E, A",
			"LD DE, 0|LD E, A", all, ""},
		{"acc-direct-same", "    PUSH AF\n    LD A, C\n    LD C, A\n    POP AF\n    LD B, C", "LD B, C", all, ""},
		{"acc-direct-flags-written", "    PUSH AF\n    LD A, B\n    INC C\n    LD E, A\n    POP AF",
			"PUSH AF|LD A, B|INC C|LD E, A|POP AF", all, ""},
		{"neg-de", "    PUSH HL\n    XOR A\n    SUB L\n    LD L, A\n    SBC A, A\n    SUB H\n    LD H, A\n    LD A, L\n    LD D, H\n    LD E, A\n    POP HL",
			"XOR A|SUB L|LD E, A|SBC A, A|SUB H|LD D, A|LD A, E", all, ""},
		{"neg-bc", "    PUSH HL\n    XOR A\n    SUB L\n    LD L, A\n    SBC A, A\n    SUB H\n    LD H, A\n    LD A, L\n    LD B, H\n    LD C, A\n    POP HL",
			"XOR A|SUB L|LD C, A|SBC A, A|SUB H|LD B, A|LD A, C", all, ""},
		{"byte-imm", "    LD DE, 0\n    LD D, 0", "LD DE, 0", all, ""},
		{"byte-imm-differs", "    LD DE, 256\n    LD D, 0", "LD DE, 256|LD D, 0", all, ""},
	}
	r := rand.New(rand.NewSource(84))
	for _, c := range cases {
		got := adlRewriteBody(c.before, c.ret)
		var norm []string
		for _, l := range strings.Split(got, "\n") {
			if code, _ := adlStripComment(l); strings.TrimSpace(code) != "" {
				norm = append(norm, strings.Join(strings.Fields(strings.TrimSpace(code)), " "))
			}
		}
		if g := strings.Join(norm, "|"); g != c.want {
			t.Errorf("%s: rewrote to\n  %s\nwant\n  %s", c.name, g, c.want)
			continue
		}
		for k := 0; k < 300; k++ {
			var st adlSaveState
			st.A, st.F, st.A_, st.F_ = byte(r.Intn(256)), byte(r.Intn(256)), byte(r.Intn(256)), byte(r.Intn(256))
			rnd := func() uint32 { return uint32(r.Intn(1 << 24)) }
			st.BC, st.DE, st.HL, st.IX, st.IY = rnd(), rnd(), rnd(), rnd(), rnd()
			st.BC_, st.DE_, st.HL_ = rnd(), rnd(), rnd()
			if k%2 == 0 {
				st.HL = adlSaveData + uint32(r.Intn(32))
				st.IX = adlSaveData + uint32(r.Intn(32))
				st.IY = adlSaveData + 8 + uint32(r.Intn(24))
			}
			r.Read(st.mem[:])
			a := runADLSnippet(t, c.before, st)
			b := runADLSnippet(t, got, st)
			if c.dead == "BC" {
				a.BC, b.BC = 0, 0
			}
			a.F &= 0xD7
			b.F &= 0xD7
			if a.cycles < b.cycles {
				t.Errorf("%s: %d cycles, the original takes %d", c.name, b.cycles, a.cycles)
			}
			a.cycles, b.cycles = 0, 0
			if a != b {
				t.Fatalf("%s: state %+v\noriginal  %+v\nrewritten %+v\n%s", c.name, st, a, b, got)
			}
		}
	}
}
