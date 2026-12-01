package mir2

import "testing"

// nwBuilder builds small SSA functions for the no-wrap range tests.
type nwBuilder struct {
	f    *Func
	next Reg
	cur  *Block
}

func newNWBuilder(params ...Ty) (*nwBuilder, []Reg) {
	b := &nwBuilder{f: &Func{Name: "f"}, next: 1}
	var regs []Reg
	for _, t := range params {
		r := b.reg()
		b.f.Contract.Params = append(b.f.Contract.Params, Param{Reg: r, Ty: t})
		regs = append(regs, r)
	}
	b.block("entry")
	return b, regs
}

func (b *nwBuilder) reg() Reg { r := b.next; b.next++; return r }

func (b *nwBuilder) block(label string, params ...Ty) []Reg {
	blk := &Block{Label: label}
	var regs []Reg
	for _, t := range params {
		r := b.reg()
		blk.Params = append(blk.Params, BlockParam{Dst: r, Ty: t})
		regs = append(regs, r)
	}
	b.f.Blocks = append(b.f.Blocks, blk)
	b.cur = blk
	return regs
}

func (b *nwBuilder) emit(x *Inst) *Inst {
	if x.Dst == NoReg && x.Op != OpStore {
		x.Dst = b.reg()
	}
	b.cur.Insts = append(b.cur.Insts, x)
	return x
}

func (b *nwBuilder) c(t Ty, v int64) Reg { return b.emit(&Inst{Op: OpConst, Ty: t, Imm: v}).Dst }
func (b *nwBuilder) op(o Op, t Ty, x, y Reg) Reg {
	return b.emit(&Inst{Op: o, Ty: t, Src: [2]Reg{x, y}}).Dst
}
func (b *nwBuilder) add(t Ty, x Reg, k int64) *Inst {
	kr := b.c(t, k)
	return b.emit(&Inst{Op: OpAdd, Ty: t, Src: [2]Reg{x, kr}})
}
func (b *nwBuilder) cmp(cc CmpCond, x, y Reg) Reg {
	return b.emit(&Inst{Op: OpCmp, Ty: TyBool, Cond: cc, Src: [2]Reg{x, y}, SrcTy: TyU16}).Dst
}
func (b *nwBuilder) load(sym string, t Ty) Reg {
	a := b.emit(&Inst{Op: OpAddrOf, Ty: TyPtr, Sym: sym}).Dst
	return b.emit(&Inst{Op: OpLoad, Ty: t, Src: [2]Reg{a, NoReg}}).Dst
}
func (b *nwBuilder) store(sym string, t Ty, v Reg) {
	a := b.emit(&Inst{Op: OpAddrOf, Ty: TyPtr, Sym: sym}).Dst
	b.emit(&Inst{Op: OpStore, Ty: t, Src: [2]Reg{a, v}})
}
func (b *nwBuilder) jmp(to string, args ...Reg) { b.cur.Term = &TermJmp{Target: to, Args: args} }
func (b *nwBuilder) br(c Reg, then string, thenArgs []Reg, els string, elseArgs []Reg) {
	b.cur.Term = &TermBrIf{Cond: c, Then: then, ThenArgs: thenArgs, Else: els, ElseArgs: elseArgs}
}
func (b *nwBuilder) ret(v Reg) {
	b.cur.Term = &TermRet{Vals: []Reg{v}}
	b.f.Contract.Returns = []Return{{Ty: TyU16}}
}

// proof runs MarkADLNoWrapAdds and returns the bound recorded for add.
func (b *nwBuilder) proof(t *testing.T, add *Inst) (int64, bool) {
	t.Helper()
	if err := verifyFunc(b.f); err != nil {
		t.Fatalf("input not SSA: %v\n%s", err, dumpF(b.f))
	}
	MarkADLNoWrapAdds(b.f)
	p, ok := b.f.noWrapAdds[add]
	return p.hi, ok
}

// countedLoop: for (i = 0; i < bound; i++) { add i, k } with bound computed
// by mk in the entry block. Returns the builder and the add.
func countedLoop(t *testing.T, params []Ty, k int64, mk func(b *nwBuilder, p []Reg) Reg) (*nwBuilder, *Inst) {
	b, p := newNWBuilder(params...)
	bound := mk(b, p)
	zero := b.c(TyU16, 0)
	b.jmp("head", zero)
	i := b.block("head", TyU16)[0]
	b.br(b.cmp(CmpUlt, i, bound), "body", nil, "exit", nil)
	b.block("body")
	a := b.add(TyU16, i, k)
	one := b.c(TyU16, 1)
	nx := b.op(OpAdd, TyU16, i, one)
	b.jmp("head", nx)
	b.block("exit")
	b.ret(i)
	return b, a
}

