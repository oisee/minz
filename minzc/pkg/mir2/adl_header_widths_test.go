package mir2

import (
	"strings"
	"testing"
)

// The header-width check accepts headers whose narrow type names belong to
// byte and word values and rejects one that prints a 24-bit pointer with a
// type name the upper-byte pass reads as narrow (it would treat the
// pointer's bits 16-23 as dead across the call).
func TestVerifyADLHeaderWidths(t *testing.T) {
	m := &Module{PointerBits: 24}
	f := m.AddFunc("bump")
	b := NewBuilder(f)
	b.SwitchToNewBlock("entry")
	p := b.Param("p", PtrFor(24), ClassPointer)
	n := b.Param("n", TyU16, ClassIndex)
	b.Ret(b.PtrAdd(p, n, ClassPointer))
	f.Contract.Returns = []Return{{Ty: PtrFor(24), Class: ClassPointer}}
	AssignValueReprs(m, TargetEZ80)
	good := "; fun bump(p: ptr = HL, n: u16 = DE) -> ptr = HL ; clobbers: DE, HL\nbump:\n    ADD HL, DE\n    RET\n"
	if k, err := verifyADLHeaderWidths(good, m, TargetEZ80); err != nil || k != 1 {
		t.Fatalf("good header: checked %d, %v", k, err)
	}
	bad := strings.Replace(good, "p: ptr", "p: u16", 1)
	if _, err := verifyADLHeaderWidths(bad, m, TargetEZ80); err == nil || !strings.Contains(err.Error(), "parameter 0 is printed u16") {
		t.Fatalf("pointer parameter printed u16: %v", err)
	}
	badRet := strings.Replace(good, "-> ptr", "-> u16", 1)
	if _, err := verifyADLHeaderWidths(badRet, m, TargetEZ80); err == nil || !strings.Contains(err.Error(), "return value is printed u16") {
		t.Fatalf("pointer return printed u16: %v", err)
	}
	if k, err := verifyADLHeaderWidths(bad, m, TargetZ80); err != nil || k != 0 {
		t.Fatalf("checked on the Z80: %d %v", k, err)
	}
}
