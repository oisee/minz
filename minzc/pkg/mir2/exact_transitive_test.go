package mir2

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
)

// A body that calls only proven callees is proven: each call adds its
// callee's set, a tail JP ends the path like RET, and calls to anything not
// known (runtime helpers, unproven functions, the function itself) refuse.
func TestExactWritesThroughProvenCallees(t *testing.T) {
	m := &Module{}
	f := exactLeaf(m, "mid", &Return{Ty: TyU8, Class: ClassAcc})
	f.Entry().Insts = append([]*Inst{{Op: OpCall, Sym: "leaf"}}, f.Entry().Insts...)
	known := map[string]map[string]bool{"leaf": {"D": true, "E": true}}
	for _, tc := range []struct{ name, body, want, reason string }{
		{"call", "    LD A, 1\n    CALL leaf\n    RET\n", "A,D,E", ""},
		{"conditional call", "    AND A\n    CALL NZ, leaf\n    LD C, A\n    RET\n", "A,C,D,E,F", ""},
		{"call with saves", "    PUSH DE\n    CALL leaf\n    POP DE\n    RET\n", "D,E", ""},
		{"tail jump", "    LD A, 1\n    JP leaf\n", "A,D,E", ""},
		{"conditional tail jump", "    AND A\n    JP Z, leaf\n    LD B, A\n    RET\n", "A,B,D,E,F", ""},
		{"tail jump with pushed bytes", "    PUSH BC\n    JP leaf\n", "", "tail call with pushed"},
		{"unknown callee", "    CALL leaf\n    CALL other\n    RET\n", "", "calls other"},
	} {
		w, reason := exactWritesWith(f, "\nmid:\n"+tc.body+"\nnext:\n    RET\n", known)
		if tc.reason != "" {
			if !strings.Contains(reason, tc.reason) {
				t.Errorf("%s: writes %q reason %q, want %q", tc.name, writeList(w), reason, tc.reason)
			}
			continue
		}
		if reason != "" || writeList(w) != tc.want {
			t.Errorf("%s: writes %q reason %q, want %q", tc.name, writeList(w), reason, tc.want)
		}
	}
	// The MIR side still refuses calls to unproven functions and to itself.
	if _, reason := exactWritesWith(f, "\nmid:\n    CALL leaf\n    RET\n", nil); reason != "calls" {
		t.Errorf("unproven callee: reason %q", reason)
	}
	self := map[string]map[string]bool{"mid": {"A": true}, "leaf": {"D": true}}
	f.Entry().Insts = append([]*Inst{{Op: OpCall, Sym: "mid"}}, f.Entry().Insts...)
	if _, reason := exactWritesWith(f, "\nmid:\n    CALL mid\n    RET\n", self); reason == "" {
		t.Error("recursive body proven")
	}
}

// DEC SP / PUSH / INC SP / POP and PUSH / DEC SP / POP / INC SP shift a pair
// by a byte through the free stack: net depth zero, only the POP register
// written. A label inside the sequence or a POP AF refuses.
func TestExactWritesByteShiftThroughStack(t *testing.T) {
	m := &Module{}
	f := exactLeaf(m, "leaf", &Return{Ty: TyU16, Class: ClassPointer})
	for _, tc := range []struct{ name, body, want, reason string }{
		{"right", "    DEC SP\n    PUSH HL\n    INC SP\n    POP HL\n    RET\n", "H,L", ""},
		{"left", "    PUSH HL\n    DEC SP\n    POP DE\n    INC SP\n    RET\n", "D,E", ""},
		{"label inside", "    DEC SP\n    PUSH HL\n.leaf_x:\n    INC SP\n    POP HL\n    JR .leaf_x\n", "", "SP access"},
		{"POP AF", "    DEC SP\n    PUSH HL\n    INC SP\n    POP AF\n    RET\n", "", "SP access"},
		{"bare DEC SP", "    DEC SP\n    INC SP\n    RET\n", "", "SP access"},
	} {
		w, reason := exactWritesReason(f, "\nleaf:\n"+tc.body+"\nnext:\n    RET\n")
		if tc.reason != "" {
			if !strings.Contains(reason, tc.reason) {
				t.Errorf("%s: writes %q reason %q, want %q", tc.name, writeList(w), reason, tc.reason)
			}
			continue
		}
		if reason != "" || writeList(w) != tc.want {
			t.Errorf("%s: writes %q reason %q, want %q", tc.name, writeList(w), reason, tc.want)
		}
	}
}

// End to end: caller -> mid -> leaf, with the caller keeping B live across
// the call. leaf and mid write neither B nor C, so the caller does not save
// BC; the result is checked on the Z80 against the VM.
func TestExactClobbersTransitiveCallSite(t *testing.T) {
	m := &Module{}
	leaf := m.AddFunc("leaf")
	lb := NewBuilder(leaf)
	lb.SwitchToNewBlock("entry")
	one := lb.Const(3, TyU8, ClassAcc)
	lb.Ret(one)
	leaf.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}

	mid := m.AddFunc("mid")
	mb := NewBuilder(mid)
	mb.SwitchToNewBlock("entry")
	r := mb.Call("leaf", nil, TyU8, ClassAcc, CallAttrs{})
	k := mb.Const(5, TyU8, ClassGeneral)
	s := mb.BinOp(OpAdd, r, k, TyU8, ClassAcc)
	mb.Ret(s)
	mid.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}

	caller := m.AddFunc("caller")
	cb := NewBuilder(caller)
	cb.SwitchToNewBlock("entry")
	x := cb.Param("x", TyU8, ClassCounter)
	y := cb.Call("mid", nil, TyU8, ClassAcc, CallAttrs{})
	z := cb.BinOp(OpXor, y, x, TyU8, ClassAcc)
	cb.Ret(z)
	caller.Contract.Returns = []Return{{Ty: TyU8, Class: ClassAcc}}
	ar := &AllocResult{Locs: map[Reg]PhysLoc{one: {Name: "A"}, r: {Name: "A"}, k: {Name: "E"}, s: {Name: "A"}, x: {Name: "B"}, y: {Name: "A"}, z: {Name: "A"}}}
	asm, err := Z80Codegen(m, ar)
	if err != nil {
		t.Fatal(err)
	}
	at := strings.Index(asm, "\ncaller:")
	if at < 0 || strings.Contains(asm[at:], "PUSH BC") {
		t.Fatalf("caller saves BC around a call that cannot write it:\n%s", asm)
	}
	if !strings.Contains(asm, "; fun mid() -> u8 = A ; clobbers: A, F") {
		t.Fatalf("mid header not narrowed:\n%s", asm)
	}
	vm := NewVM(m)
	for _, v := range []uint8{0, 0x5a, 0xff} {
		want, e := vm.Call("caller", []Value{{I: int64(v)}})
		if e != nil {
			t.Fatal(e)
		}
		got := runRAFragment(t, "CALL caller\nJP 0x7000\n"+asm, emulator.Registers{BC: uint16(v) << 8})
		if int64(got.A) != want[0].I {
			t.Fatalf("x=%d: Z80 %d, VM %d\n%s", v, got.A, want[0].I, asm)
		}
	}
}
