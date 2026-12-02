package mir2

import (
	"os"
	"slices"
	"strings"
)

// adlSaveRules enables the rules below (MZ_W84_SAVES=0 turns them off).
var adlSaveRules = os.Getenv("MZ_W84_SAVES") != "0"

// Scratch saves on the final ADL text (W84).
//
// The emitter saves a register around a short sequence that needs it as
// scratch (PUSH rr ... POP rr) whenever the register may hold a live value.
// adlLocalRewrites already drops a save whose register is dead afterwards
// and renames a BC/DE scratch to the other pair when that one is free. The
// rules here handle saves whose register is live, by sequences that need no
// save at all. Each one is exact: every register, flag and memory byte the
// original leaves defined ends with the same value, except the bytes below
// SP the PUSH wrote, and the registers a rule names as dead, whose deadness
// the text liveness proves.
//
//   - adlSaveSumToDE: PUSH HL / LD HL,X / ADD HL,rr / EX DE,HL / POP HL
//     (DE = X + rr with HL kept) becomes EX DE,HL / LD HL,X / ADD HL,BC /
//     EX DE,HL for rr = BC; for rr = DE, with BC dead afterwards,
//     EX DE,HL / LD BC,X / ADD HL,BC / EX DE,HL (the sum is commutative, so
//     C and H are the same). X is an immediate, a direct address or an
//     index-relative operand that reads neither DE nor HL (nor BC when BC is
//     loaded), or LEA HL,IX+d / IY+d.
//   - adlSaveAccDirect: PUSH AF / LD A,s / m... / LD r,A / POP AF, where the
//     instructions m read and write neither A nor F nor what s reads, becomes
//     m... / LD r,s when that load exists (A and F are restored by the POP in
//     the original and untouched here).
//   - adlSaveNegToPair: the 16-bit negation of HL into DE or BC through HL,
//     PUSH HL / XOR A / SUB L / LD L,A / SBC A,A / SUB H / LD H,A / LD A,L /
//     LD x,H / LD y,A / POP HL, becomes XOR A / SUB L / LD y,A / SBC A,A /
//     SUB H / LD x,A / LD A,y: the same bytes reach x, y and A, the flags are
//     those of the same SUB H, and HL is never written.
//   - adlRedundantByteImm: LD pp,n / LD h,k (or l) where k is already that
//     byte of n: the byte load goes.

// adlSaveRewrites applies the rules until none fires; it runs after
// adlLocalRewrites, so a save whose register is dead afterwards is already
// gone, and before it once more (the EX DE,HL pairs the first rule leaves
// next to each other cancel there).
func adlSaveRewrites(nodes []*adlNode, ret uint64) ([]*adlNode, bool) {
	changed := false
	failed := map[*adlNode]bool{} // edits whose result broke an upper-byte requirement
	single := false
	for round := 0; round < 4096; round++ {
		r := adlBuildRegion(nodes, ret)
		if r.opaque {
			break
		}
		liveIn := r.liveness()
		liveOut := func(i int) uint64 { return r.liveOutFrom(i, liveIn) }
		// All non-overlapping edits at once first; if the result breaks an
		// "@adluse" requirement (a sequence may span one), one edit per
		// round, each checked on its own, so the edit that breaks one is
		// skipped rather than costing the others.
		if !single {
			if out, ok := adlSaveBatch(r, nodes, liveOut, failed); ok {
				if adlVerify(out, ret) {
					nodes, changed = out, true
					continue
				}
				single = true
			} else {
				break
			}
		}
		var out []*adlNode
		applied := false
		for i := range nodes {
			if failed[nodes[i]] {
				continue
			}
			ed, ok := adlSaveRewrite(r, nodes, i, liveOut, map[int]bool{})
			if !ok {
				continue
			}
			del := map[int]bool{}
			for _, k := range ed.del {
				del[k] = true
			}
			out = out[:0]
			bad := false
			for k, n := range nodes {
				if del[k] {
					continue
				}
				if c, ok := ed.repl[k]; ok {
					if n.label != "" {
						bad = true
						break
					}
					out = append(out, adlParse(strings.Join(c, "\n"))...)
					continue
				}
				out = append(out, n)
			}
			if bad || !adlVerify(out, ret) {
				failed[nodes[i]] = true
				continue
			}
			applied = true
			break
		}
		if !applied {
			break
		}
		nodes, changed = slices.Clone(out), true
	}
	return nodes, changed
}

