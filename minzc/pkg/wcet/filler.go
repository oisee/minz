package wcet

import (
	"fmt"

	"github.com/minz/minzc/pkg/z80effects"
)

// Exact-time fillers (docs/Exact_Time.md): instruction sequences of a given
// T-state count that change no live register and no live flag.
//
// Always safe: NOP (4 T), JP $+3 (10 T), PUSH HL / POP HL (21 T; writes two
// bytes below SP, as any CALL does). With a dead register r: LD r,0 (7 T).
// With a dead pair: INC rr (6 T). With a flag of known value: RET cc (5 T)
// and JR cc,$+2 (7 T, Z and C only) whose condition is false, so they never
// branch; the cost report proves that from the same flag analysis
// (Facts.FlagPrune). With dead flags and no known flag, SCF (4 T) makes C
// known. A remainder of 1-3 T is never a new instruction: the search swaps
// a NOP for a 5, 6 or 7 T filler instead. Long fillers count B down with
// DJNZ (13 T a turn), saving BC around the loop when B is live.

// FillContext describes the point where a filler goes.
type FillContext struct {
	// Live are the registers that hold a value read later (F included).
	Live z80effects.Registers
	// KnownMask and KnownVal: flags (F bits) with a value proved here.
	KnownMask, KnownVal byte
	// ResumeT, when positive, is the exact cost of ResumeCall (a CALL of a
	// background job's resume function, the CALL included): a filler that
	// changes no register, flag or memory of the caller's, so fillers of
	// woven functions spend their time on the job (docs/Exact_Time.md).
	ResumeT    int64
	ResumeCall string
}

func (c FillContext) dead(r z80effects.Registers) bool { return c.Live&r == 0 }

type fillItem struct {
	t, w  int64 // T-states and weight (bytes, with a penalty for stack use)
	text  string
	order int // emission order: flag-dependent fillers first
}

// fillDP is the largest count solved without a counting loop.
const fillDP = 4096

// fillItems lists the fillers usable in c; scf reports that the flag
// fillers need an SCF first.
func fillItems(c FillContext) (items []fillItem, scf bool) {
	items = []fillItem{
		{4, 1, "NOP", 3},
		{10, 3, "JP $+3", 4},
		{21, 6, "PUSH HL\nPOP HL", 5},
	}
	if c.ResumeT >= 4 && c.ResumeCall != "" {
		// As many resumes as fit: each outweighs every byte saved.
		items = append(items, fillItem{c.ResumeT, -100000, c.ResumeCall, 6})
	}
	for _, r := range []struct {
		reg  z80effects.Registers
		name string
	}{{z80effects.A, "A"}, {z80effects.B, "B"}, {z80effects.C, "C"}, {z80effects.D, "D"}, {z80effects.E, "E"}, {z80effects.H, "H"}, {z80effects.L, "L"}} {
		if c.dead(r.reg) {
			items = append(items, fillItem{7, 2, "LD " + r.name + ", 0", 2})
			break
		}
	}
	for _, r := range []struct {
		reg  z80effects.Registers
		name string
	}{{z80effects.BC, "BC"}, {z80effects.DE, "DE"}, {z80effects.HL, "HL"}} {
		if c.dead(r.reg) {
			items = append(items, fillItem{6, 1, "INC " + r.name, 2})
			break
		}
	}
	mask, val := c.KnownMask, c.KnownVal
	if mask&(flagS|flagZ|flagPV|flagC) == 0 && c.dead(z80effects.F) {
		mask, val, scf = flagC, flagC, true
	}
	// A condition that is false: its RET and JR never branch.
	type cond struct {
		bit        byte
		ifSet, clr string // the false condition when the flag is set / clear
		jr         bool
	}
	for _, k := range []cond{{flagC, "NC", "C", true}, {flagZ, "NZ", "Z", true}, {flagPV, "PO", "PE", false}, {flagS, "P", "M", false}} {
		if mask&k.bit == 0 {
			continue
		}
		cc := k.clr
		if val&k.bit != 0 {
			cc = k.ifSet
		}
		items = append(items, fillItem{5, 1, "RET " + cc, 1})
		if k.jr {
			items = append(items, fillItem{7, 2, "JR " + cc + ", $+2", 1})
		}
		break
	}
	return items, scf
}

// fillTable holds the lightest multiset of items for every count up to a
// limit.
type fillTable struct {
	items []fillItem
	best  []int64
	pick  []int
}

const noFill = int64(1) << 60

