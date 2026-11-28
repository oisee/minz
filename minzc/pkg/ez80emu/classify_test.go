package ez80emu

import "slices"

// Documented disagreement classes between this core and the tomm/ez80
// reference. Each class names the vectors it may cover (scope), the fields
// that may differ (allowed; nil = any field) and, where useful, a predicate
// that pins the difference down further. A vector that differs outside every
// class fails TestVectors. The IDs match DISAGREEMENTS.md.
type disClass struct {
	id      string
	scope   func(in *vecIn, trapped bool) bool
	allowed []string
	pred    func(in *vecIn, ours, ref *vecOut) bool
}

// instKey decodes a vector's instruction bytes into (suffix, page, opcode),
// so random and directed vectors are classified by the same rules.
func instKey(in *vecIn) (sfx int, page string, op int) {
	m := memBytes(in)
	a := pcAddr(in)
	at := func(i int) int {
		addr := (a + uint32(i)) & 0xFFFFFF
		if v, ok := m[addr]; ok {
			return int(v)
		}
		return int(fill(addr, in.MSeed))
	}
	i := 0
	for isSuffix(byte(at(i))) && i < 4 {
		sfx = at(i)
		i++
	}
	b := at(i)
	switch b {
	case 0xCB:
		return sfx, "cb", at(i + 1)
	case 0xED:
		return sfx, "ed", at(i + 1)
	case 0xDD, 0xFD:
		pg := "dd"
		if b == 0xFD {
			pg = "fd"
		}
		n := at(i + 1)
		if n == 0xCB {
			return sfx, pg + "cb", at(i + 3)
		}
		if n == 0xED {
			return sfx, "ed", at(i + 2)
		}
		return sfx, pg, n
	}
	return sfx, "main", b
}

// longData reports the data width (.L) of a vector's instruction.
func longData(in *vecIn) bool {
	sfx, _, _ := instKey(in)
	switch sfx {
	case 0x49, 0x5B:
		return true
	case 0x40, 0x52:
		return false
	}
	return in.ADL != 0
}

func pageOp(page string, ops ...int) func(*vecIn, bool) bool {
	return func(in *vecIn, trapped bool) bool {
		_, pg, op := instKey(in)
		return !trapped && pg == page && slices.Contains(ops, op)
	}
}

func scopeOr(fs ...func(*vecIn, bool) bool) func(*vecIn, bool) bool {
	return func(in *vecIn, t bool) bool {
		for _, f := range fs {
			if f(in, t) {
				return true
			}
		}
		return false
	}
}

func edOp(ops ...int) func(*vecIn, bool) bool { return pageOp("ed", ops...) }

// mainMatch matches unprefixed opcodes with op&mask == val.
func mainMatch(mask, val int) func(*vecIn, bool) bool {
	return func(in *vecIn, trapped bool) bool {
		_, pg, op := instKey(in)
		return !trapped && pg == "main" && op&mask == val
	}
}

func onlyFields(d []string, allowed ...string) bool {
	for _, f := range d {
		if !slices.Contains(allowed, f) {
			return false
		}
	}
	return true
}

var bitMem = []int{0x46, 0x4E, 0x56, 0x5E, 0x66, 0x6E, 0x76, 0x7E}

func resSetMem() []int {
	var o []int
	for x := 2; x < 4; x++ {
		for y := 0; y < 8; y++ {
			o = append(o, x<<6|y<<3|6)
		}
	}
	return o
}

var blockIOZ80 = []int{0xA2, 0xAA, 0xB2, 0xBA, 0xA3, 0xAB, 0xB3, 0xBB}

// ED opcodes the pinned reference decodes as build_log_unimplemented (prints
// "Unimplemented opcode", fetches no operand, changes nothing).
var refUnimplemented = []int{0x74, 0x76, 0xC7, 0xD7, 0x82, 0x8A, 0x92, 0x9A, 0x83, 0x8B, 0x93, 0x9B,
	0x84, 0x8C, 0x94, 0x9C, 0xA4, 0xAC, 0xB4, 0xBC, 0xC2, 0xCA}