// adlSaveBatch applies every non-overlapping edit of one round (an edit
// marked alone only by itself); ok is false when none applies.
func adlSaveBatch(r *adlRegion, nodes []*adlNode, liveOut func(int) uint64, failed map[*adlNode]bool) ([]*adlNode, bool) {
	del := map[int]bool{}
	repl := map[int][]string{}
	touched := map[int]bool{}
	for i := range nodes {
		if failed[nodes[i]] {
			continue
		}
		ed, ok := adlSaveRewrite(r, nodes, i, liveOut, touched)
		if !ok || ed.alone && (len(del) != 0 || len(repl) != 0) {
			continue
		}
		for _, k := range ed.del {
			del[k], touched[k] = true, true
		}
		for k, c := range ed.repl {
			repl[k], touched[k] = c, true
		}
		touched[i] = true
		if ed.alone {
			break
		}
	}
	if len(del) == 0 && len(repl) == 0 {
		return nil, false
	}
	var out []*adlNode
	for i, n := range nodes {
		if del[i] {
			continue
		}
		if c, ok := repl[i]; ok {
			if n.label != "" {
				return nil, false
			}
			out = append(out, adlParse(strings.Join(c, "\n"))...)
			continue
		}
		out = append(out, n)
	}
	return out, true
}

// adlSaveNext is the next instruction after i in straight-line code; an
// "@adluse" requirement may lie in between (each edit is verified).
func adlSaveNext(nodes []*adlNode, i int) int {
	for k := i + 1; k < len(nodes); k++ {
		if nodes[k].label != "" || nodes[k].dir || nodes[k].marker != "" && !(strings.HasPrefix(nodes[k].marker, "@adluse ") && nodes[k].insn == nil) {
			return -1
		}
		if nodes[k].insn != nil {
			return k
		}
	}
	return -1
}

// adlSaveEdit is one rule's edit: nodes to delete and nodes to replace.
type adlSaveEdit struct {
	del  []int
	repl map[int][]string
	// alone: the edit writes a register the original left alone (proven
	// dead by liveness), so another edit of the same round could break its
	// premise; it is applied by itself and ends the round.
	alone bool
}

// adlSaveRewrite tries the rules above at node i; touched nodes are not
// used. liveOut gives the registers live after a node.
func adlSaveRewrite(r *adlRegion, nodes []*adlNode, i int, liveOut func(int) uint64, touched map[int]bool) (adlSaveEdit, bool) {
	n := nodes[i]
	in := n.insn
	if in == nil || n.label != "" || touched[i] {
		return adlSaveEdit{}, false
	}
	seq := func(k int) []int {
		js := []int{i}
		for len(js) <= k {
			j := adlSaveNext(nodes, js[len(js)-1])
			if j <= 0 || touched[j] {
				return nil
			}
			js = append(js, j)
		}
		return js
	}
	is := func(j int, mn string, ops ...string) bool {
		x := nodes[j].insn
		if x == nil || x.mn != mn || len(x.ops) != len(ops) {
			return false
		}
		for k, o := range ops {
			if o != "*" && x.ops[k] != o {
				return false
			}
		}
		return true
	}
	switch {
	case is(i, "PUSH", "HL"):
		if e, ok := adlSaveSumToDE(r, nodes, seq(4), liveOut); ok {
			return e, true
		}
		if e, ok := adlSaveNegToPair(nodes, seq(10), is); ok {
			return e, true
		}
	case is(i, "PUSH", "AF"):
		if e, ok := adlSaveAccDirect(r, nodes, i, is); ok {
			return e, true
		}
	case is(i, "LD", "*", "*"):
		if e, ok := adlRedundantByteImm(nodes, seq(1)); ok {
			return e, true
		}
	}
	return adlSaveEdit{}, false
}

