package mir2

import "testing"

// sumFixture: r10 = trunc16(sar32(sext(a)*sext(b) - sext(c)*sext(d), k)),
// with an optional instruction between the root sub and the truncation.
func sumFixture(k int64, between *Inst) (*Func, *Inst, *Inst) {
	m := &Module{}
	f := m.AddFunc("sumf")
	f.Contract.Params = []Param{{Reg: 1, Ty: TyI16}, {Reg: 2, Ty: TyI8}, {Reg: 3, Ty: TyI16}, {Reg: 4, Ty: TyI8}, {Reg: 20, Ty: TyI16}}
	f.Contract.Returns = []Return{{Ty: TyI16, Class: ClassPointer}}
	sx := func(dst, src Reg, from Ty) *Inst {
		return &Inst{Op: OpSext, Dst: dst, Src: [2]Reg{src}, SrcTy: from, Ty: TyI32}
	}
	root := &Inst{Op: OpSub, Dst: 9, Src: [2]Reg{7, 8}, Ty: TyI32}
	trunc := &Inst{Op: OpTrunc, Dst: 20, Src: [2]Reg{12}, SrcTy: TyI32, Ty: TyI16}
	insts := []*Inst{
		sx(5, 1, TyI16), sx(6, 2, TyI8), {Op: OpMul, Dst: 7, Src: [2]Reg{5, 6}, Ty: TyI32},
		sx(13, 3, TyI16), sx(14, 4, TyI8), {Op: OpMul, Dst: 8, Src: [2]Reg{13, 14}, Ty: TyI32},
		root,
		{Op: OpConst, Dst: 11, Imm: k, Ty: TyI32},
	}
	if between != nil {
		insts = append(insts, between)
	}
	insts = append(insts, &Inst{Op: OpSar, Dst: 12, Src: [2]Reg{9, 11}, Ty: TyI32}, trunc)
	f.Blocks = []*Block{{Label: "entry", Insts: insts, Term: &TermRet{Vals: []Reg{20}}}}
	return f, root, trunc
}

func TestRecognizeADLWideMulSum(t *testing.T) {
	f, root, _ := sumFixture(7, nil)
	if n := RecognizeADLWideMul(f); n != 1 || root.WideMul == nil || !root.WideMul.Extract || root.Dst != 20 || root.WideMul.Shift != 7 {
		t.Fatalf("sum not recognised: n=%d root=%+v", n, root)
	}
	// k > 8: a difference of two i16 x i8 products fits 24 bits (signed).
	f, root, _ = sumFixture(11, nil)
	if n := RecognizeADLWideMul(f); n != 1 || !root.WideMul.FillSigned {
		t.Fatalf("difference >> 11 not recognised: n=%d", n)
	}
	// A read of the truncation's register between the root and the
	// truncation keeps the shape (the root would overwrite it early).
	use := &Inst{Op: OpAdd, Dst: 30, Src: [2]Reg{20, 20}, Ty: TyI16}
	f, root, trunc := sumFixture(7, use)
	if RecognizeADLWideMul(f); root.WideMul != nil || trunc.Op != OpTrunc {
		t.Fatalf("rewrote across a use of r20")
	}
	// k = 17 exceeds the window of a 32-bit product.
	f, root, _ = sumFixture(17, nil)
	if RecognizeADLWideMul(f); root.WideMul != nil {
		t.Fatalf("k=17 rewritten")
	}
}

// A sum of two i16 x i8 products can reach 2^23 (-32768 * -128 twice), which
// does not fit 24 bits signed: only windows k <= 8 are admitted.
func TestRecognizeADLWideMulSumRange(t *testing.T) {
	for _, k := range []int64{8, 9, 14} {
		f, root, _ := sumFixture(k, nil)
		root.Op = OpAdd
		RecognizeADLWideMul(f)
		// For k > 8 the sum stays generic (its products may still become
		// whole-product forms).
		if got := root.WideMul != nil && root.WideMul.Extract; got != (k <= 8) {
			t.Fatalf("k=%d: sum recognised = %v", k, got)
		}
	}
}