func newFillTable(limit int64, items []fillItem) *fillTable {
	if limit < 0 {
		limit = 0
	}
	tb := &fillTable{items: items, best: make([]int64, limit+1), pick: make([]int, limit+1)}
	for i := int64(1); i <= limit; i++ {
		tb.best[i] = noFill
		for j, it := range items {
			if it.t <= i && tb.best[i-it.t] != noFill && tb.best[i-it.t]+it.w < tb.best[i] {
				tb.best[i] = tb.best[i-it.t] + it.w
				tb.pick[i] = j
			}
		}
	}
	return tb
}

// weight is the lightest weight for t, or noFill.
func (tb *fillTable) weight(t int64) int64 {
	if t < 0 || t >= int64(len(tb.best)) {
		return noFill
	}
	return tb.best[t]
}

func (tb *fillTable) items_(t int64) []fillItem {
	var out []fillItem
	for i := t; i > 0; i -= tb.items[tb.pick[i]].t {
		out = append(out, tb.items[tb.pick[i]])
	}
	return out
}

// djnz returns the counting loop of k turns (1..256) and its cost.
func djnzLoop(k int64, saveB bool) (text []string, t, w int64) {
	n := k
	if n == 256 {
		n = 0
	}
	text = []string{fmt.Sprintf("LD B, %d", n), "DJNZ $"}
	t, w = 7+13*k-5, 4
	if saveB {
		text = append([]string{"PUSH BC"}, append(text, "POP BC")...)
		t, w = t+21, w+2
	}
	return text, t, w
}

// Filler returns instructions that take exactly t T-states and change no
// register or flag live in c, or an error saying why there are none.
func Filler(t int64, c FillContext) ([]string, error) {
	if t == 0 {
		return nil, nil
	}
	if t < 4 {
		return nil, fmt.Errorf("%d T is shorter than any instruction (4 T)", t)
	}
	items, scf := fillItems(c)
	plain, _ := fillItems(FillContext{Live: c.Live | z80effects.F, KnownMask: c.KnownMask, KnownVal: c.KnownVal, ResumeT: c.ResumeT, ResumeCall: c.ResumeCall})
	saveB := !c.dead(z80effects.B)
	var out []string
	// Whole 256-turn loops while the rest exceeds the table.
	for {
		text, full, _ := djnzLoop(256, saveB)
		if t-full <= fillDP/2 {
			break
		}
		out = append(out, text...)
		t -= full
	}
	plainTab := newFillTable(t, plain)
	var scfTab *fillTable
	if scf {
		scfTab = newFillTable(t-4, items)
	}
	// solve returns the lightest straight filler for r and its weight.
	solve := func(r int64) (func() []string, int64) {
		w := plainTab.weight(r)
		var f func() []string
		if w != noFill {
			f = func() []string { return emitFill(plainTab.items_(r), false) }
		}
		if scfTab != nil {
			if ws := scfTab.weight(r - 4); ws != noFill && ws+1 < w {
				w = ws + 1
				f = func() []string { return emitFill(scfTab.items_(r-4), true) }
			}
		}
		if r == 0 {
			return func() []string { return nil }, 0
		}
		return f, w
	}
	build, bestW := solve(t)
	ok := bestW != noFill
	var bestLoop []string
	// A shorter loop plus a remainder, when lighter.
	for k := int64(1); k <= 256; k++ {
		text, lt, lw := djnzLoop(k, saveB)
		if lt > t {
			break
		}
		rest, rw := solve(t - lt)
		if rw != noFill && (!ok || lw+rw < bestW) {
			build, bestW, ok, bestLoop = rest, lw+rw, true, text
		}
	}
	var best []string
	if ok {
		best = append(append([]string{}, bestLoop...), build()...)
	}
	if !ok {
		return nil, fmt.Errorf("no safe filler of %d T here (%s)", t, describeContext(c))
	}
	return append(out, best...), nil
}

func emitFill(items []fillItem, scf bool) []string {
	var out []string
	if scf {
		out = append(out, "SCF")
	}
	for order := 1; order <= 6; order++ {
		for _, it := range items {
			if it.order == order {
				out = append(out, splitLines(it.text)...)
			}
		}
	}
	return out
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// describeContext names the live registers and known flags for messages.
func describeContext(c FillContext) string {
	names := []struct {
		r    z80effects.Registers
		name string
	}{{z80effects.A, "A"}, {z80effects.F, "F"}, {z80effects.B, "B"}, {z80effects.C, "C"}, {z80effects.D, "D"}, {z80effects.E, "E"}, {z80effects.H, "H"}, {z80effects.L, "L"}}
	live := ""
	for _, n := range names {
		if c.Live&n.r != 0 {
			if live != "" {
				live += ", "
			}
			live += n.name
		}
	}
	if live == "" {
		live = "none"
	}
	s := "live: " + live
	if c.KnownMask&(flagS|flagZ|flagPV|flagC) == 0 {
		s += "; no flag of known value"
	}
	return s
}