func TestNoWrapRangeCountedLoops(t *testing.T) {
	cases := []struct {
		name   string
		params []Ty
		k      int64
		bound  func(b *nwBuilder, p []Reg) Reg
		want   bool
		hi     int64
	}{
		// i < ext(byte) <= 255: i <= 254, i + 4 <= 258.
		{"byte bound", []Ty{TyU8}, 4, func(b *nwBuilder, p []Reg) Reg {
			return b.emit(&Inst{Op: OpExt, Ty: TyU16, SrcTy: TyU8, Src: [2]Reg{p[0], NoReg}}).Dst
		}, true, 258},
		// i < 300 (constant).
		{"constant bound", nil, 255, func(b *nwBuilder, p []Reg) Reg { return b.c(TyU16, 300) }, true, 299 + 255},
		// i < n & 0x0FFF.
		{"masked bound", []Ty{TyU16}, 7, func(b *nwBuilder, p []Reg) Reg {
			return b.op(OpAnd, TyU16, p[0], b.c(TyU16, 0x0FFF))
		}, true, 0x0FFE + 7},
		// i < n, n unknown: i <= 65534, so i + 1 <= 65535 does not wrap ...
		{"unknown bound, +1", []Ty{TyU16}, 1, func(b *nwBuilder, p []Reg) Reg { return p[0] }, true, 0xFFFF},
		// ... but i + 2 can (i = 65534): refused.
		{"unknown bound, +2", []Ty{TyU16}, 2, func(b *nwBuilder, p []Reg) Reg { return p[0] }, false, 0},
		// i < n >> 4.
		{"shifted bound", []Ty{TyU16}, 255, func(b *nwBuilder, p []Reg) Reg {
			return b.op(OpShr, TyU16, p[0], b.c(TyU8, 4))
		}, true, 0x0FFE + 255},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b, a := countedLoop(t, tc.params, tc.k, tc.bound)
			hi, ok := b.proof(t, a)
			if ok != tc.want || ok && hi != tc.hi {
				t.Fatalf("proof %v hi %d, want %v hi %d\n%s", ok, hi, tc.want, tc.hi, dumpF(b.f))
			}
		})
	}
}

// The #370 repro: arr[i + 1] with i a parameter. Nothing bounds i.
func TestNoWrapRangeParameterRefused(t *testing.T) {
	b, p := newNWBuilder(TyU16)
	a := b.add(TyU16, p[0], 1)
	b.ret(a.Dst)
	if _, ok := b.proof(t, a); ok {
		t.Fatalf("proof for i + 1 with an unknown i\n%s", dumpF(b.f))
	}
}

// for (i = n; i > 0; i--) { add i, 1 }: i is 1..65535 in the body; i + 1
// wraps for i = 65535 and must be refused.
func TestNoWrapRangeDownCountRefused(t *testing.T) {
	b, p := newNWBuilder(TyU16)
	b.jmp("head", p[0])
	i := b.block("head", TyU16)[0]
	zero := b.c(TyU16, 0)
	b.br(b.cmp(CmpUgt, i, zero), "body", nil, "exit", nil)
	b.block("body")
	a := b.add(TyU16, i, 1)
	one := b.c(TyU16, 1)
	b.jmp("head", b.op(OpSub, TyU16, i, one))
	b.block("exit")
	b.ret(i)
	if _, ok := b.proof(t, a); ok {
		t.Fatalf("proof for i + 1 under i > 0\n%s", dumpF(b.f))
	}
	// The range itself: 1..65535.
	u := newRangeFacts(b.f)
	if lo, hi, ok := u.RangeAt(i, b.f.Blocks[2]); !ok || lo != 1 || hi != 0xFFFF {
		t.Fatalf("range of i in the body = %d..%d %v, want 1..65535", lo, hi, ok)
	}
}

// A fact holds only where its edge dominates: the else side of i < 1000,
// a join after the if, and a signed compare give nothing.
func TestNoWrapRangeFactScope(t *testing.T) {
	build := func(cc CmpCond, where string) (*nwBuilder, *Inst) {
		b, p := newNWBuilder(TyU16)
		i := p[0]
		lim := b.c(TyU16, 1000)
		b.br(b.cmp(cc, i, lim), "then", nil, "else", nil)
		b.block("then")
		var a *Inst
		if where == "then" {
			a = b.add(TyU16, i, 5)
		}
		b.jmp("join")
		b.block("else")
		if where == "else" {
			a = b.add(TyU16, i, 5)
		}
		b.jmp("join")
		b.block("join")
		if where == "join" {
			a = b.add(TyU16, i, 5)
		}
		b.ret(i)
		return b, a
	}
	b, a := build(CmpUlt, "then")
	if hi, ok := b.proof(t, a); !ok || hi != 999+5 {
		t.Fatalf("then side of i < 1000: proof %v hi %d, want 1004", ok, hi)
	}
	for _, w := range []string{"else", "join"} {
		b, a := build(CmpUlt, w)
		if _, ok := b.proof(t, a); ok {
			t.Errorf("%s side of i < 1000: unexpected proof", w)
		}
	}
	b, a = build(CmpLt, "then")
	if _, ok := b.proof(t, a); ok {
		t.Errorf("signed i < 1000: unexpected proof")
	}
	// uge on the not-taken edge is i < 1000.
	b, a = build(CmpUge, "else")
	if hi, ok := b.proof(t, a); !ok || hi != 1004 {
		t.Errorf("else side of i >= 1000: proof %v hi %d, want 1004", ok, hi)
	}
}