func adlSaveSumToDE(r *adlRegion, nodes []*adlNode, js []int, liveOut func(int) uint64) (adlSaveEdit, bool) {
	if js == nil {
		return adlSaveEdit{}, false
	}
	ld, add, ex, pop := nodes[js[1]].insn, nodes[js[2]].insn, nodes[js[3]].insn, nodes[js[4]].insn
	if !(add.mn == "ADD" && len(add.ops) == 2 && add.ops[0] == "HL" && (add.ops[1] == "BC" || add.ops[1] == "DE")) ||
		!(ex.mn == "EX" && len(ex.ops) == 2 && ex.ops[0] == "DE" && ex.ops[1] == "HL") ||
		!(pop.mn == "POP" && len(pop.ops) == 1 && pop.ops[0] == "HL") {
		return adlSaveEdit{}, false
	}
	if !(ld.mn == "LD" || ld.mn == "LEA") || len(ld.ops) != 2 || ld.ops[0] != "HL" {
		return adlSaveEdit{}, false
	}
	x := ld.ops[1]
	if ld.mn == "LEA" && !(strings.HasPrefix(x, "IX") || strings.HasPrefix(x, "IY")) {
		return adlSaveEdit{}, false
	}
	e := r.effs[js[1]]
	if e.ctl != actNormal || !e.stackOK || strings.Contains(x, "SP") {
		return adlSaveEdit{}, false
	}
	de, hl, bc := adlPairAll(apDE), adlPairAll(apHL), adlPairAll(apBC)
	if e.uses&(de|hl) != 0 || e.mayDef&^hl != 0 {
		return adlSaveEdit{}, false
	}
	if add.ops[1] == "BC" {
		return adlSaveEdit{del: []int{js[4]}, repl: map[int][]string{js[0]: {"    EX DE, HL"}}}, true
	}
	// rr = DE: the constant goes to BC, which must be dead afterwards and
	// not read by X.
	if e.uses&bc != 0 || liveOut(js[4])&bc != 0 {
		return adlSaveEdit{}, false
	}
	load := "    " + ld.mn + " BC, " + nodes[js[1]].rawOperand(1)
	return adlSaveEdit{alone: true, del: []int{js[4]}, repl: map[int][]string{
		js[0]: {"    EX DE, HL"},
		js[1]: {load},
		js[2]: {"    ADD HL, BC"},
	}}, true
}

func adlSaveNegToPair(nodes []*adlNode, js []int, is func(int, string, ...string) bool) (adlSaveEdit, bool) {
	if js == nil {
		return adlSaveEdit{}, false
	}
	if !(is(js[1], "XOR", "A") && is(js[2], "SUB", "L") && is(js[3], "LD", "L", "A") && is(js[4], "SBC", "A", "A") &&
		is(js[5], "SUB", "H") && is(js[6], "LD", "H", "A") && is(js[7], "LD", "A", "L") && is(js[10], "POP", "HL")) {
		return adlSaveEdit{}, false
	}
	var x, y string
	switch {
	case is(js[8], "LD", "D", "H") && is(js[9], "LD", "E", "A"):
		x, y = "D", "E"
	case is(js[8], "LD", "B", "H") && is(js[9], "LD", "C", "A"):
		x, y = "B", "C"
	default:
		return adlSaveEdit{}, false
	}
	return adlSaveEdit{
		del: []int{js[0], js[7], js[8], js[9], js[10]},
		repl: map[int][]string{
			js[3]: {"    LD " + y + ", A"},
			js[6]: {"    LD " + x + ", A", "    LD A, " + y},
		},
	}, true
}

// adlLoad8OK reports whether LD d,s exists (d an 8-bit register, s an 8-bit
// register, an immediate, (HL) or an index-relative operand).
func adlLoad8OK(d, s string) bool {
	if _, ok := adlReg8[d]; !ok {
		return false
	}
	idx := func(o string) bool { return strings.HasPrefix(o, "IX") || strings.HasPrefix(o, "IY") }
	if _, ok := adlIsInt(s); ok {
		return true
	}
	if _, ok := adlReg8[s]; ok {
		hl := func(o string) bool { return o == "H" || o == "L" }
		switch {
		case idx(d) && hl(s), idx(s) && hl(d):
			return false
		case idx(d) && idx(s) && d[:2] != s[:2]:
			return false
		}
		return true
	}
	if s == "(HL)" || strings.HasPrefix(s, "(IX") || strings.HasPrefix(s, "(IY") {
		return !idx(d)
	}
	return false
}

