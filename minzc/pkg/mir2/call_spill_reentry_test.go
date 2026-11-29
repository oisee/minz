package mir2

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
)

// callSpillReentryModule builds caller() -> u8 = 7 with the constant in its
// static spill home across a call to leaf. shape selects what leaf does.
func callSpillReentryModule(shape string) (*Module, *AllocResult) {
	m := &Module{}
	leaf := m.AddFunc("leaf")
	if shape == "extern" {
		leaf.Attrs.IsExtern = true
	} else {
		lb := NewBuilder(leaf)
		lb.SwitchToNewBlock("entry")
		if tmpl, ok := strings.CutPrefix(shape, "asm:"); ok {
			lb.Asm(tmpl, nil, nil, AllClasses, TyVoid, ClassAcc)
			leaf.Attrs.HasAsm = true
		}
		switch shape {
		case "mutual":
			lb.CallVoid("caller", nil, CallAttrs{})
		case "via":
			lb.CallVoid("mid", nil, CallAttrs{})
		case "unknown":
			lb.CallVoid("elsewhere", nil, CallAttrs{})
		}
		lb.Ret()
	}
	if shape == "via" {
		mid := m.AddFunc("mid")
		mb := NewBuilder(mid)
		mb.SwitchToNewBlock("entry")
		mb.CallVoid("caller", nil, CallAttrs{})
		mb.Ret()
	}
	f := m.AddFunc("caller")
	b := NewBuilder(f)
	b.SwitchToNewBlock("entry")
	r := b.Const(7, TyU8, ClassGeneral)
	b.CallVoid("leaf", nil, CallAttrs{})
	copy := b.Move(r, TyU8, ClassAcc)
	b.Ret(copy)
	f.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}
	ar := &AllocResult{Locs: map[Reg]PhysLoc{r: {Kind: LocMem}, copy: {Kind: LocReg, Name: "A"}}}
	return m, ar
}

func callerSection(t *testing.T, asm string) string {
	t.Helper()
	i := strings.Index(asm, "\ncaller:")
	if i < 0 {
		t.Fatalf("no caller:\n%s", asm)
	}
	return asm[i:]
}

// A static spill home is written only by an activation of its own function,
// so it is snapshotted around a call exactly when the callee may re-enter
// the caller (directly, through another function, or through code the module
// does not describe).
func TestCallSpillHomeSavedOnlyWhenCalleeMayReenter(t *testing.T) {
	for _, tc := range []struct {
		shape string
		saved bool
	}{
		{"leaf", false},
		{"mutual", true},
		{"via", true},
		{"unknown", true},
		{"extern", true},
		// Inline asm: re-entry follows the template's own calls.
		{"asm:OUT ($30), A", false},
		{"asm:RST $10", false},       // ROM/MOS: outside the module
		{"asm:CALL $1234", false},    // a numeric address: outside the module
		{"asm:CALL caller", true},    // a module function: an edge
		{"asm:CALL elsewhere", true}, // an unknown label may be module code
		{"asm:JP (HL)", true},        // indirect: any code
		{"asm:DB $CD, 0, 0", true},   // data: anything
	} {
		t.Run(tc.shape, func(t *testing.T) {
			m, ar := callSpillReentryModule(tc.shape)
			asm, err := Z80Codegen(m, ar)
			if err != nil {
				t.Fatal(err)
			}
			body := callerSection(t, asm)
			if got := strings.Contains(body, "EX (SP), HL"); got != tc.saved {
				t.Fatalf("snapshot saved=%v, want %v:\n%s", got, tc.saved, body)
			}
			if tc.shape == "leaf" || tc.shape == "asm:OUT ($30), A" {
				got := runRAFragment(t, "CALL caller\nJP 0x7000\n"+asm, emulator.Registers{})
				if got.A != 7 {
					t.Fatalf("caller returned %d, want 7\n%s", got.A, asm)
				}
			}
		})
	}
}
