package mir2

import (
	"slices"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80effects"
)

func TestAnalyzeAsm(t *testing.T) {
	for _, tc := range []struct {
		code       string
		writes     z80effects.Registers
		analysable bool
		calls      []string
	}{
		{"OUT ($30), A", 0, true, nil},
		{"IN A, ($30)", z80effects.A, true, nil},
		{"LD BC, 0x10e2 / IN A, (C)", z80effects.BC | z80effects.A | z80effects.F, true, nil},
		// A balanced save of an unwritten pair restores it.
		{"PUSH DE / LD D, A / LD E, 0 / LD (HL), D / POP DE", 0, true, nil},
		// A save made after the pair was written does not.
		{"LD E, 1 / PUSH DE / LD D, A / POP DE", z80effects.D | z80effects.E, true, nil},
		{"PUSH AF / INC A / POP AF", 0, true, nil},
		// With control flow every instruction's writes count.
		{".l: PUSH DE / LD E, A / POP DE / DJNZ .l", z80effects.DE | z80effects.B, true, nil},
		{"CALL foo / LD A, 1", z80effects.A, false, []string{"foo"}},
		{"RST.LIL $10", 0, false, nil},
		{"PUSH HL", 0, false, nil}, // SP left moved
		{"LD SP, HL", 0, false, nil},
		{"JP (HL)", 0, false, nil},
		{"DB 1, 2", 0, false, nil},
		{"EXX", z80effects.BC | z80effects.DE | z80effects.HL | z80effects.BCAlt | z80effects.DEAlt | z80effects.HLAlt, true, nil},
	} {
		f := AnalyzeAsm(tc.code)
		if f.Analysable() != tc.analysable || f.Analysable() && f.Writes != tc.writes || !slices.Equal(f.Calls, tc.calls) {
			t.Errorf("%q: analysable=%v writes=%#x calls=%v, want %v %#x %v", tc.code, f.Analysable(), f.Writes, f.Calls, tc.analysable, tc.writes, tc.calls)
		}
	}
}

func TestUndeclaredAsmWrites(t *testing.T) {
	for _, tc := range []struct {
		code     string
		declared []string
		ret      string
		want     string
	}{
		{"LD BC, 0x10e2 / IN A, (C)", []string{"BC"}, "A", "F"},
		{"LD BC, 0x10e2 / IN A, (C)", []string{"BC", "F"}, "A", ""},
		{"INC A", []string{"A"}, "", "F"},
		{"PUSH BC / LD B, 3 / POP BC / XOR A", []string{"A", "F"}, "", ""},
		{"RST $10", []string{"A"}, "", ""},         // outside the text: not checked
		{"DB 0 / LD HL, 0", []string{"A"}, "", ""}, // cannot be analysed
		{"LD A, 1", []string{"Q"}, "", "?Q,A"},
	} {
		if got := strings.Join(UndeclaredAsmWrites(tc.code, tc.declared, tc.ret), ","); got != tc.want {
			t.Errorf("%q (clob %v) ret %s: %q, want %q", tc.code, tc.declared, tc.ret, got, tc.want)
		}
	}
}

// An asm-only callee whose text the tables read gets the contract of its text
// (OUT writes nothing), and call sites with that contract emit the text in
// place of CALL; a template the tables cannot read keeps the full ABI.
func TestAsmCalleeContractAndInline(t *testing.T) {
	build := func(tmpl string) string {
		m := &Module{}
		leaf := m.AddFunc("out30")
		lb := NewBuilder(leaf)
		lb.SwitchToNewBlock("entry")
		lb.Asm(tmpl, nil, nil, AllClasses, TyVoid, ClassAcc)
		leaf.Attrs.HasAsm = true
		lb.Ret()
		f := m.AddFunc("caller")
		b := NewBuilder(f)
		b.SwitchToNewBlock("entry")
		r := b.Const(7, TyU8, ClassGeneral)
		b.CallVoid("out30", nil, CallAttrs{})
		b.CallVoid("out30", nil, CallAttrs{})
		copy := b.Move(r, TyU8, ClassAcc)
		b.Ret(copy)
		f.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}
		ar := &AllocResult{Locs: map[Reg]PhysLoc{r: {Kind: LocReg, Name: "B"}, copy: {Kind: LocReg, Name: "A"}}}
		asm, err := Z80Codegen(m, ar)
		if err != nil {
			t.Fatal(err)
		}
		return asm
	}
	asm := build("OUT ($30), A")
	if !strings.Contains(asm, "; fun out30() ; clobbers: \n") {
		t.Fatalf("out30 contract not narrowed:\n%s", asm)
	}
	body := callerSection(t, asm)
	if strings.Contains(body, "CALL out30") || strings.Count(body, "OUT ($30), A") != 2 || strings.Contains(body, "PUSH") {
		t.Fatalf("caller does not inline the body without saves:\n%s", body)
	}
	got := runRAFragment(t, "CALL caller\nJP 0x7000\n"+asm, emulator.Registers{})
	if got.A != 7 {
		t.Fatalf("caller returned %d, want 7\n%s", got.A, asm)
	}
	asm = build("RST $10")
	if body := callerSection(t, asm); !strings.Contains(body, "PUSH BC") || !strings.Contains(body, "CALL out30") {
		t.Fatalf("RST callee must keep the full ABI:\n%s", body)
	}
}
