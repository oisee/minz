package mir2

import "testing"

// loopTestFunc builds
//
//	entry -> h1; h1 -> b1 | exit; b1 -> h2; h2 -> h2body | l1
//	h2body -> h2 (latch) | h2 (second latch via c2); c2 -> h2; l1 -> h1
//
// so h2 is a two-latch loop nested in h1.
func loopTestFunc() *Func {
	f := &Func{Name: "loops"}
	c := Reg(1)
	blk := func(label string, t Term) *Block {
		b := &Block{Label: label, Term: t}
		f.Blocks = append(f.Blocks, b)
		return b
	}
	blk("entry", &TermJmp{Target: "h1"})
	blk("h1", &TermBrIf{Cond: c, Then: "b1", Else: "exit"})
	blk("b1", &TermJmp{Target: "h2"})
	blk("h2", &TermBrIf{Cond: c, Then: "h2body", Else: "l1"})
	blk("h2body", &TermBrIf{Cond: c, Then: "h2", Else: "c2"})
	blk("c2", &TermJmp{Target: "h2"})
	blk("l1", &TermJmp{Target: "h1"})
	blk("exit", &TermRet{})
	f.Blocks[0].Insts = []*Inst{{Op: OpConst, Dst: c, Ty: TyBool, Imm: 1}}
	return f
}

func TestLoopDepthsNestedMultiLatch(t *testing.T) {
	f := loopTestFunc()
	got := loopDepths(f)
	want := map[string]int{"h1": 1, "b1": 1, "l1": 1, "h2": 2, "h2body": 2, "c2": 2}
	for label, d := range want {
		if got[label] != d {
			t.Errorf("depth(%s) = %d, want %d (all: %v)", label, got[label], d, got)
		}
	}
	for _, label := range []string{"entry", "exit"} {
		if got[label] != 0 {
			t.Errorf("depth(%s) = %d, want 0", label, got[label])
		}
	}
	w := blockWeights(f, 8, 3)
	if w["entry"] != 1 || w["h1"] != 8 || w["c2"] != 64 {
		t.Errorf("weights %v", w)
	}
	if w := blockWeights(f, 8, 1); w["c2"] != 8 {
		t.Errorf("cap 1: weight(c2) = %d, want 8", w["c2"])
	}
	if w := blockWeights(f, 8, 0); w["c2"] != 1 {
		t.Errorf("cap 0 must disable weighting, got %d", w["c2"])
	}
}

// A value live across a call pays the save of every register the callee
// writes, and nothing for registers it is proven not to write.
func TestCallCrossingCosts(t *testing.T) {
	locs := Z80PhysLocs
	idx := func(name string, kind LocKind) int {
		for i, l := range locs {
			if l.Name == name && l.Kind == kind {
				return i
			}
		}
		t.Fatalf("no loc %s", name)
		return -1
	}
	writes := map[string]bool{"A": true, "F": true, "H": true, "L": true, "HL": true}
	if c := callCrossingCost(locs[idx("DE", LocReg)], writes, false); c != 0 {
		t.Errorf("DE not written: cost %d, want 0", c)
	}
	if c := callCrossingCost(locs[idx("L", LocReg)], writes, false); c != callSavePairCost {
		t.Errorf("L written: cost %d, want %d", c, callSavePairCost)
	}
	if c := callCrossingCost(locs[idx("mem", LocMem)], writes, false); c != 0 {
		t.Errorf("memory home, no re-entry: cost %d, want 0", c)
	}
	if c := callCrossingCost(locs[idx("mem", LocMem)], writes, true); c != callSnapshotCost {
		t.Errorf("memory home, re-entry: cost %d, want %d", c, callSnapshotCost)
	}
	if c := callCrossingCost(locs[idx("IX", LocIXY)], allCallWrites, false); c != callSaveIndexCost {
		t.Errorf("IX under the full ABI: cost %d, want %d", c, callSaveIndexCost)
	}
}

// Copy-affinity edges: a move whose two sides can share a register costs
// nothing when they do, so the solver must not split them when the cheap
// homes of both coincide in cost.
func TestCopyAffinityJoinsMove(t *testing.T) {
	f := &Func{Name: "mv"}
	b := &Block{Label: "entry"}
	f.Blocks = []*Block{b}
	a, m := Reg(1), Reg(2)
	b.Insts = []*Inst{
		{Op: OpConst, Dst: a, Ty: TyU8, Cls: ClassGeneral, Imm: 3},
		{Op: OpMove, Dst: m, Src: [2]Reg{a}, Ty: TyU8, Cls: ClassGeneral},
	}
	f.Contract.Returns = []Return{{Ty: TyU8, Class: ClassGeneral}}
	b.Term = &TermRet{Vals: []Reg{m}}
	ar := pbqpSolve(f, ComputeLiveness(f), Z80CostTable{CopyAffinity: true}, nil)
	if ar.Locs[a] != ar.Locs[m] {
		t.Fatalf("move split across %v and %v", ar.Locs[a], ar.Locs[m])
	}
}