// The pred functions receive the differing fields through the closure
// variable curDiff (set by classify).
var curDiff []string

func cyc(delta int64) func(*vecIn, *vecOut, *vecOut) bool {
	return func(_ *vecIn, ours, ref *vecOut) bool { return ref.Cycles == ours.Cycles+delta }
}

var classes = []disClass{
	{id: "D3-illegal-trap", scope: func(_ *vecIn, trapped bool) bool { return trapped }},
	{id: "D4-h-flag-24bit",
		scope: scopeOr(mainMatch(0xCF, 0x09), pageOp("dd", 0x09, 0x19, 0x29, 0x39), pageOp("fd", 0x09, 0x19, 0x29, 0x39),
			edOp(0x42, 0x4A, 0x52, 0x5A, 0x62, 0x6A, 0x72, 0x7A)),
		allowed: []string{"F"},
		pred:    func(in *vecIn, ours, ref *vecOut) bool { return longData(in) && (ours.F^ref.F)&0xD7 == fH }},
	{id: "D5-cyc-bit-mem", scope: scopeOr(pageOp("cb", bitMem...), pageOp("ddcb", bitMem...), pageOp("fdcb", bitMem...)),
		allowed: []string{"cycles"}, pred: cyc(+1)},
	{id: "D6-cyc-res-set-idx", scope: scopeOr(pageOp("ddcb", resSetMem()...), pageOp("fdcb", resSetMem()...)),
		allowed: []string{"cycles"}, pred: cyc(-1)},
	{id: "D7-jp-indirect", scope: scopeOr(mainMatch(0xFF, 0xE9), pageOp("dd", 0xE9), pageOp("fd", 0xE9)),
		allowed: []string{"ADL", "PC", "cycles"}, pred: func(_ *vecIn, ours, ref *vecOut) bool { return ref.Cycles <= ours.Cycles }},
	{id: "D8-ret-s-suffix",
		scope: func(in *vecIn, trapped bool) bool {
			sfx, pg, op := instKey(in)
			if trapped || (sfx != 0x40 && sfx != 0x52) {
				return false
			}
			return pg == "main" && (op == 0xC9 || op&0xC7 == 0xC0) || pg == "ed" && (op == 0x45 || op == 0x4D)
		},
		allowed: []string{"SPS", "SPL", "ADL", "PC", "cycles"}},
	{id: "D9-jp-suffix", scope: scopeOr(mainMatch(0xFF, 0xC3), mainMatch(0xC7, 0xC2)), allowed: []string{"ADL", "PC"},
		pred: func(in *vecIn, _, _ *vecOut) bool { s, _, _ := instKey(in); return s != 0 }},
	{id: "D10-cyc-rrd-rld", scope: edOp(0x67, 0x6F), allowed: []string{"cycles"}, pred: cyc(-1)},
	{id: "D11-ld-mb-z80-mode", scope: edOp(0x6D),
		allowed: []string{"MB"}, pred: func(in *vecIn, _, _ *vecOut) bool { return in.ADL == 0 }},
	{id: "D12-ref-unimplemented", scope: edOp(refUnimplemented...)},
	{id: "D13-mlt-sp-width", scope: edOp(0x7C), allowed: []string{"SPS", "SPL"}},
	{id: "D14-in0-flags", scope: edOp(0x00, 0x08, 0x10, 0x18, 0x20, 0x28, 0x38), allowed: []string{"F"}},
	{id: "D15-block-io-z80", scope: edOp(blockIOZ80...)},
	{id: "D16-cp-block-repeat", scope: edOp(0xB1, 0xB9), allowed: []string{"F", "BC", "HL", "PC", "cycles"}},
	{id: "D2-ld-a-r", scope: edOp(0x5F), allowed: []string{"A", "F"}},
	{id: "D17-cyc-jr-cc", scope: mainMatch(0xE7, 0x20), allowed: []string{"cycles"}, pred: cyc(+1)},
	{id: "D18-cyc-ret-cc", scope: mainMatch(0xC7, 0xC0), allowed: []string{"cycles"}, pred: cyc(-1)},
	{id: "D19-call-cc-sil-target", scope: mainMatch(0xC7, 0xC4), allowed: []string{"PC"},
		pred: func(in *vecIn, _, _ *vecOut) bool { s, _, _ := instKey(in); return in.ADL == 0 && s == 0x52 }},
	{id: "D20-call-undefined-suffix", scope: scopeOr(mainMatch(0xFF, 0xCD), mainMatch(0xC7, 0xC4)),
		allowed: []string{"SPS", "SPL", "ADL", "PC", "cycles", "writes"},
		pred: func(in *vecIn, _, _ *vecOut) bool {
			s, _, _ := instKey(in)
			return in.ADL == 1 && s == 0x52 || in.ADL == 0 && s == 0x49
		}},
	{id: "D21-rst", scope: mainMatch(0xC7, 0xC7), allowed: []string{"SPS", "SPL", "ADL", "PC", "cycles", "writes"},
		pred: func(in *vecIn, ours, ref *vecOut) bool {
			s, _, _ := instKey(in)
			switch {
			case s == 0 && in.MADL == 0, s != 0 && !(in.ADL == 1 && s == 0x40):
				return onlyFields(curDiff, "cycles") && ref.Cycles == ours.Cycles-2
			case s == 0: // MADL=1: we push the mode byte as well
				return onlyFields(curDiff, "SPL", "cycles", "writes")
			}
			return true // ADL=1 with .SIS: undefined in UM0077; the reference does nothing
		}},
	{id: "D22-cyc-call-cc-z80", scope: mainMatch(0xC7, 0xC4), allowed: []string{"cycles"},
		pred: func(in *vecIn, ours, ref *vecOut) bool {
			s, _, _ := instKey(in)
			return s == 0 && in.ADL == 0 && ref.Cycles == ours.Cycles-1
		}},
	{id: "D25-cyc-ret-l", scope: scopeOr(mainMatch(0xFF, 0xC9), mainMatch(0xC7, 0xC0)), allowed: []string{"cycles"},
		pred: func(in *vecIn, ours, ref *vecOut) bool {
			s, _, _ := instKey(in)
			return (s == 0x49 || s == 0x5B) && ref.Cycles == ours.Cycles+1
		}},
	{id: "D23-block-partial-cycles", scope: func(in *vecIn, trapped bool) bool {
		_, pg, op := instKey(in)
		rep, _ := blockRepeat(op)
		return !trapped && pg == "ed" && rep && in.Until == 0 && in.Steps > 1
	}, allowed: []string{"cycles"}},
	{id: "D24-index-wrap-z80", scope: func(in *vecIn, trapped bool) bool {
		_, pg, _ := instKey(in)
		if trapped || longData(in) || (pg != "dd" && pg != "fd" && pg != "ddcb" && pg != "fdcb") {
			return false
		}
		m := memBytes(in)
		a := pcAddr(in)
		d := int8(m[(a+2)&0xFFFFFF])
		if s, _, _ := instKey(in); s != 0 {
			d = int8(m[(a+3)&0xFFFFFF])
		}
		base := in.IX
		if pg == "fd" || pg == "fdcb" {
			base = in.IY
		}
		e := int(base&0xFFFF) + int(d)
		return e < 0 || e > 0xFFFF
	}},
}

func classify(in *vecIn, ours, ref *vecOut, trapped bool, d []string) string {
	curDiff = d
	for i := range classes {
		cl := &classes[i]
		if !cl.scope(in, trapped) {
			continue
		}
		if cl.allowed != nil {
			ok := true
			for _, f := range d {
				if !slices.Contains(cl.allowed, f) {
					ok = false
					break
				}
			}
			if !ok {
				continue
			}
		}
		if cl.pred != nil && !cl.pred(in, ours, ref) {
			continue
		}
		return cl.id
	}
	return ""
}