func adlSaveAccDirect(r *adlRegion, nodes []*adlNode, i int, is func(int, string, ...string) bool) (adlSaveEdit, bool) {
	j1 := adlSaveNext(nodes, i)
	if j1 <= 0 || !is(j1, "LD", "A", "*") {
		return adlSaveEdit{}, false
	}
	s := nodes[j1].insn.ops[1]
	src := r.effs[j1].uses
	mem := strings.HasPrefix(s, "(")
	var mid []int
	k := j1
	for len(mid) <= 4 {
		k = adlSaveNext(nodes, k)
		if k <= 0 {
			return adlSaveEdit{}, false
		}
		x := nodes[k].insn
		if x.mn == "LD" && len(x.ops) == 2 && x.ops[1] == "A" && x.ops[0] != "A" {
			break
		}
		e := r.effs[k]
		if mem || e.ctl != actNormal || !e.stackOK || (e.uses|e.mayDef)&(arA|arFC|arFO) != 0 || e.mayDef&src != 0 ||
			x.mn == "PUSH" || x.mn == "POP" || x.mn == "CALL" || x.mn == "EX" || x.mn == "EXX" || strings.Contains(strings.Join(x.ops, ","), "SP") {
			return adlSaveEdit{}, false
		}
		if _, m := adlMemUses(x.ops0()); m {
			return adlSaveEdit{}, false // a memory write: keep the order of memory accesses as it is
		}
		mid = append(mid, k)
	}
	st := k
	if x := nodes[st].insn; !(x.mn == "LD" && len(x.ops) == 2 && x.ops[1] == "A" && x.ops[0] != "A") {
		return adlSaveEdit{}, false
	}
	pop := adlSaveNext(nodes, st)
	if pop <= 0 || !is(pop, "POP", "AF") {
		return adlSaveEdit{}, false
	}
	d := nodes[st].insn.ops[0]
	if !adlLoad8OK(d, s) {
		return adlSaveEdit{}, false
	}
	if d == s {
		// LD r,r changes nothing, and LD B,B / C,C / D,D / E,E encode the
		// eZ80 memory-mode suffixes: no instruction at all.
		return adlSaveEdit{del: []int{i, j1, st, pop}}, true
	}
	return adlSaveEdit{
		del:  []int{i, j1, pop},
		repl: map[int][]string{st: {"    LD " + d + ", " + nodes[j1].rawOperand(1)}},
	}, true
}

// ops0 returns the first operand or "".
func (in *adlInsn) ops0() string {
	if len(in.ops) == 0 {
		return ""
	}
	return in.ops[0]
}

func adlRedundantByteImm(nodes []*adlNode, js []int) (adlSaveEdit, bool) {
	if js == nil {
		return adlSaveEdit{}, false
	}
	a, b := nodes[js[0]].insn, nodes[js[1]].insn
	if a.mn != "LD" || len(a.ops) != 2 || b.mn != "LD" || len(b.ops) != 2 {
		return adlSaveEdit{}, false
	}
	p, ok := map[string][2]string{"BC": {"B", "C"}, "DE": {"D", "E"}, "HL": {"H", "L"}}[a.ops[0]]
	if !ok {
		return adlSaveEdit{}, false
	}
	n, ok1 := adlIsInt(a.ops[1])
	k, ok2 := adlIsInt(b.ops[1])
	if !ok1 || !ok2 {
		return adlSaveEdit{}, false
	}
	switch b.ops[0] {
	case p[0]:
		ok = (n>>8)&0xFF == k&0xFF && k >= -128 && k <= 255
	case p[1]:
		ok = n&0xFF == k&0xFF && k >= -128 && k <= 255
	default:
		ok = false
	}
	if !ok {
		return adlSaveEdit{}, false
	}
	return adlSaveEdit{del: []int{js[1]}}, true
}