// The C lowering of
//
//	count = 0; if (n > 4) count = n - 4; if (count > limit) count = limit;
//	for (i = 0; i < count; ++i) ... source[i + 4] ...
//
// loads n and limit twice. count <= 65531, so i + 4 <= 65534. With a store
// to limit between its two loads, the second load is unbounded and the
// proof must go.
func TestNoWrapRangeClampedCount(t *testing.T) {
	build := func(storeBetween bool) (*nwBuilder, *Inst) {
		b, _ := newNWBuilder()
		n := b.load("n", TyU16)
		zero := b.c(TyU16, 0)
		b.br(b.cmp(CmpUgt, n, b.c(TyU16, 4)), "then1", nil, "join2", []Reg{zero})
		b.block("then1")
		n2 := b.load("n", TyU16)
		d := b.op(OpSub, TyU16, n2, b.c(TyU16, 4))
		b.jmp("join2", d)
		c1 := b.block("join2", TyU16)[0]
		lim := b.load("limit", TyU16)
		b.br(b.cmp(CmpUgt, c1, lim), "then3", nil, "join4", []Reg{c1})
		b.block("then3")
		if storeBetween {
			b.store("limit", TyU16, b.c(TyU16, 0xFFFF))
		}
		lim2 := b.load("limit", TyU16)
		b.jmp("join4", lim2)
		count := b.block("join4", TyU16)[0]
		z := b.c(TyU16, 0)
		b.jmp("head", z, count)
		hp := b.block("head", TyU16, TyU16)
		i, cnt := hp[0], hp[1]
		b.br(b.cmp(CmpUlt, i, cnt), "body", nil, "exit", nil)
		b.block("body")
		a := b.add(TyU16, i, 4)
		one := b.c(TyU16, 1)
		b.jmp("head", b.op(OpAdd, TyU16, i, one), cnt) // count is an invariant parameter
		b.block("exit")
		b.ret(i)
		return b, a
	}
	b, a := build(false)
	if hi, ok := b.proof(t, a); !ok || hi != 65530+4 {
		t.Fatalf("clamped count: proof %v hi %d, want 65534\n%s", ok, hi, dumpF(b.f))
	}
	b, a = build(true)
	if _, ok := b.proof(t, a); ok {
		t.Fatalf("store between the loads of limit: unexpected proof\n%s", dumpF(b.f))
	}
}

// The fold's limit depends on how the offset is widened: zero extension
// allows i + k up to 0xFFFF, a signed offset only up to 0x7FFF.
func TestADLFoldNoWrapSignedLimit(t *testing.T) {
	i, k, s, p := Reg(1), Reg(2), Reg(3), Reg(4)
	add := &Inst{Op: OpAdd, Dst: s, Ty: TyU16, Src: [2]Reg{i, k}}
	ptr := &Inst{Op: OpPtrAdd, Dst: p, Ty: TyPtr, Src: [2]Reg{5, s}}
	f := &Func{noWrapAdds: map[*Inst]noWrapProof{add: {k: 1, hi: 0x9000}}}
	info := map[Reg]RegInfo{i: {Ty: TyU16}, s: {Ty: TyU16}}
	if !adlFoldNoWrap(f, info, ptr, add, i, 1) {
		t.Errorf("unsigned offset, i + 1 <= 0x9000: refused")
	}
	if adlFoldNoWrap(f, info, ptr, add, i, 2) {
		t.Errorf("proof for k = 1 used for k = 2")
	}
	info[i] = RegInfo{Ty: TyI16}
	if adlFoldNoWrap(f, info, ptr, add, i, 1) {
		t.Errorf("signed index, i + 1 up to 0x9000: folded")
	}
	info[i] = RegInfo{Ty: TyU16}
	ptr.OffsetSign = OffsetSigned
	if adlFoldNoWrap(f, info, ptr, add, i, 1) {
		t.Errorf("signed offset, i + 1 up to 0x9000: folded")
	}
	f.noWrapAdds[add] = noWrapProof{k: 1, hi: 0x7FFF}
	if !adlFoldNoWrap(f, info, ptr, add, i, 1) {
		t.Errorf("signed offset, i + 1 <= 0x7FFF: refused")
	}
	if adlFoldNoWrap(&Func{}, info, ptr, add, i, 1) {
		t.Errorf("no proof recorded: folded")
	}
}
