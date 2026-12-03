package mir2

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"testing"
)

// TestEZ80HomeSequences runs word operations whose eZ80 sequence depends on
// where the allocator put the operands (ADR 0056 decision 3: pair copies,
// ADD IX,rr in place, SUB staged straight into HL, NEG of an index pair,
// LD (nn),IX into a padded global, LEA-staged word stores through HL) with
// random register homes, random register contents and random liveness
// (operands dead, live, or every other register busy). The probe hands every
// value it keeps to stores into globals (invBuild), so the check is: the
// result, every operand that stays live and every busy filler value are
// exact, and a word store through a pointer writes exactly two bytes.
// MZ_HOMESEQ_SEEDS sets the number of cases (default 2000).
func TestEZ80HomeSequences(t *testing.T) {
	n := 2000
	if v, err := strconv.Atoi(os.Getenv("MZ_HOMESEQ_SEEDS")); err == nil && v > 0 {
		n = v
	}
	pairs := []string{"HL", "DE", "BC", "IX", "IY"}
	for seed := 0; seed < n; seed++ {
		rng := rand.New(rand.NewSource(int64(seed)))
		pick := func(excl ...string) string {
			for {
				p := pairs[rng.Intn(len(pairs))]
				ok := true
				for _, e := range excl {
					if p == e {
						ok = false
					}
				}
				if ok {
					return p
				}
			}
		}
		ctx := invContexts[rng.Intn(len(invContexts))]
		var p invProbe
		var want func(a, b uint32) uint32
		kind := []string{"add", "sub", "neg", "store", "copy"}[rng.Intn(5)]
		a := pick()
		bb := pick(a)
		d := pick()
		if ctx != ctxDead {
			d = pick(a, bb) // a live operand and the result interfere
		}
		switch kind {
		case "add", "sub":
			op := OpAdd
			want = func(x, y uint32) uint32 { return (x + y) & 0xFFFF }
			if kind == "sub" {
				op = OpSub
				want = func(x, y uint32) uint32 { return (x - y) & 0xFFFF }
			}
			p = invProbe{
				params: []invHome{{1, TyU16, ClassPair, a}, {2, TyU16, ClassPair, bb}},
				temps:  []invHome{{3, TyU16, ClassPair, d}},
				insts:  []*Inst{{Op: op, Dst: 3, Src: [2]Reg{1, 2}, Ty: TyU16, Cls: ClassPair}},
				result: []Reg{3},
			}
			if rng.Intn(4) == 0 && ctx == ctxDead { // in place: result where the first operand was
				p.temps[0].home = a
			}
			if rng.Intn(5) == 0 { // x op x: one value as both operands
				p.params = p.params[:1]
				p.insts[0].Src[1] = 1
				want2 := want
				want = func(x, _ uint32) uint32 { return want2(x, x) }
			}
		case "neg":
			want = func(x, _ uint32) uint32 { return (-x) & 0xFFFF }
			p = invProbe{
				params: []invHome{{1, TyU16, ClassPair, a}},
				temps:  []invHome{{3, TyU16, ClassPair, d}},
				insts:  []*Inst{{Op: OpNeg, Dst: 3, Src: [2]Reg{1, 0}, Ty: TyU16, Cls: ClassPair}},
				result: []Reg{3},
			}
		case "copy":
			want = func(x, _ uint32) uint32 { return x & 0xFFFF }
			if d == a {
				d = bb
			}
			p = invProbe{
				params: []invHome{{1, TyU16, ClassPair, a}},
				temps:  []invHome{{3, TyU16, ClassPair, d}},
				insts:  []*Inst{{Op: OpMove, Dst: 3, Src: [2]Reg{1, 0}, Ty: TyU16, Cls: ClassPair}},
				result: []Reg{3},
			}
		case "store":
			ptr := []string{"HL", "HL", "DE", "IX"}[rng.Intn(4)]
			bb = pick(ptr)
			p = invProbe{
				params: []invHome{{1, TyPtr, ClassPointer, ptr}, {2, TyU16, ClassPair, bb}},
				insts:  []*Inst{{Op: OpStore, Src: [2]Reg{1, 2}, Ty: TyU16}},
			}
			if rng.Intn(2) == 0 {
				// One more value kept across the store in one other pair
				// (some scratch pairs free, not all).
				p.params = append(p.params, invHome{4, TyPtr, ClassPair, pick(ptr, bb)})
				p.result = []Reg{4}
			}
		}
		m, _, ar := invBuild(p, ctx, false)
		regs := map[string]uint32{}
		for _, r := range pairs {
			regs[r] = uint32(rng.Intn(1 << 24))
		}
		accIn := byte(rng.Intn(256))
		bufAddr := uint32(0x060000 + rng.Intn(0x1000)*4)
		mem := map[uint32]byte{}
		for i := uint32(0); i < 4; i++ {
			mem[bufAddr+i] = byte(rng.Intn(256))
		}
		if kind == "store" {
			regs[p.params[0].home] = bufAddr
		}
		res, err := invExec(m, ar, regs, accIn, mem)
		if err != nil {
			t.Fatalf("seed %d %s %s: %v\n%s", seed, kind, ctx, err, res.text)
		}
		word := func(sym string) uint32 {
			addr, ok := res.syms[sym]
			if !ok {
				t.Fatalf("seed %d: no symbol %s\n%s", seed, sym, res.text)
			}
			return uint32(res.bus.Mem[addr]) | uint32(res.bus.Mem[addr+1])<<8
		}
		fail := func(format string, args ...any) {
			t.Fatalf("seed %d %s %s homes %v: %s\n%s", seed, kind, ctx, p.params, fmt.Sprintf(format, args...), res.text)
		}
		home := map[Reg]string{}
		for _, h := range p.params {
			home[h.reg] = h.home
		}
		if kind == "store" {
			got := uint32(res.bus.Mem[bufAddr]) | uint32(res.bus.Mem[bufAddr+1])<<8
			if wantv := regs[home[2]] & 0xFFFF; got != wantv {
				fail("stored %04X, want %04X", got, wantv)
			}
			if res.bus.Mem[bufAddr+2] != mem[bufAddr+2] {
				fail("store wrote a third byte")
			}
		} else {
			var y uint32
			if len(p.params) > 1 {
				y = regs[home[2]]
			}
			if got, w := word("sink_r3"), want(regs[home[1]], y); got != w {
				fail("result %04X, want %04X", got, w)
			}
		}
		if kept := p.result; kind == "store" && len(kept) == 1 {
			addr := res.syms["sink_r4"]
			got := uint32(res.bus.Mem[addr]) | uint32(res.bus.Mem[addr+1])<<8 | uint32(res.bus.Mem[addr+2])<<16
			if w := regs[p.params[2].home]; got != w {
				fail("kept %s = %06X, want %06X", p.params[2].home, got, w)
			}
		}
		if ctx != ctxDead {
			for _, h := range p.params {
				w := regs[h.home] & 0xFFFF
				if h.ty == TyPtr {
					addr := res.syms[fmt.Sprintf("sink_r%d", h.reg)]
					got := uint32(res.bus.Mem[addr]) | uint32(res.bus.Mem[addr+1])<<8 | uint32(res.bus.Mem[addr+2])<<16
					if got != regs[h.home] {
						fail("live pointer %s = %06X, want %06X", h.home, got, regs[h.home])
					}
					continue
				}
				if got := word(fmt.Sprintf("sink_r%d", h.reg)); got != w {
					fail("live operand %s = %04X, want %04X", h.home, got, w)
				}
			}
		}
		if ctx == ctxFull {
			used := map[string]bool{}
			for _, h := range append(append([]invHome{}, p.params...), p.temps...) {
				used[invPairOf(h.home)] = true
			}
			next := 90
			for _, pr := range []string{"A", "BC", "DE", "HL", "IX", "IY"} {
				if used[pr] {
					continue
				}
				sym := fmt.Sprintf("sink_r%d", next)
				next++
				addr := res.syms[sym]
				if pr == "A" {
					if res.bus.Mem[addr] != accIn {
						fail("busy A = %02X, want %02X", res.bus.Mem[addr], accIn)
					}
					continue
				}
				got := uint32(res.bus.Mem[addr]) | uint32(res.bus.Mem[addr+1])<<8 | uint32(res.bus.Mem[addr+2])<<16
				if got != regs[pr] {
					fail("busy %s = %06X, want %06X", pr, got, regs[pr])
				}
			}
		}
	}
}
