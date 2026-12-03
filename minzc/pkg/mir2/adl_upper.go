package mir2

// ADL upper-byte analysis on emitted text (ADR 0054 §3, "upper-byte facts").
//
// In eZ80 ADL mode a pair holding a value of 16 bits or less has unspecified
// bits 16-23. The emitter is conservative: it widens every narrow offset that
// joins a 24-bit address (emitADLExtendPair). This file proves, on the final
// text of each function, where such a widening is redundant because the
// pair's upper byte is already known, and removes it.
//
// The analysis runs on the instructions actually emitted, after every other
// text pass, so its facts follow from instruction semantics and need no
// knowledge of vreg types or of the allocator:
//
//   - a forward dataflow fact per pair (BC DE HL IX IY and the alternate
//     set): bits 16-23 are ZERO, and/or are the SIGN extension of bit 15, or
//     neither (unknown, which includes a significant 24-bit value). Pushed
//     slots carry their facts on a modelled stack, so PUSH rr / POP rr' moves
//     the fact. Sources: LD rr,nn with a constant nn (the assembler emits the
//     24-bit immediate: 0..65535 gives a zero upper byte, -32768..32767 a sign
//     extension), OR A / SBC HL,HL, MLT, a widening itself. Kills: any write of
//     the pair as a whole (loads, POP of an unknown slot, 24-bit arithmetic,
//     .S arithmetic, whose bits 16-23 UM0077 calls undefined), calls (no
//     convention about upper bytes across calls), and anything not modelled;
//   - a backward liveness of every 8-bit register, the two flag groups and
//     each pair's upper byte, used to place a widening outside a loop only
//     where the old upper byte is dead.
//
// Every rewrite is checked by recomputing the facts: a widening is removed
// only if every removed widening's fact still holds afterwards.

import (
	"fmt"
	"strconv"
	"strings"
)

// Resources tracked by the liveness analysis.
const (
	arA uint64 = 1 << iota
	arFC
	arFO
	arB
	arC
	arD
	arE
	arH
	arL
	arIXH
	arIXL
	arIYH
	arIYL
	arUB
	arUD
	arUH
	arUX
	arUY
	arA2
	arFC2
	arFO2
	arB2
	arC2
	arD2
	arE2
	arH2
	arL2
	arUB2
	arUD2
	arUH2
	arAll = (arUH2 << 1) - 1
)

// Pair indices for facts.
const (
	apBC = iota
	apDE
	apHL
	apIX
	apIY
	apBC2
	apDE2
	apHL2
	apCount
)

// Fact bits.
const (
	afZero uint8 = 1 << iota // bits 16-23 are zero
	afSign                   // bits 16-23 equal bit 15 (sign extension)
)

var adlPairIndex = map[string]int{"BC": apBC, "DE": apDE, "HL": apHL, "IX": apIX, "IY": apIY}

// adlPairRes returns hi, lo, upper resources of a pair.
func adlPairRes(p int) (hi, lo, up uint64) {
	switch p {
	case apBC:
		return arB, arC, arUB
	case apDE:
		return arD, arE, arUD
	case apHL:
		return arH, arL, arUH
	case apIX:
		return arIXH, arIXL, arUX
	case apIY:
		return arIYH, arIYL, arUY
	case apBC2:
		return arB2, arC2, arUB2
	case apDE2:
		return arD2, arE2, arUD2
	case apHL2:
		return arH2, arL2, arUH2
	}
	return 0, 0, 0
}

func adlPairAll(p int) uint64 { h, l, u := adlPairRes(p); return h | l | u }

var adlReg8 = map[string]uint64{"A": arA, "B": arB, "C": arC, "D": arD, "E": arE, "H": arH, "L": arL,
	"IXH": arIXH, "IXL": arIXL, "IYH": arIYH, "IYL": arIYL}

func adlReg16Res(r string) (uint64, bool) {
	switch r {
	case "AF":
		return arA | arFC | arFO, true
	case "SP":
		return 0, true
	}
	if p, ok := adlPairIndex[r]; ok {
		return adlPairAll(p), true
	}
	return 0, false
}

// adlMemUses returns the registers an indirect operand reads to form its
// address; ok is false for a non-memory operand.
func adlMemUses(op string) (uint64, bool) {
	if !strings.HasPrefix(op, "(") || !strings.HasSuffix(op, ")") {
		return 0, false
	}
	in := strings.TrimSpace(op[1 : len(op)-1])
	switch {
	case in == "HL":
		return adlPairAll(apHL), true
	case in == "DE":
		return adlPairAll(apDE), true
	case in == "BC":
		return adlPairAll(apBC), true
	case in == "C":
		return arB | arC, true
	case in == "SP":
		return 0, true
	case strings.HasPrefix(in, "IX") && (len(in) == 2 || in[2] == '+' || in[2] == '-' || in[2] == ' '):
		return adlPairAll(apIX), true
	case strings.HasPrefix(in, "IY") && (len(in) == 2 || in[2] == '+' || in[2] == '-' || in[2] == ' '):
		return adlPairAll(apIY), true
	}
	return 0, true // absolute address
}

// adlInsn is one parsed instruction.
type adlInsn struct {
	mn  string   // mnemonic, upper case, with suffix ("ADD.S")
	ops []string // operands, upper case, trimmed
	nw  bool     // "; @adlnw": a 24-bit INC rr proven not to carry out of bit 15
	pad bool     // "; @adlpad": LD (nn),rr into a 16-bit cell whose third byte is padding
	// callUses: for a CALL of a module function with a known header, the
	// registers the callee reads (its parameters); valid when callKnown.
	callUses  uint64
	callDefs  uint64 // what the callee may write (its clobber list); arAll when not known
	callKnown bool
}

// adlNode is one text line.
type adlNode struct {
	raw    string
	label  string // defined label (scoped key), "" if none
	global bool   // label is a global label (region boundary)
	insn   *adlInsn
	dir    bool   // data/assembler directive: control does not flow through
	marker string // "@adlx PAIR k", "@adlx-end", "@adluse PAIR k"
}

// adlEffect is the semantic summary of an instruction.
type adlEffect struct {
	uses    uint64 // registers possibly read
	mustDef uint64 // registers certainly written (kills liveness)
	mayDef  uint64 // registers possibly written (kills facts)
	// condUses (a subset of uses) are read only to compute the outputs in
	// condOn: liveness needs them only when one of those is live after.
	// The upper byte of a pair operand of 24-bit INC/DEC/ADD/ADC/SBC feeds
	// only the result's upper byte and the flags computed from bit 23 or
	// all 24 bits (W83).
	condUses, condOn uint64
	ctl              int    // control kind
	target           string // jump target operand
	stackOK          bool   // keeps the modelled stack valid (SP moved only by PUSH/POP/CALL/RET)
}

const (
	actNormal   = iota
	actJump     // unconditional jump to target
	actCondJump // conditional jump to target, else fall through
	actExit     // leaves the region (RET, JP (HL), JP to a global)
	actCondExit // conditional return / conditional exit
	actHalt
)

func adlCondUses(cc string) (uint64, bool) {
	switch cc {
	case "Z", "NZ", "PE", "PO", "P", "M":
		return arFO, true
	case "C", "NC":
		return arFC, true
	}
	return 0, false
}

func adlIsInt(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	neg := false
	if strings.HasPrefix(s, "-") {
		neg = true
		s = strings.TrimSpace(s[1:])
	}
	var v int64
	var err error
	switch {
	case strings.HasPrefix(s, "0X"):
		v, err = strconv.ParseInt(s[2:], 16, 64)
	case strings.HasPrefix(s, "$") && len(s) > 1:
		v, err = strconv.ParseInt(s[1:], 16, 64)
	case strings.HasSuffix(s, "H") && len(s) > 1 && s[0] >= '0' && s[0] <= '9':
		v, err = strconv.ParseInt(s[:len(s)-1], 16, 64)
	default:
		v, err = strconv.ParseInt(s, 10, 64)
	}
	if err != nil {
		return 0, false
	}
	if neg {
		v = -v
	}
	return v, true
}

// adlEffectOf returns the effect of an instruction; unknown instructions
// read and may write everything and invalidate the modelled stack.
func adlEffectOf(in *adlInsn) adlEffect {
	unknown := adlEffect{uses: arAll, mayDef: arAll}
	e := adlEffect{stackOK: true}
	ops := in.ops
	reg8 := func(s string) (uint64, bool) { r, ok := adlReg8[s]; return r, ok }
	// src returns the registers read by a source operand.
	src := func(s string) (uint64, bool) {
		if r, ok := reg8(s); ok {
			return r, true
		}
		if m, ok := adlMemUses(s); ok {
			return m, true
		}
		if _, ok := adlReg16Res(s); ok {
			return 0, false // pair as an 8-bit source: not an instruction we model
		}
		return 0, true // immediate
	}
	mn := in.mn
	switch mn {
	case "NOP", "DI", "EI":
		return e
	case "HALT":
		e.ctl = actHalt
		return e
	case "LD":
		if len(ops) != 2 {
			return unknown
		}
		d, s := ops[0], ops[1]
		if d == "A" && (s == "I" || s == "R") {
			e.mustDef, e.mayDef = arA|arFO, arA|arFO
			return e
		}
		if r, ok := reg8(d); ok {
			u, ok := src(s)
			if !ok {
				return unknown
			}
			e.uses, e.mustDef, e.mayDef = u, r, r
			return e
		}
		if d == "I" || d == "R" {
			if s != "A" {
				return unknown
			}
			e.uses = arA
			return e
		}
		if d == "A" && (s == "I" || s == "R") {
			e.mustDef, e.mayDef = arA|arFO, arA|arFO
			return e
		}
		if m, ok := adlMemUses(d); ok {
			if r, ok := reg8(s); ok {
				e.uses = m | r
				return e
			}
			if r, ok := adlReg16Res(s); ok && s != "AF" {
				if s == "SP" {
					return unknown
				}
				e.uses = m | r // a pair store writes all three bytes
				if p, ok := adlPairIndex[s]; ok && in.pad {
					// The third byte lands in a padding byte nothing reads
					// as data: only bits 0-15 of the pair are used.
					h, l, _ := adlPairRes(p)
					e.uses = m | h | l
				}
				return e
			}
			if _, isMem := adlMemUses(s); isMem {
				return unknown
			}
			e.uses = m // immediate store
			return e
		}
		if d == "SP" {
			u, ok := adlReg16Res(s)
			if !ok {
				if _, isMem := adlMemUses(s); isMem {
					return adlEffect{uses: arAll, mayDef: 0}
				}
				u = 0
			}
			e.uses = u
			e.stackOK = false
			return e
		}
		if r, ok := adlReg16Res(d); ok && d != "AF" {
			if m, ok := adlMemUses(s); ok {
				e.uses, e.mustDef, e.mayDef = m, r, r
				return e
			}
			if _, isPair := adlReg16Res(s); isPair {
				return unknown // fake LD rr,rr' (refused by the eZ80 assembler)
			}
			if _, isReg := reg8(s); isReg {
				return unknown
			}
			e.mustDef, e.mayDef = r, r
			return e
		}
		return unknown
	case "PUSH":
		if len(ops) != 1 {
			return unknown
		}
		r, ok := adlReg16Res(ops[0])
		if !ok || ops[0] == "SP" {
			return unknown
		}
		e.uses = r
		return e
	case "POP":
		if len(ops) != 1 {
			return unknown
		}
		r, ok := adlReg16Res(ops[0])
		if !ok || ops[0] == "SP" {
			return unknown
		}
		e.mustDef, e.mayDef = r, r
		return e
	case "EX":
		if len(ops) != 2 {
			return unknown
		}
		switch ops[0] + "," + ops[1] {
		case "DE,HL", "AF,AF'":
			return e // handled as a permutation by the callers
		case "(SP),HL", "(SP),IX", "(SP),IY":
			r, _ := adlReg16Res(ops[1])
			e.uses, e.mustDef, e.mayDef = r, r, r
			return e
		}
		return unknown
	case "EXX":
		return e
	case "ADD", "ADC", "SBC", "SUB", "AND", "OR", "XOR", "CP",
		"ADD.S", "ADC.S", "SBC.S":
		short := strings.HasSuffix(mn, ".S")
		base := strings.TrimSuffix(mn, ".S")
		if len(ops) == 2 && ops[0] != "A" {
			p, ok := adlPairIndex[ops[0]]
			if !ok || (base != "ADD" && p != apHL) {
				return unknown
			}
			if base != "ADD" && base != "ADC" && base != "SBC" {
				return unknown
			}
			dh, dl, du := adlPairRes(p)
			var sh, sl, su uint64
			if ops[1] == "SP" {
				if short {
					return unknown
				}
			} else if q, ok := adlPairIndex[ops[1]]; ok {
				sh, sl, su = adlPairRes(q)
			} else {
				return unknown
			}
			if short {
				e.uses = dh | dl | sh | sl
				e.mustDef = dh | dl | arFC
				e.mayDef = dh | dl | du | arFC
			} else {
				e.uses = dh | dl | du | sh | sl | su
				e.mustDef = dh | dl | du | arFC
				e.mayDef = e.mustDef
				// Bits 0-15 of a 24-bit sum and the carry into bit 16 do
				// not depend on bits 16-23: those feed the result's upper
				// byte and the carry (ADD), and S/Z/V too (ADC, SBC).
				e.condUses, e.condOn = du|su, du|arFC
				if base != "ADD" {
					e.condOn |= arFO
				}
			}
			if base != "ADD" {
				e.uses |= arFC
				e.mustDef |= arFO
				e.mayDef |= arFO
			}
			if base == "SBC" && ops[1] == ops[0] && p == apHL {
				e.uses = arFC // SBC HL,HL: 0 or -1 from the carry alone
				e.condUses, e.condOn = 0, 0
			}
			return e
		}
		if short {
			return unknown
		}
		s := ""
		switch len(ops) {
		case 1:
			s = ops[0]
		case 2:
			s = ops[1]
		default:
			return unknown
		}
		u, ok := src(s)
		if !ok {
			return unknown
		}
		e.uses = arA | u
		if (mn == "XOR" || mn == "SUB") && s == "A" {
			e.uses = 0
		}
		if mn == "ADC" || mn == "SBC" {
			e.uses |= arFC
		}
		e.mustDef = arFC | arFO
		if mn != "CP" {
			e.mustDef |= arA
		}
		e.mayDef = e.mustDef
		return e
	case "INC", "DEC":
		if len(ops) != 1 {
			return unknown
		}
		o := ops[0]
		if r, ok := reg8(o); ok {
			e.uses, e.mustDef, e.mayDef = r, r|arFO, r|arFO
			return e
		}
		if m, ok := adlMemUses(o); ok && o != "(SP)" && o != "(C)" {
			e.uses = m
			e.mustDef, e.mayDef = arFO, arFO
			return e
		}
		if o == "SP" {
			e.stackOK = false
			return e
		}
		if p, ok := adlPairIndex[o]; ok {
			r := adlPairAll(p)
			e.uses, e.mustDef, e.mayDef = r, r, r
			// INC/DEC rr leave the flags; bits 0-15 do not depend on bits
			// 16-23 (a carry only moves upward).
			_, _, u := adlPairRes(p)
			e.condUses, e.condOn = u, u
			return e
		}
		return unknown
	case "NEG":
		e.uses, e.mustDef, e.mayDef = arA, arA|arFC|arFO, arA|arFC|arFO
		return e
	case "CPL":
		e.uses, e.mustDef, e.mayDef = arA, arA, arA|arFO
		return e
	case "SCF":
		e.mustDef, e.mayDef = arFC, arFC|arFO
		return e
	case "CCF":
		e.uses, e.mustDef, e.mayDef = arFC, arFC, arFC|arFO
		return e
	case "RLCA", "RRCA", "RLA", "RRA":
		e.uses, e.mustDef, e.mayDef = arA, arA|arFC, arA|arFC|arFO
		if mn == "RLA" || mn == "RRA" {
			e.uses |= arFC
		}
		return e
	case "RLC", "RRC", "RL", "RR", "SLA", "SRA", "SRL", "SLL":
		if len(ops) != 1 {
			return unknown
		}
		var r, u uint64
		if x, ok := reg8(ops[0]); ok && x != arIXH && x != arIXL && x != arIYH && x != arIYL {
			r, u = x, x
		} else if m, ok := adlMemUses(ops[0]); ok && ops[0] != "(C)" && ops[0] != "(SP)" {
			u = m
		} else {
			return unknown
		}
		e.uses, e.mustDef, e.mayDef = u, r|arFC|arFO, r|arFC|arFO
		if mn == "RL" || mn == "RR" {
			e.uses |= arFC
		}
		return e
	case "BIT", "SET", "RES":
		if len(ops) != 2 {
			return unknown
		}
		var r, u uint64
		if x, ok := reg8(ops[1]); ok && x != arIXH && x != arIXL && x != arIYH && x != arIYL {
			r, u = x, x
		} else if m, ok := adlMemUses(ops[1]); ok && ops[1] != "(C)" && ops[1] != "(SP)" {
			u = m
		} else {
			return unknown
		}
		e.uses = u
		if mn == "BIT" {
			e.mustDef, e.mayDef = arFO, arFO
		} else {
			e.mustDef, e.mayDef = r, r
		}
		return e
	case "JP", "JR", "JRS", "DJNZ":
		e.ctl = actJump
		switch len(ops) {
		case 1:
			e.target = ops[0]
		case 2:
			u, ok := adlCondUses(ops[0])
			if !ok || mn == "DJNZ" {
				return unknown
			}
			e.uses = u
			e.ctl = actCondJump
			e.target = ops[1]
		default:
			return unknown
		}
		if mn == "DJNZ" {
			e.uses, e.mustDef, e.mayDef = arB, arB, arB
			e.ctl = actCondJump
		}
		if mn == "JP" && (e.target == "(HL)" || e.target == "(IX)" || e.target == "(IY)") {
			if e.ctl != actJump {
				return unknown
			}
			e.uses = arAll
			e.ctl = actExit
			e.target = ""
		}
		return e
	case "CALL", "RST", "RST.LIL", "CALL.IL":
		e.uses, e.mayDef = arAll, arAll
		if in.callKnown {
			e.uses = in.callUses
			if len(ops) == 2 {
				u, ok := adlCondUses(ops[0])
				if !ok {
					return unknown
				}
				e.uses |= u
			}
		}
		return e
	case "RET", "RETI", "RETN":
		e.uses = arAll
		e.ctl = actExit
		if len(ops) == 1 {
			e.ctl = actCondExit
		} else if len(ops) > 1 {
			return unknown
		}
		return e
	case "OUT", "OUT0":
		if len(ops) != 2 {
			return unknown
		}
		u, ok := src(ops[1])
		if !ok {
			return unknown
		}
		m, _ := adlMemUses(ops[0])
		e.uses = u | m
		return e
	case "IN", "IN0":
		if len(ops) != 2 {
			return unknown
		}
		r, ok := reg8(ops[0])
		if !ok {
			return unknown
		}
		m, _ := adlMemUses(ops[1])
		e.uses, e.mustDef, e.mayDef = m, r, r|arFO
		if mn == "IN0" || ops[1] == "(C)" {
			e.mustDef |= arFO
		}
		return e
	case "LDI", "LDD", "LDIR", "LDDR":
		r := adlPairAll(apHL) | adlPairAll(apDE) | adlPairAll(apBC)
		e.uses, e.mustDef, e.mayDef = r, r, r|arFO
		return e
	case "CPI", "CPD", "CPIR", "CPDR":
		r := adlPairAll(apHL) | adlPairAll(apBC)
		e.uses, e.mustDef, e.mayDef = r|arA, r, r|arFO
		return e
	case "MLT":
		if len(ops) != 1 {
			return unknown
		}
		p, ok := adlPairIndex[ops[0]]
		if !ok || p > apHL {
			return unknown
		}
		h, l, u := adlPairRes(p)
		e.uses, e.mustDef, e.mayDef = h|l, h|l|u, h|l|u
		return e
	case "LEA":
		if len(ops) != 2 {
			return unknown
		}
		p, ok := adlPairIndex[ops[0]]
		if !ok {
			return unknown
		}
		var s uint64
		switch {
		case strings.HasPrefix(ops[1], "IX"):
			s = adlPairAll(apIX)
		case strings.HasPrefix(ops[1], "IY"):
			s = adlPairAll(apIY)
		default:
			return unknown
		}
		e.uses, e.mustDef, e.mayDef = s, adlPairAll(p), adlPairAll(p)
		return e
	case "TST":
		var s string
		switch len(ops) {
		case 1:
			s = ops[0]
		case 2:
			s = ops[1]
		default:
			return unknown
		}
		u, ok := src(s)
		if !ok {
			return unknown
		}
		e.uses, e.mayDef = arA|u, arFC|arFO
		return e
	}
	return unknown
}

// adlSplitOperands splits an operand list on top-level commas.
func adlSplitOperands(s string) []string {
	var out []string
	depth, start := 0, 0
	inQ := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQ != 0:
			if c == inQ {
				inQ = 0
			}
		case c == '\'' || c == '"':
			// AF' is an operand, not a quote
			if c == '\'' && i > 0 && (s[i-1] == 'F' || s[i-1] == 'f') {
				continue
			}
			inQ = c
		case c == '(':
			depth++
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			out = append(out, strings.TrimSpace(s[start:i]))
			start = i + 1
		}
	}
	if t := strings.TrimSpace(s[start:]); t != "" || len(out) > 0 {
		out = append(out, t)
	}
	return out
}

// adlStripComment returns code and comment of a line (quote aware).
func adlStripComment(s string) (string, string) {
	inQ := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case inQ != 0:
			if c == inQ {
				inQ = 0
			}
		case c == '\'':
			if i > 0 && (s[i-1] == 'F' || s[i-1] == 'f') {
				continue
			}
			inQ = c
		case c == '"':
			inQ = c
		case c == ';':
			return s[:i], s[i+1:]
		}
	}
	return s, ""
}

var adlDirectives = map[string]bool{"DB": true, "DW": true, "DL": true, "DS": true, "DEFB": true, "DEFW": true,
	"DEFS": true, "DEFM": true, "ALIGN": true, "ORG": true, ".ASSUME": true, "INCBIN": true, "END": true,
	"MACRO": true, "ENDM": true, "DZ": true, "DEFL": true, "BLKB": true, ".DB": true, ".DW": true, ".DL": true}

// adlParse turns text into nodes. scope is updated for dot labels.
func adlParse(text string) []*adlNode {
	lines := strings.Split(text, "\n")
	nodes := make([]*adlNode, len(lines))
	scope := ""
	for i, raw := range lines {
		n := &adlNode{raw: raw}
		nodes[i] = n
		code, comment := adlStripComment(raw)
		if c := strings.TrimSpace(comment); strings.HasPrefix(c, "@adl") {
			n.marker = c
		}
		code = strings.TrimRight(code, " \t\r")
		if strings.TrimSpace(code) == "" {
			continue
		}
		t := strings.TrimSpace(code)
		// label: "name:" at the start, possibly followed by an instruction
		if j := strings.Index(t, ":"); j > 0 && !strings.ContainsAny(t[:j], " \t,()'\"") {
			name := t[:j]
			if strings.HasPrefix(name, ".") {
				n.label = scope + name
			} else {
				scope = name
				n.label = name
				n.global = true
			}
			t = strings.TrimSpace(t[j+1:])
			if t == "" {
				continue
			}
		}
		f := strings.Fields(t)
		mn := strings.ToUpper(f[0])
		if len(f) > 1 && strings.ToUpper(f[1]) == "EQU" {
			n.dir = true
			continue
		}
		if adlDirectives[mn] {
			n.dir = true
			continue
		}
		rest := strings.TrimSpace(t[len(f[0]):])
		var ops []string
		if rest != "" {
			for _, o := range adlSplitOperands(rest) {
				o = strings.ToUpper(strings.TrimSpace(o))
				if strings.HasPrefix(o, ".") {
					o = strings.ToUpper(scope) + o // scoped label reference
				}
				ops = append(ops, o)
			}
		}
		n.insn = &adlInsn{mn: mn, ops: ops, nw: strings.Contains(comment, "@adlnw"), pad: strings.Contains(comment, "@adlpad")}
	}
	return nodes
}

// adlRegion is a range of nodes [lo, hi) between global labels.
type adlRegion struct {
	nodes  []*adlNode
	succ   [][]int
	labels map[string]int
	opaque bool
	effs   []adlEffect
	entry  map[int]bool // address-taken labels: entries with unknown state
	ret    uint64       // what a RET reads (adlReturnUses)
	scope  string
	// set by liveness: adjacent PUSH X / POP Y copies (PUSH index -> POP
	// index) and the live-out of each such POP
	copyPop map[int]int
	popOut  []uint64
}

func adlBuildRegion(nodes []*adlNode, ret uint64) *adlRegion {
	r := &adlRegion{nodes: nodes, labels: map[string]int{}, ret: ret}
	for i, n := range nodes {
		if n.global && r.scope == "" {
			r.scope = n.label
		}
		if n.label != "" {
			r.labels[strings.ToUpper(n.label)] = i
		}
	}
	r.effs = make([]adlEffect, len(nodes))
	r.succ = make([][]int, len(nodes))
	for i, n := range nodes {
		next := []int{}
		if i+1 < len(nodes) {
			next = append(next, i+1)
		}
		if n.dir {
			r.succ[i] = nil
			continue
		}
		if n.insn == nil {
			r.succ[i] = next
			continue
		}
		e := adlEffectOf(n.insn)
		if e.ctl == actExit || e.ctl == actCondExit {
			if m := n.insn.mn; m == "RET" {
				e.uses = r.ret
				if e.ctl == actCondExit {
					u, _ := adlCondUses(n.insn.ops[0])
					e.uses |= u
				}
			}
		}
		r.effs[i] = e
		switch e.ctl {
		case actNormal, actHalt:
			r.succ[i] = next
		case actExit:
			r.succ[i] = nil
		case actCondExit:
			r.succ[i] = next
		case actJump, actCondJump:
			var s []int
			if e.ctl == actCondJump {
				s = append(s, next...)
			}
			if t, ok := r.labels[e.target]; ok {
				s = append(s, t)
			} else if strings.Contains(e.target, ".") || !adlIsGlobalLabelRef(e.target) {
				r.opaque = true // relative or computed target
			} else {
				// jump to another region: an exit that reads everything
				r.effs[i].uses = arAll
				if e.ctl == actJump {
					r.effs[i].ctl = actExit
				}
			}
			r.succ[i] = s
		}
	}
	// A label referenced other than as a jump target (an address taken
	// into a table or a register) is an entry with unknown state.
	r.entry = map[int]bool{}
	for i, n := range nodes {
		if n.dir {
			code, _ := adlStripComment(n.raw)
			for _, w := range strings.FieldsFunc(code, func(c rune) bool {
				return !(c == '_' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z')
			}) {
				k := strings.ToUpper(w)
				if strings.HasPrefix(w, ".") {
					k = strings.ToUpper(r.scope) + k
				}
				if t, ok := r.labels[k]; ok {
					r.entry[t] = true
				}
			}
			continue
		}
		if n.insn == nil || r.effs[i].ctl == actJump || r.effs[i].ctl == actCondJump {
			continue
		}
		for _, o := range n.insn.ops {
			for k, t := range r.labels {
				if strings.Contains(o, k) {
					r.entry[t] = true
				}
			}
		}
	}
	return r
}

func adlIsGlobalLabelRef(s string) bool {
	if s == "" || strings.ContainsAny(s, "$+-*()") {
		return false
	}
	c := s[0]
	return c == '_' || (c >= 'A' && c <= 'Z')
}

// adlFState is the forward state at a point.
type adlFState struct {
	ok    bool // reached
	facts [apCount]uint8
	stack []uint8 // facts of pushed slots, top last
	stOK  bool
	cf    int8 // carry: -1 unknown, 0 clear, 1 set
}

func (s adlFState) clone() adlFState {
	c := s
	c.stack = append([]uint8(nil), s.stack...)
	return c
}

func adlMeet(a, b adlFState) adlFState {
	if !a.ok {
		return b.clone()
	}
	if !b.ok {
		return a.clone()
	}
	r := adlFState{ok: true}
	for i := range r.facts {
		r.facts[i] = a.facts[i] & b.facts[i]
	}
	if a.stOK && b.stOK && len(a.stack) == len(b.stack) {
		r.stOK = true
		r.stack = make([]uint8, len(a.stack))
		for i := range a.stack {
			r.stack[i] = a.stack[i] & b.stack[i]
		}
	}
	r.cf = -1
	if a.cf == b.cf {
		r.cf = a.cf
	}
	return r
}

func adlEqual(a, b adlFState) bool {
	if a.ok != b.ok || a.facts != b.facts || a.stOK != b.stOK || a.cf != b.cf || len(a.stack) != len(b.stack) {
		return false
	}
	for i := range a.stack {
		if a.stack[i] != b.stack[i] {
			return false
		}
	}
	return true
}

func adlConstFact(v int64) uint8 {
	var f uint8
	if v >= 0 && v <= 0xFFFF {
		f |= afZero
	}
	if v >= -0x8000 && v <= 0x7FFF {
		f |= afSign
	}
	return f
}

const adlMaxStack = 32

// transfer applies node i to s (in place).
func (r *adlRegion) transfer(i int, s *adlFState) {
	n := r.nodes[i]
	if n.insn == nil {
		return
	}
	in := n.insn
	e := r.effs[i]
	ops := in.ops
	pushFact := func(f uint8) {
		if s.stOK {
			s.stack = append(s.stack, f)
			if len(s.stack) > adlMaxStack {
				s.stOK, s.stack = false, nil
			}
		}
	}
	popFact := func() uint8 {
		if s.stOK && len(s.stack) > 0 {
			f := s.stack[len(s.stack)-1]
			s.stack = s.stack[:len(s.stack)-1]
			return f
		}
		s.stOK, s.stack = false, nil
		return 0
	}
	// carry knowledge
	cfAfter := int8(-1)
	switch in.mn {
	case "OR", "AND", "XOR":
		cfAfter = 0
	case "SCF":
		cfAfter = 1
	}
	newFacts := s.facts
	switch {
	case in.mn == "EX" && len(ops) == 2 && ops[0] == "DE" && ops[1] == "HL":
		newFacts[apDE], newFacts[apHL] = s.facts[apHL], s.facts[apDE]
	case in.mn == "EX" && len(ops) == 2 && ops[0] == "AF":
		cfAfter = -2 // flags swapped: unknown
	case in.mn == "EXX":
		for k := 0; k < 3; k++ {
			newFacts[apBC+k], newFacts[apBC2+k] = s.facts[apBC2+k], s.facts[apBC+k]
		}
	case in.mn == "EX" && len(ops) == 2 && ops[0] == "(SP)":
		p := adlPairIndex[ops[1]]
		top := popFact()
		pushFact(s.facts[p])
		newFacts[p] = top
	case in.mn == "PUSH":
		if p, ok := adlPairIndex[ops[0]]; ok {
			pushFact(s.facts[p])
		} else {
			pushFact(0)
		}
	case in.mn == "POP":
		f := popFact()
		if p, ok := adlPairIndex[ops[0]]; ok {
			newFacts[p] = f
		}
	case in.mn == "LEA" && len(ops) == 2 && (ops[1] == "IX+0" || ops[1] == "IY+0"):
		// LEA rr, IX+0 copies all 24 bits, as PUSH IX / POP rr did.
		if p, ok := adlPairIndex[ops[0]]; ok {
			newFacts[p] = s.facts[adlPairIndex[ops[1][:2]]]
		}
	default:
		// generic kills from mayDef
		for p := 0; p < apCount; p++ {
			h, _, u := adlPairRes(p)
			if e.mayDef&u != 0 {
				newFacts[p] = 0
			} else if e.mayDef&h != 0 {
				newFacts[p] &^= afSign
			}
		}
		switch in.mn {
		case "LD":
			if p, ok := adlPairIndex[ops[0]]; ok && len(ops) == 2 {
				if _, isMem := adlMemUses(ops[1]); !isMem {
					if v, ok := adlIsInt(ops[1]); ok {
						newFacts[p] = adlConstFact(v)
					}
				}
			}
		case "SBC":
			if len(ops) == 2 && ops[0] == "HL" && ops[1] == "HL" {
				f := afSign
				if s.cf == 0 {
					f |= afZero
				}
				newFacts[apHL] = f
			}
		case "MLT":
			if p, ok := adlPairIndex[ops[0]]; ok {
				newFacts[p] = afZero
			}
		case "INC":
			if p, ok := adlPairIndex[ops[0]]; ok && in.nw {
				newFacts[p] = s.facts[p] & afZero
			}
		}
		if !e.stackOK {
			s.stOK, s.stack = false, nil
		}
	}
	s.facts = newFacts
	if cfAfter >= 0 {
		s.cf = cfAfter
	} else if cfAfter == -2 || e.mayDef&arFC != 0 {
		s.cf = -1
	}
}

// forward computes the state at the entry of every node.
func (r *adlRegion) forward() []adlFState {
	n := len(r.nodes)
	in := make([]adlFState, n)
	// The stack model starts empty and valid: a POP past it reads the
	// caller's frame and invalidates the model.
	entry := adlFState{ok: true, cf: -1, stOK: true}
	if n == 0 {
		return in
	}
	// entries: the first node, global labels, labels referenced by data
	in[0] = entry.clone()
	work := []int{0}
	queued := make([]bool, n)
	queued[0] = true
	for i, nd := range r.nodes {
		if (nd.global || r.entry[i]) && i != 0 {
			in[i] = entry.clone()
			work = append(work, i)
			queued[i] = true
		}
	}
	for len(work) > 0 {
		i := work[len(work)-1]
		work = work[:len(work)-1]
		queued[i] = false
		s := in[i].clone()
		r.transfer(i, &s)
		for _, j := range r.succ[i] {
			var m adlFState
			if r.nodes[j].global || r.entry[j] {
				continue // an entry's state stays unknown
			}
			m = adlMeet(in[j], s)
			if !adlEqual(m, in[j]) {
				in[j] = m
				if !queued[j] {
					work = append(work, j)
					queued[j] = true
				}
			}
		}
	}
	return in
}

// liveness computes the live-out set of every node.
func (r *adlRegion) liveness() (liveIn []uint64) {
	n := len(r.nodes)
	liveIn = make([]uint64, n)
	preds := make([][]int, n)
	for i, s := range r.succ {
		for _, j := range s {
			preds[j] = append(preds[j], i)
		}
	}
	work := make([]int, 0, n)
	queued := make([]bool, n)
	for i := n - 1; i >= 0; i-- {
		work = append(work, i)
		queued[i] = true
	}
	// PUSH X / POP Y back to back is a pair copy: X's upper byte is read
	// only when Y's is live after the POP (W83). copyPush maps the POP to
	// its PUSH; popOut keeps the POP's live-out for the PUSH's transfer.
	r.copyPop = map[int]int{}
	copyPush := map[int]int{}
	for i, nd := range r.nodes {
		if nd.insn == nil || nd.insn.mn != "PUSH" || len(nd.insn.ops) != 1 || len(r.succ[i]) != 1 {
			continue
		}
		j := r.succ[i][0]
		if j != i+1 || len(preds[j]) != 1 || r.nodes[j].label != "" || r.nodes[j].insn == nil ||
			r.nodes[j].insn.mn != "POP" || len(r.nodes[j].insn.ops) != 1 {
			continue
		}
		_, okx := adlPairIndex[nd.insn.ops[0]]
		_, oky := adlPairIndex[r.nodes[j].insn.ops[0]]
		if okx && oky {
			r.copyPop[i] = j
			copyPush[j] = i
		}
	}
	r.popOut = make([]uint64, n)
	for len(work) > 0 {
		i := work[0]
		work = work[1:]
		queued[i] = false
		out := r.liveOutFrom(i, liveIn)
		if p, ok := copyPush[i]; ok && out != r.popOut[i] {
			r.popOut[i] = out
			if !queued[p] {
				work = append(work, p)
				queued[p] = true
			}
		}
		in := r.liveTransfer(i, out)
		if in != liveIn[i] {
			liveIn[i] = in
			for _, p := range preds[i] {
				if !queued[p] {
					work = append(work, p)
					queued[p] = true
				}
			}
		}
	}
	return liveIn
}

func (r *adlRegion) liveOutFrom(i int, liveIn []uint64) uint64 {
	nd := r.nodes[i]
	if nd.dir {
		return arAll
	}
	var out uint64
	succ := r.succ[i]
	if len(succ) == 0 && (nd.insn == nil || r.effs[i].ctl == actNormal || r.effs[i].ctl == actHalt) {
		return arAll // falls off the region
	}
	for _, j := range succ {
		if r.nodes[j].global {
			out |= arAll
			continue
		}
		out |= liveIn[j]
	}
	return out
}

// liveTransfer maps live-out of node i to its live-in.
func (r *adlRegion) liveTransfer(i int, out uint64) uint64 {
	nd := r.nodes[i]
	if nd.dir {
		return arAll
	}
	if strings.HasPrefix(nd.marker, "@adluse ") {
		f := strings.Fields(nd.marker)
		if len(f) >= 2 {
			if p, ok := adlPairIndex[f[1]]; ok {
				_, _, u := adlPairRes(p)
				out |= u
			}
		}
	}
	if nd.insn == nil {
		return out
	}
	in := nd.insn
	switch {
	case in.mn == "EX" && len(in.ops) == 2 && in.ops[0] == "DE" && in.ops[1] == "HL":
		return adlSwap(out, adlPairAll(apDE), adlPairAll(apHL), 0)
	case in.mn == "EX" && len(in.ops) == 2 && in.ops[0] == "AF":
		return adlSwapMask(out, arA|arFC|arFO, arA2|arFC2|arFO2)
	case in.mn == "EXX":
		return adlSwapMask(out, adlPairAll(apBC)|adlPairAll(apDE)|adlPairAll(apHL), adlPairAll(apBC2)|adlPairAll(apDE2)|adlPairAll(apHL2))
	}
	e := r.effs[i]
	uses := e.uses
	if e.condUses != 0 && out&e.condOn == 0 {
		uses &^= e.condUses
	}
	if j, ok := r.copyPop[i]; ok {
		_, _, ux := adlPairRes(adlPairIndex[in.ops[0]])
		_, _, uy := adlPairRes(adlPairIndex[r.nodes[j].insn.ops[0]])
		if r.popOut[j]&uy == 0 {
			uses &^= ux
		}
	}
	return (out &^ e.mustDef) | uses
}

// adlSwap exchanges the DE and HL resource groups in a mask.
func adlSwap(m, a, b, _ uint64) uint64 {
	// a and b are pair masks with the same internal layout offsets
	out := m &^ (a | b)
	ah, al, au := adlPairRes(apDE)
	bh, bl, bu := adlPairRes(apHL)
	mv := func(from, to uint64) {
		if m&from != 0 {
			out |= to
		}
	}
	mv(ah, bh)
	mv(al, bl)
	mv(au, bu)
	mv(bh, ah)
	mv(bl, al)
	mv(bu, au)
	return out
}

// adlSwapMask swaps bit groups lo and their alternates (EXX, EX AF,AF').
func adlSwapMask(m, lo, hi uint64) uint64 {
	out := m &^ (lo | hi)
	for b := uint64(1); b <= arAll; b <<= 1 {
		if lo&b == 0 {
			continue
		}
		alt := adlAltOf(b)
		if m&b != 0 {
			out |= alt
		}
		if m&alt != 0 {
			out |= b
		}
	}
	return out
}

func adlAltOf(b uint64) uint64 {
	switch b {
	case arA:
		return arA2
	case arFC:
		return arFC2
	case arFO:
		return arFO2
	case arB:
		return arB2
	case arC:
		return arC2
	case arD:
		return arD2
	case arE:
		return arE2
	case arH:
		return arH2
	case arL:
		return arL2
	case arUB:
		return arUB2
	case arUD:
		return arUD2
	case arUH:
		return arUH2
	}
	return 0
}

// ── Rewrites ────────────────────────────────────────────────────────────────

// adlExtendSite is one marked widening: nodes [begin, end] inclusive.
type adlExtendSite struct {
	begin, end int
	pair       int
	need       uint8
}

func adlNeed(k string) uint8 {
	if k == "s" {
		return afSign
	}
	return afZero
}

func (r *adlRegion) extendSites() []adlExtendSite {
	var out []adlExtendSite
	for i := 0; i < len(r.nodes); i++ {
		f := strings.Fields(r.nodes[i].marker)
		if len(f) != 3 || f[0] != "@adlx" {
			continue
		}
		p, ok := adlPairIndex[f[1]]
		if !ok {
			continue
		}
		for j := i + 1; j < len(r.nodes); j++ {
			if r.nodes[j].marker == "@adlx-end" {
				if r.extendBodyOK(i, j, p) {
					out = append(out, adlExtendSite{i, j, p, adlNeed(f[2])})
				}
				i = j
				break
			}
			if r.nodes[j].label != "" && !strings.Contains(r.nodes[j].label, ".adl_sext_") || strings.HasPrefix(r.nodes[j].marker, "@adlx") {
				break
			}
		}
	}
	return out
}

// extendBodyOK checks that the marked text is exactly a widening of pair p
// as emitADLExtendPair writes it (nothing else moved into it).
func (r *adlRegion) extendBodyOK(b, e, p int) bool {
	var got []string
	for k := b + 1; k < e; k++ {
		n := r.nodes[k]
		if n.label != "" {
			got = append(got, "LABEL")
		}
		if n.insn != nil {
			got = append(got, n.insn.mn+" "+strings.Join(n.insn.ops, ","))
		}
		if n.dir {
			return false
		}
	}
	hi, lo := "B", "C"
	if p == apDE {
		hi, lo = "D", "E"
	}
	tail := []string{"LD H," + hi, "LD L," + lo}
	if p == apDE {
		tail = append(tail, "EX DE,HL")
	} else {
		tail = append(tail, "PUSH HL", "POP BC")
	}
	tail = append(tail, "POP HL")
	zero := append([]string{"PUSH HL", "OR A", "SBC HL,HL"}, tail...)
	if adlSliceEq(got, zero) {
		return true
	}
	if len(got) == len(zero)+4 && adlSliceEq(got[:3], zero[:3]) && got[3] == "BIT 7,"+hi && strings.HasPrefix(got[4], "JR Z,") && got[5] == "DEC HL" && got[6] == "LABEL" && adlSliceEq(got[7:], tail) {
		return true
	}
	return false
}

func adlSliceEq(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// usesHold reports whether every "@adluse" requirement holds under st.
func (r *adlRegion) usesHold(st []adlFState) bool {
	for i, n := range r.nodes {
		f := strings.Fields(n.marker)
		if len(f) != 3 || f[0] != "@adluse" {
			continue
		}
		p := adlPairIndex[f[1]]
		if !st[i].ok {
			continue // unreachable
		}
		if st[i].facts[p]&adlNeed(f[2]) == 0 {
			return false
		}
	}
	return true
}

// adlUpperPass rewrites the ADL text of a module (see the file comment),
// reading parameter and return widths from the header type names.
func adlUpperPass(text string) string { return adlUpperPassWith(text, nil) }

// adlUpperPassWith is adlUpperPass with the widths of the module's
// functions taken from their value representations (adlSignatures); a
// header of a function not in sigs falls back to its type names.
func adlUpperPassWith(text string, sigs map[string]adlSig) string {
	nodes := adlParse(text)
	rets := adlReturnUses(nodes, sigs)
	adlMarkCallUses(nodes, sigs)
	var out []string
	start := 0
	flush := func(end int) {
		if end <= start {
			return
		}
		ret := uint64(arAll)
		if n := nodes[start]; n.global {
			if m, ok := rets[n.label]; ok {
				ret = m
			}
		}
		out = append(out, adlRewriteRegion(nodes[start:end], ret)...)
		start = end
	}
	for i, n := range nodes {
		if n.global && i > start {
			flush(i)
		}
	}
	flush(len(nodes))
	return strings.Join(out, "\n")
}

// adlCallUses reads the function headers the emitter writes
// ("; fun name(p: T = REG, ...) ...") and returns, per function, the
// registers a CALL of it reads: the homes of its parameters, with a pair's
// upper byte only for a parameter wider than 16 bits or a pointer (a narrow
// value's bits 16-23 are unspecified across a call, as for returns). A
// parameter home that is not understood, or a duplicate name, gives
// everything. Whether a parameter is narrow comes from sigs (the value
// representations) for a module function, else from its type name.
func adlCallUses(nodes []*adlNode, sigs map[string]adlSig) (map[string]uint64, map[string]uint64) {
	out := map[string]uint64{}
	defs := map[string]uint64{}
	narrowTy := map[string]bool{"u8": true, "i8": true, "bool": true, "u16": true, "i16": true}
	for _, n := range nodes {
		c := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n.raw), ";"))
		if !strings.HasPrefix(c, "fun ") || n.insn != nil || n.label != "" {
			continue
		}
		i := strings.Index(c, "(")
		if i < 0 {
			continue
		}
		name := strings.TrimSpace(c[4:i])
		depth, j := 0, -1
		for k := i; k < len(c); k++ {
			if c[k] == '(' {
				depth++
			} else if c[k] == ')' {
				depth--
				if depth == 0 {
					j = k
					break
				}
			}
		}
		if j < 0 {
			continue
		}
		var uses uint64
		params := strings.TrimSpace(c[i+1 : j])
		if params != "" {
			slots := strings.Split(params, ",")
			sig, known := sigs[name]
			known = known && len(sig.params) == len(slots)
			for k, prm := range slots {
				_, rest, ok := strings.Cut(prm, ":")
				ty, home, ok2 := strings.Cut(rest, "=")
				if !ok || !ok2 {
					uses = arAll
					break
				}
				ty, home = strings.TrimSpace(ty), strings.TrimSpace(home)
				if home == "mem" {
					continue
				}
				narrow := narrowTy[ty]
				if known {
					narrow = sig.params[k]
				}
				if m, ok := adlReg8[home]; ok && narrow {
					uses |= m
					continue
				}
				if pi, ok := adlPairIndex[home]; ok {
					h, l, u := adlPairRes(pi)
					uses |= h | l
					if !narrow {
						uses |= u
					}
					continue
				}
				uses = arAll
				break
			}
		}
		d := uint64(arAll)
		if k := strings.Index(c, " ; clobbers:"); k >= 0 {
			d = 0
			for _, r := range strings.Split(c[k+len(" ; clobbers:"):], ",") {
				r = strings.TrimSpace(r)
				switch {
				case r == "F":
					d |= arFC | arFO
				case adlPairIndex[r] != 0 || r == "BC":
					d |= adlPairAll(adlPairIndex[r])
				default:
					if m, ok := adlReg8[r]; ok {
						d |= m
						// a byte write leaves the pair's upper byte unspecified
						for p := apBC; p <= apIY; p++ {
							if h, l, u := adlPairRes(p); m&(h|l) != 0 {
								d |= u
							}
						}
					} else {
						d = arAll
					}
				}
			}
		}
		if _, dup := out[name]; dup {
			uses, d = arAll, arAll
		}
		out[name] = uses
		defs[name] = d
	}
	return out, defs
}

// adlMarkCallUses records on every CALL of a module function with a header
// what the callee reads, so liveness does not treat the call as reading
// every register.
func adlMarkCallUses(nodes []*adlNode, sigs map[string]adlSig) {
	uses, defs := map[string]uint64{}, map[string]uint64{}
	cu, cd := adlCallUses(nodes, sigs)
	for name, u := range cu {
		k := strings.ToUpper(name)
		d := cd[name]
		if _, dup := uses[k]; dup {
			u, d = arAll, arAll
		}
		uses[k], defs[k] = u, d
	}
	for _, n := range nodes {
		in := n.insn
		if in == nil || in.mn != "CALL" || len(in.ops) == 0 {
			continue
		}
		if u, ok := uses[in.ops[len(in.ops)-1]]; ok {
			in.callUses, in.callDefs, in.callKnown = u, defs[in.ops[len(in.ops)-1]], true
		}
	}
}

// adlReturnUses reads the function headers the emitter writes
// ("; fun name(params) -> type = REG ; clobbers: LIST") and returns, per
// function, what a RET reads: everything except the upper byte of a pair
// the function clobbers (a caller keeps nothing in such a pair, so no
// caller reads its bits 16-23), unless that pair carries a return value
// wider than 16 bits or a pointer. The return width comes from sigs (the
// value representation) for a module function, else from its type name.
func adlReturnUses(nodes []*adlNode, sigs map[string]adlSig) map[string]uint64 {
	out := map[string]uint64{}
	for _, n := range nodes {
		c := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(n.raw), ";"))
		if !strings.HasPrefix(c, "fun ") || n.insn != nil || n.label != "" {
			continue
		}
		i := strings.Index(c, "(")
		j := strings.Index(c, " ; clobbers:")
		if i < 0 || j < 0 {
			continue
		}
		name := strings.TrimSpace(c[4:i])
		sig, clob := c[:j], c[j+len(" ; clobbers:"):]
		clobbered := map[string]bool{}
		for _, r := range strings.Split(clob, ",") {
			clobbered[strings.TrimSpace(r)] = true
		}
		uses := uint64(arAll)
		for r := range clobbered {
			switch r {
			case "F":
				uses &^= arFC | arFO
			case "BC", "DE", "HL", "IX", "IY":
				uses &^= adlPairAll(adlPairIndex[r])
			default:
				if m, ok := adlReg8[r]; ok {
					uses &^= m
				}
			}
		}
		// A pair's upper byte is dead at RET when any byte of it is clobbered.
		for p := apBC; p <= apIY; p++ {
			h, l, u := adlPairRes(p)
			if uses&(h|l) != h|l {
				uses &^= u
			}
		}
		// Return registers stay live (with the upper byte of a pair that
		// returns a pointer or a value wider than 16 bits).
		if k := strings.LastIndex(sig, ") -> "); k >= 0 {
			ret := sig[k+len(") -> "):]
			ty, regs, found := strings.Cut(ret, " = ")
			narrow := map[string]bool{"u8": true, "i8": true, "bool": true, "u16": true, "i16": true}[strings.TrimSpace(ty)]
			pointer := strings.TrimSpace(ty) == "ptr"
			if sig, ok := sigs[name]; ok && sig.single {
				narrow, pointer = sig.retNarrow, sig.retPointer
			}
			if !found || !narrow && !pointer {
				uses = arAll // tuples, wide values, flag returns: keep everything
			}
			for _, tok := range strings.FieldsFunc(regs, func(c rune) bool { return c == ',' || c == ':' || c == ' ' || c == '(' || c == ')' }) {
				tok = strings.TrimSuffix(tok, "'")
				switch {
				case adlPairIndex[tok] != 0 || tok == "BC":
					h, l, u := adlPairRes(adlPairIndex[tok])
					uses |= h | l
					if !narrow {
						uses |= u
					}
				default:
					if m, ok := adlReg8[tok]; ok {
						uses |= m
					} else {
						uses = arAll // a return home not understood
					}
				}
			}
			if strings.Contains(regs, "'") {
				uses = arAll // alternate-set halves of a wide value
			}
		}
		if _, dup := out[name]; dup {
			out[name] = arAll
			continue
		}
		out[name] = uses
	}
	return out
}

func adlRewriteRegion(nodes []*adlNode, ret uint64) []string {
	raw := func(ns []*adlNode) []string {
		out := make([]string, 0, len(ns))
		for _, n := range ns {
			if strings.HasPrefix(n.marker, "@adl") && n.insn == nil && n.label == "" {
				continue
			}
			if strings.HasPrefix(n.marker, "@adl") {
				// strip a trailing marker comment from an instruction line
				code, _ := adlStripComment(n.raw)
				out = append(out, strings.TrimRight(code, " \t"))
				continue
			}
			out = append(out, n.raw)
		}
		return out
	}
	r := adlBuildRegion(nodes, ret)
	if r.opaque {
		return raw(nodes)
	}
	cur := nodes
	if next, ok := adlRemoveExtends(cur, ret); ok {
		cur = next
	}
	if next, ok := adlLocalRewrites(cur, ret, adlPairCopies); ok && adlVerify(next, ret) {
		cur = next
	}
	if adlSaveRules {
		if next, ok := adlSaveRewrites(cur, ret); ok && adlVerify(next, ret) {
			cur = next
			if next, ok := adlLocalRewrites(cur, ret, adlPairCopies); ok && adlVerify(next, ret) {
				cur = next
			}
		}
	}
	return raw(cur)
}

// adlRemoveExtends deletes provably redundant widenings, hoisting one out of
// a loop where the pair's old upper byte is dead at the loop entry.
func adlRemoveExtends(nodes []*adlNode, ret uint64) ([]*adlNode, bool) {
	changed := false
	for round := 0; round < 64; round++ {
		r := adlBuildRegion(nodes, ret)
		sites := r.extendSites()
		if len(sites) == 0 {
			break
		}
		st := r.forward()
		progress := false
		for _, s := range sites {
			if !st[s.begin].ok {
				continue
			}
			if st[s.begin].facts[s.pair]&s.need != 0 {
				cand := adlReplaceSite(nodes, s)
				if adlVerify(cand, ret) {
					nodes, changed, progress = cand, true, true
					break
				}
				continue
			}
			if s.need != afZero {
				continue
			}
			if cand, ok := adlHoist(r, nodes, s); ok && adlVerify(cand, ret) {
				nodes, changed, progress = cand, true, true
				break
			}
			if cand, ok := adlByteExtendPair(nodes, s); ok && adlVerify(cand, ret) {
				nodes, changed, progress = cand, true, true
				break
			}
			if cand, ok := adlByteExtend(nodes, s, ret); ok && adlVerify(cand, ret) {
				nodes, changed, progress = cand, true, true
				break
			}
		}
		if !progress {
			break
		}
	}
	return nodes, changed
}

func adlPairName(p int) string {
	return [...]string{"BC", "DE", "HL", "IX", "IY"}[p]
}

// adlByteExtend rewrites a byte zero-extended into a pair and then widened,
//
//	LD lo, r / LD hi, 0 / <widen pair>     (or LD hi,0 / LD lo,r)
//
// as LD pair, 0 / LD lo, r: the 24-bit immediate clears bits 8-23 at once,
// without the flags or HL the widening uses.
func adlByteExtend(nodes []*adlNode, s adlExtendSite, ret uint64) ([]*adlNode, bool) {
	if s.need != afZero || s.pair > apHL {
		return nil, false
	}
	r := adlBuildRegion(nodes, ret)
	if r.opaque {
		return nil, false
	}
	liveIn := r.liveness()
	_, _, up := adlPairRes(s.pair)
	all := adlPairAll(s.pair)
	// Walk back over straight-line code that does not write the pair's
	// upper byte; the first point where the whole pair is dead takes
	// LD pair,0. Its bytes are then written by byte operations only, so the
	// upper byte is still zero at the widening.
	for k, seen := s.begin-1, 0; k >= 0 && seen < 12; k-- {
		n := r.nodes[k]
		if n.label != "" || n.dir || strings.HasPrefix(n.marker, "@adl") {
			return nil, false
		}
		if n.insn == nil {
			continue
		}
		seen++
		e := r.effs[k]
		if e.ctl != actNormal || e.mayDef&up != 0 || e.uses&up != 0 || n.insn.mn == "EX" || n.insn.mn == "EXX" {
			return nil, false
		}
		if liveIn[k]&all != 0 {
			continue
		}
		name := adlPairName(s.pair)
		ins := adlParse("    LD " + name + ", 0 ; ADL: zero upper byte for a later 24-bit use")
		out := make([]*adlNode, 0, len(nodes)+1)
		out = append(out, nodes[:k]...)
		out = append(out, ins[0])
		out = append(out, nodes[k:s.begin]...)
		out = append(out, adlUseNode(s))
		out = append(out, nodes[s.end+1:]...)
		return out, true
	}
	return nil, false
}

// adlUseNode is the "@adluse" requirement left where a widening was removed.
func adlUseNode(s adlExtendSite) *adlNode {
	k := "z"
	if s.need == afSign {
		k = "s"
	}
	m := fmt.Sprintf("@adluse %s %s", adlPairName(s.pair), k)
	return &adlNode{raw: "    ; " + m, marker: m}
}

func adlByteExtendPair(nodes []*adlNode, s adlExtendSite) ([]*adlNode, bool) {
	if s.need != afZero || s.pair > apHL {
		return nil, false
	}
	hi, lo, _ := adlPairRes(s.pair)
	all := adlPairAll(s.pair)
	loAt, hiAt := -1, -1
	for k, seen := s.begin-1, 0; k >= 0 && seen < 8 && (loAt < 0 || hiAt < 0); k-- {
		n := nodes[k]
		if n.label != "" || n.dir {
			return nil, false
		}
		if n.insn == nil {
			if n.marker != "" {
				return nil, false
			}
			continue
		}
		seen++
		in := n.insn
		if in.mn == "LD" && len(in.ops) == 2 {
			d := adlReg8[in.ops[0]]
			if d == hi && in.ops[1] == "0" && hiAt < 0 {
				hiAt = k
				continue
			}
			if d == lo && loAt < 0 {
				srcR, isR := adlReg8[in.ops[1]]
				m, isMem := adlMemUses(in.ops[1])
				_, isInt := adlIsInt(in.ops[1])
				if isR && srcR&all == 0 || isMem && m&all == 0 || isInt {
					loAt = k
					continue
				}
				return nil, false
			}
		}
		e := adlEffectOf(in)
		if e.ctl != actNormal || (e.uses|e.mayDef)&all != 0 || !e.stackOK || in.mn == "EX" || in.mn == "EXX" {
			return nil, false
		}
	}
	if loAt < 0 || hiAt < 0 {
		return nil, false
	}
	first := min(loAt, hiAt)
	name := adlPairName(s.pair)
	ins := adlParse("    LD " + name + ", 0 ; ADL: byte zero-extended to 24 bits")
	out := make([]*adlNode, 0, len(nodes))
	out = append(out, nodes[:first]...)
	out = append(out, ins[0])
	for k := first; k < s.begin; k++ {
		if k != hiAt {
			out = append(out, nodes[k])
		}
	}
	out = append(out, adlUseNode(s))
	out = append(out, nodes[s.end+1:]...)
	return out, true
}

// adlReplaceSite replaces the widening at s by an @adluse requirement.
func adlReplaceSite(nodes []*adlNode, s adlExtendSite) []*adlNode {
	k := "z"
	if s.need == afSign {
		k = "s"
	}
	use := &adlNode{raw: fmt.Sprintf("    ; @adluse %s %s", adlPairName(s.pair), k), marker: fmt.Sprintf("@adluse %s %s", adlPairName(s.pair), k)}
	out := make([]*adlNode, 0, len(nodes))
	out = append(out, nodes[:s.begin]...)
	out = append(out, use)
	out = append(out, nodes[s.end+1:]...)
	return out
}

// adlVerify recomputes the facts and checks every requirement.
func adlVerify(nodes []*adlNode, ret uint64) bool {
	r := adlBuildRegion(nodes, ret)
	if r.opaque {
		return false
	}
	return r.usesHold(r.forward())
}

// adlHoist zero-extends s.pair once before the header of a loop containing
// s and removes s. The header is a label before s that a jump after s
// targets; the code goes immediately before that label, where the pair's
// upper byte must be dead (its old value is never read). The verification
// by the caller decides whether the fact then survives the loop.
func adlHoist(r *adlRegion, nodes []*adlNode, s adlExtendSite) ([]*adlNode, bool) {
	liveIn := r.liveness()
	// labels that are targets of jumps placed after s
	back := map[int]bool{}
	for i := s.end + 1; i < len(nodes); i++ {
		e := r.effs[i]
		if nodes[i].insn == nil || (e.ctl != actJump && e.ctl != actCondJump) {
			continue
		}
		if t, ok := r.labels[e.target]; ok && t < s.begin {
			back[t] = true
		}
	}
	// DJNZ spans: inserting inside one could push its target out of range.
	type span struct{ lo, hi int }
	var djnz []span
	for i, n := range nodes {
		if n.insn != nil && n.insn.mn == "DJNZ" {
			if t, ok := r.labels[r.effs[i].target]; ok {
				lo, hi := t, i
				if lo > hi {
					lo, hi = hi, lo
				}
				djnz = append(djnz, span{lo, hi})
			}
		}
	}
	h, l, u := adlPairRes(s.pair)
	for t := s.begin - 1; t > 0; t-- {
		if !back[t] {
			continue
		}
		// the line before the label must fall through into it
		prev := t - 1
		for prev >= 0 && nodes[prev].insn == nil && nodes[prev].label == "" && !nodes[prev].dir {
			prev--
		}
		if prev < 0 || nodes[prev].dir {
			continue
		}
		if nodes[prev].insn != nil {
			if c := r.effs[prev].ctl; c == actJump || c == actExit {
				continue
			}
		}
		inside := false
		for _, d := range djnz {
			if t > d.lo && t <= d.hi {
				inside = true
			}
		}
		if inside {
			continue
		}
		live := liveIn[t]
		if live&u != 0 {
			continue
		}
		name := adlPairName(s.pair)
		var code []string
		if live&(h|l) == 0 {
			code = []string{"    LD " + name + ", 0"}
		} else if s.pair == apDE {
			code = []string{"    PUSH HL", "    LD HL, 0", "    LD H, D", "    LD L, E", "    EX DE, HL", "    POP HL"}
		} else {
			code = []string{"    PUSH HL", "    LD HL, 0", "    LD H, B", "    LD L, C", "    PUSH HL", "    POP BC", "    POP HL"}
		}
		ins := adlParse(strings.Join(code, "\n"))
		ins[0].raw += " ; ADL: upper byte of " + name + " zeroed before the loop"
		cand := make([]*adlNode, 0, len(nodes)+len(ins))
		cand = append(cand, nodes[:t]...)
		cand = append(cand, ins...)
		cand = append(cand, nodes[t:]...)
		shift := adlExtendSite{s.begin + len(ins), s.end + len(ins), s.pair, s.need}
		return adlReplaceSite(cand, shift), true
	}
	return nil, false
}

// adlPairCopies enables the PUSH X / POP Y -> byte loads rewrite.
const adlPairCopies = true

// adlPushRes returns the resources of a PUSH/POP operand.
func adlPushRes(op string) (uint64, bool) {
	r, ok := adlReg16Res(op)
	if !ok || op == "SP" {
		return 0, false
	}
	return r, true
}

// adlLocalRewrites applies liveness-based rewrites that need no facts:
//   - a word ADD.S/ADC.S/SBC.S whose flags are dead afterwards becomes the
//     24-bit form (one byte and one cycle less; the low 16 bits are the
//     same and bits 16-23 of a .S result are undefined anyway);
//   - PUSH X ... POP X in straight-line code, stack balanced in between and
//     not addressed relative to SP, where every resource of X written in
//     between is dead after the POP: both go (the wordStore's PUSH AF /
//     POP AF when A is dead, saves around .S arithmetic of pairs it does not
//     write, a widening's PUSH HL when HL is dead);
//   - PUSH X / POP Y, a pair copy, where Y's upper byte is dead afterwards:
//     LD Yh,Xh / LD Yl,Xl (copies=true; ADR 0054 §3).
func adlLocalRewrites(nodes []*adlNode, ret uint64, copies bool) ([]*adlNode, bool) {
	changed := false
	// The widenings still present are kept for good: their "@adlx" bracket
	// comments only served adlRemoveExtends and would hide the code inside
	// them from the rewrites below. "@adluse" requirements stay (liveness
	// reads them and the caller's adlVerify checks them).
	{
		var kept []*adlNode
		for _, n := range nodes {
			if strings.HasPrefix(n.marker, "@adlx") && n.insn == nil && n.label == "" {
				changed = true
				continue
			}
			kept = append(kept, n)
		}
		nodes = kept
	}
	for round := 0; round < 256; round++ {
		r := adlBuildRegion(nodes, ret)
		if r.opaque {
			return nodes, changed
		}
		liveIn := r.liveness()
		liveOut := func(i int) uint64 { return r.liveOutFrom(i, liveIn) }
		del := map[int]bool{}
		repl := map[int][]string{}
		touched := map[int]bool{}
	nodeLoop:
		for i, n := range nodes {
			in := n.insn
			if in == nil || touched[i] {
				continue
			}
			// A register load of an immediate or a register whose result is
			// dead has no effect (LD A,I/R set flags and are excluded).
			if in.mn == "LD" && len(in.ops) == 2 && n.label == "" {
				e := r.effs[i]
				_, srcMem := adlMemUses(in.ops[1])
				if e.mustDef != 0 && e.mustDef == e.mayDef && e.mustDef&(arFC|arFO) == 0 && !srcMem && e.stackOK && liveOut(i)&e.mustDef == 0 {
					del[i] = true
					touched[i] = true
					continue
				}
			}
			// LD X,Y / LD Z,X with X dead afterwards: LD Z,Y (F11).
			if in.mn == "LD" && len(in.ops) == 2 && n.label == "" {
				if j := adlNextInsn(nodes, i); j > 0 && !touched[j] {
					nx := nodes[j].insn
					simple := func(o string) bool { return len(o) == 1 && strings.Contains("ABCDEHL", o) }
					if nx.mn == "LD" && len(nx.ops) == 2 && simple(in.ops[0]) && simple(in.ops[1]) && simple(nx.ops[0]) &&
						nx.ops[1] == in.ops[0] && nx.ops[0] != in.ops[1] && liveOut(j)&adlReg8[in.ops[0]] == 0 {
						del[i] = true
						repl[j] = []string{"    LD " + nx.ops[0] + ", " + in.ops[1]}
						touched[i], touched[j] = true, true
						continue
					}
				}
			}
			// Short forms of emitter sequences (exact: same registers, same
			// flags, nothing live is lost):
			//   LD A,x / SUB 0 / LD A,y / SBC A,k  ->  LD A,y / SUB k
			//     (SUB 0 clears the carry; SBC A,k with carry clear is SUB k
			//     in A and in every flag)
			//   PUSH AF / LD A,n / LD r,A / POP AF  ->  LD r,n
			//   LD rr,sym / LD A,(rr) (or LD (rr),A), rr dead after -> LD A,(sym)
			if n.label == "" {
				j1 := adlNextInsn(nodes, i)
				j2, j3 := -1, -1
				if j1 > 0 {
					j2 = adlNextInsn(nodes, j1)
				}
				if j2 > 0 {
					j3 = adlNextInsn(nodes, j2)
				}
				free := func(js ...int) bool {
					for _, j := range js {
						if j <= 0 || touched[j] {
							return false
						}
					}
					return true
				}
				reg8 := func(o string) bool { _, ok := adlReg8[o]; return ok }
				if free(j1, j2, j3) && in.mn == "LD" && len(in.ops) == 2 && in.ops[0] == "A" && reg8(in.ops[1]) {
					a, b, c := nodes[j1].insn, nodes[j2].insn, nodes[j3].insn
					if a.mn == "SUB" && len(a.ops) == 1 && a.ops[0] == "0" && b.mn == "LD" && len(b.ops) == 2 && b.ops[0] == "A" && reg8(b.ops[1]) &&
						c.mn == "SBC" && len(c.ops) == 2 && c.ops[0] == "A" {
						if _, imm := adlIsInt(c.ops[1]); imm || reg8(c.ops[1]) {
							del[i], del[j1] = true, true
							repl[j3] = []string{"    SUB " + c.ops[1]}
							touched[i], touched[j1], touched[j2], touched[j3] = true, true, true, true
							continue
						}
					}
				}
				if free(j1, j2, j3) && in.mn == "PUSH" && len(in.ops) == 1 && in.ops[0] == "AF" {
					a, b, c := nodes[j1].insn, nodes[j2].insn, nodes[j3].insn
					if a.mn == "LD" && len(a.ops) == 2 && a.ops[0] == "A" && b.mn == "LD" && len(b.ops) == 2 && b.ops[1] == "A" &&
						b.ops[0] != "A" && reg8(b.ops[0]) && c.mn == "POP" && len(c.ops) == 1 && c.ops[0] == "AF" {
						if _, imm := adlIsInt(a.ops[0+1]); imm {
							del[i], del[j1], del[j3] = true, true, true
							repl[j2] = []string{"    LD " + b.ops[0] + ", " + a.ops[1]}
							touched[i], touched[j1], touched[j2], touched[j3] = true, true, true, true
							continue
						}
					}
				}
				if free(j1) && in.mn == "LD" && len(in.ops) == 2 && (in.ops[0] == "BC" || in.ops[0] == "DE" || in.ops[0] == "HL") && adlIsGlobalLabelRef(in.ops[1]) {
					a := nodes[j1].insn
					ind := "(" + in.ops[0] + ")"
					if a.mn == "LD" && len(a.ops) == 2 && (a.ops[0] == "A" && a.ops[1] == ind || a.ops[0] == ind && a.ops[1] == "A") &&
						liveOut(j1)&adlPairAll(adlPairIndex[in.ops[0]]) == 0 {
						del[i] = true
						if a.ops[0] == "A" {
							repl[j1] = []string{"    LD A, (" + nodes[i].rawOperand(1) + ")"}
						} else {
							repl[j1] = []string{"    LD (" + nodes[i].rawOperand(1) + "), A"}
						}
						touched[i], touched[j1] = true, true
						continue
					}
				}
			}
			// EX DE,HL / EX DE,HL is the identity.
			if in.mn == "EX" && len(in.ops) == 2 && in.ops[0] == "DE" && in.ops[1] == "HL" && n.label == "" {
				if j := adlNextInsn(nodes, i); j > 0 && !touched[j] {
					if nx := nodes[j].insn; nx.mn == "EX" && len(nx.ops) == 2 && nx.ops[0] == "DE" && nx.ops[1] == "HL" {
						del[i], del[j] = true, true
						touched[i], touched[j] = true, true
						continue
					}
				}
			}
			switch in.mn {
			case "ADD.S", "ADC.S", "SBC.S":
				need := arFC
				if in.mn != "ADD.S" {
					need |= arFO
				}
				if liveOut(i)&need == 0 {
					repl[i] = []string{"    " + strings.TrimSuffix(in.mn, ".S") + " " + strings.Join(in.ops, ", ")}
					touched[i] = true
				}
			case "PUSH":
				if len(in.ops) != 1 {
					continue
				}
				x, ok := adlPushRes(in.ops[0])
				if !ok {
					continue
				}
				j, between, ok := adlMatchingPop(r, i)
				if !ok || touched[j] {
					continue
				}
				y := nodes[j].insn.ops[0]
				if y == in.ops[0] {
					if between&x&liveOut(j) == 0 {
						del[i], del[j] = true, true
						touched[i], touched[j] = true, true
					} else if code, ok := adlScratchRename(r, nodes, i, j, liveOut(j), touched); ok && copies {
						// The pair is scratch between the PUSH and the POP and
						// another pair is free there: use that one instead.
						// Like the exchange below it writes a register the
						// original left alone, so it is applied alone and
						// ends the round.
						if len(del) == 0 && len(repl) == 0 {
							del[i], del[j] = true, true
							for k, c := range code {
								repl[k] = []string{c}
							}
							break nodeLoop
						}
					}
					continue
				}
				// The copy forms below read x at the POP. Adjacent, that is
				// the pushed value; with code in between, only when nothing
				// in between writes x (the slot itself is the POP's alone:
				// adlMatchingPop admits no SP-relative access in between).
				adjacent := j == adlNextInsn(nodes, i)
				if !copies || !adjacent && between&x != 0 {
					continue
				}
				// PUSH HL / POP DE (or the reverse) with the source dead
				// afterwards: EX DE,HL moves all 24 bits (1 cycle, not 8).
				// Unlike every other rewrite here it changes a register the
				// original code left alone (the source), so its liveness
				// premise can be broken by another rewrite of the same round
				// (deleting a later POP of the source makes the source live):
				// it is applied alone, and ends the round.
				if adjacent && (in.ops[0] == "HL" && y == "DE" || in.ops[0] == "DE" && y == "HL") && liveOut(j)&adlPairAll(adlPairIndex[in.ops[0]]) == 0 {
					if len(del) == 0 && len(repl) == 0 {
						del[i] = true
						repl[j] = []string{"    EX DE, HL"}
						touched[i], touched[j] = true, true
						break nodeLoop
					}
					continue
				}
				// PUSH HL / POP IX (or IY) with IX's upper byte dead: H/L have
				// no byte form with an index prefix, so go through DE and
				// swap back (EX keeps the flags; 6 cycles, not 9).
				if in.ops[0] == "HL" && (y == "IX" || y == "IY") {
					_, _, uy := adlPairRes(adlPairIndex[y])
					if liveOut(j)&uy == 0 {
						del[i] = true
						repl[j] = []string{"    EX DE, HL", "    LD " + y + "H, D", "    LD " + y + "L, E", "    EX DE, HL"}
						touched[i], touched[j] = true, true
					}
					continue
				}
				if code, ok := adlByteCopy(in.ops[0], y); ok {
					py := adlPairIndex[y]
					hy, ly, uy := adlPairRes(py)
					index := in.ops[0] == "IX" || in.ops[0] == "IY"
					if liveOut(j)&uy == 0 && (!index || liveOut(j)&hy == 0 || liveOut(j)&ly == 0) {
						del[i] = true
						repl[j] = code
						touched[i], touched[j] = true, true
						continue
					}
				}
				// PUSH IX / POP Y (or IY) where the byte copy does not serve
				// better: LEA Y, IX+0 copies all 24 bits without the stack and
				// keeps the flags (3 cycles, not 9; the two byte loads are 4).
				// The byte copy is kept when one of Y's halves is dead, since
				// that half's load is deleted later.
				if in.ops[0] == "IX" || in.ops[0] == "IY" {
					if _, ok := adlPairIndex[y]; ok {
						del[i] = true
						repl[j] = []string{"    LEA " + y + ", " + in.ops[0] + "+0"}
						touched[i], touched[j] = true, true
					}
				}
			}
		}
		if len(del) == 0 && len(repl) == 0 {
			break
		}
		var out []*adlNode
		for i, n := range nodes {
			if del[i] {
				continue
			}
			if c, ok := repl[i]; ok {
				ns := adlParse(strings.Join(c, "\n"))
				if n.label != "" {
					return nodes, changed // never rewrite a labelled line
				}
				out = append(out, ns...)
				continue
			}
			out = append(out, n)
		}
		nodes, changed = out, true
	}
	return nodes, changed
}

func adlNextInsn(nodes []*adlNode, i int) int {
	for k := i + 1; k < len(nodes); k++ {
		if nodes[k].label != "" || nodes[k].dir {
			return -1
		}
		if nodes[k].marker != "" && !(strings.HasPrefix(nodes[k].marker, "@adluse ") && nodes[k].insn == nil) {
			return -1
		}
		if nodes[k].insn != nil {
			return k
		}
	}
	return -1
}

// adlMatchingPop finds the POP that takes the slot pushed at i, in
// straight-line code (no label, branch or call in between), with the stack
// not addressed relative to SP; between is everything written meanwhile.
func adlMatchingPop(r *adlRegion, i int) (int, uint64, bool) {
	depth := 0
	var between uint64
	for k := i + 1; k < len(r.nodes) && k < i+64; k++ {
		n := r.nodes[k]
		if n.label != "" || n.dir || strings.HasPrefix(n.marker, "@adl") && !(strings.HasPrefix(n.marker, "@adluse ") && n.insn == nil) {
			return 0, 0, false
		}
		if n.insn == nil {
			continue
		}
		e := r.effs[k]
		in := n.insn
		if in.mn == "CALL" && len(in.ops) == 1 && in.callKnown && in.callUses != arAll && in.callDefs != arAll {
			// a call of a module function whose parameters are all in
			// registers or static cells: it does not address the
			// caller's stack slots
			between |= in.callDefs
			continue
		}
		switch {
		case e.ctl != actNormal, !e.stackOK, in.mn == "CALL", in.mn == "RST", in.mn == "RST.LIL", in.mn == "PEA":
			return 0, 0, false
		case in.mn == "EX" && len(in.ops) == 2 && in.ops[0] == "(SP)":
			return 0, 0, false
		case len(in.ops) == 2 && in.ops[1] == "SP":
			return 0, 0, false // ADD HL,SP and friends read SP
		case in.mn == "PUSH":
			depth++
		case in.mn == "POP":
			if depth == 0 {
				return k, between, true
			}
			depth--
		}
		if e.mayDef == arAll {
			return 0, 0, false
		}
		between |= e.mayDef
		if in.mn == "EX" || in.mn == "EXX" {
			between |= arAll &^ (arFC | arFO) // permutations: treat as writing
		}
	}
	return 0, 0, false
}

// adlByteCopy gives the two byte loads that copy pair x into pair y.
func adlByteCopy(x, y string) ([]string, bool) {
	px, okx := adlPairIndex[x]
	py, oky := adlPairIndex[y]
	if !okx || !oky || px == py {
		return nil, false
	}
	hi := map[int]string{apBC: "B", apDE: "D", apHL: "H", apIX: "IXH", apIY: "IYH"}
	lo := map[int]string{apBC: "C", apDE: "E", apHL: "L", apIX: "IXL", apIY: "IYL"}
	// H/L cannot be combined with an index half in one instruction, and
	// IX<->IY has no byte form.
	idx := func(p int) bool { return p == apIX || p == apIY }
	if idx(px) && (idx(py) || py == apHL) || idx(py) && px == apHL {
		return nil, false
	}
	return []string{"    LD " + hi[py] + ", " + hi[px], "    LD " + lo[py] + ", " + lo[px]}, true
}

// rawOperand returns operand k of the node's instruction as written in the
// source text (labels keep their case; adlInsn.ops is upper-cased).
func (n *adlNode) rawOperand(k int) string {
	code, _ := adlStripComment(n.raw)
	t := strings.TrimSpace(code)
	if j := strings.Index(t, ":"); j > 0 && !strings.ContainsAny(t[:j], " \t,()'\"") {
		t = strings.TrimSpace(t[j+1:])
	}
	f := strings.Fields(t)
	if len(f) == 0 {
		return ""
	}
	ops := adlSplitOperands(strings.TrimSpace(t[len(f[0]):]))
	if k >= len(ops) {
		return ""
	}
	return strings.TrimSpace(ops[k])
}

// adlRenameMn are the instructions whose B/C/D/E (and BC/DE) operands are
// interchangeable: the same encoding exists for either pair and nothing
// else in the instruction depends on which one is named. EX DE,HL, DJNZ,
// the block and port instructions are fixed to one pair and stay out.
var adlRenameMn = map[string]bool{
	"LD": true, "LEA": true, "ADD": true, "ADC": true, "SUB": true, "SBC": true, "AND": true, "OR": true,
	"XOR": true, "CP": true, "INC": true, "DEC": true, "MLT": true, "SLA": true, "SRA": true, "SRL": true,
	"RL": true, "RR": true, "RLC": true, "RRC": true, "BIT": true, "SET": true, "RES": true,
	"ADD.S": true, "ADC.S": true, "SBC.S": true, "LD.S": true, "INC.S": true, "DEC.S": true,
}

// adlScratchRename handles PUSH Y / ... / POP Y where the code in between
// uses Y as scratch (every read of Y there follows a write there) while
// another of BC/DE, Z, is neither read nor written in between and is dead
// after the POP: renaming Y to Z in between and dropping the PUSH/POP is
// exact (Y keeps its value; Z held nothing live; flags and the stack below
// are untouched, adlMatchingPop has excluded calls and SP-relative access).
// It returns the replacement text per node index.
func adlScratchRename(r *adlRegion, nodes []*adlNode, i, j int, outJ uint64, touched map[int]bool) (map[int]string, bool) {
	y := nodes[i].insn.ops[0]
	if y != "BC" && y != "DE" {
		return nil, false
	}
	z := "DE"
	if y == "DE" {
		z = "BC"
	}
	yAll, zAll := adlPairAll(adlPairIndex[y]), adlPairAll(adlPairIndex[z])
	if outJ&zAll != 0 {
		return nil, false
	}
	// ren renames y's operands to z's; zren holds z's operands (only its
	// keys are read: an operand naming z blocks the rename).
	ren := map[string]string{"BC": "DE", "B": "D", "C": "E", "(BC)": "(DE)"}
	zren := map[string]string{"DE": "", "D": "", "E": "", "(DE)": ""}
	if y == "DE" {
		ren = map[string]string{"DE": "BC", "D": "B", "E": "C", "(DE)": "(BC)"}
		zren = map[string]string{"BC": "", "B": "", "C": "", "(BC)": ""}
	}
	var defined uint64
	code := map[int]string{}
	for k := i + 1; k < j; k++ {
		n := nodes[k]
		if n.insn == nil {
			if n.label != "" || n.dir {
				return nil, false
			}
			// An upper-byte requirement left by a removed widening follows
			// the value it is about.
			if f := strings.Fields(n.marker); len(f) == 3 && f[0] == "@adluse" {
				switch f[1] {
				case y:
					code[k] = "    ; @adluse " + z + " " + f[2]
				case z:
					return nil, false
				}
			} else if n.marker != "" {
				return nil, false
			}
			continue
		}
		if n.marker != "" {
			return nil, false
		}
		if touched[k] {
			return nil, false
		}
		in, e := n.insn, r.effs[k]
		// Only instructions whose register operands are explicit and
		// interchangeable (EX and EXX permute pairs without naming them in
		// their effects); PUSH/POP of another pair keep the stack balanced.
		push := (in.mn == "PUSH" || in.mn == "POP") && len(in.ops) == 1 && in.ops[0] != y && in.ops[0] != z
		if !adlRenameMn[in.mn] && !push || e.ctl != actNormal || !e.stackOK {
			return nil, false
		}
		if (e.uses|e.mayDef)&zAll != 0 || e.uses&yAll&^defined != 0 {
			return nil, false
		}
		defined |= e.mustDef & yAll
		named := false
		ops := make([]string, len(in.ops))
		for o := range in.ops {
			ops[o] = n.rawOperand(o)
			if _, isZ := zren[in.ops[o]]; isZ {
				return nil, false
			}
			if s, ok := ren[in.ops[o]]; ok {
				ops[o] = s
				named = true
			} else if strings.Contains(in.ops[o], "BC") || strings.Contains(in.ops[o], "DE") {
				return nil, false // a pair inside an expression: not renamed
			}
		}
		if (e.uses|e.mayDef)&yAll != 0 && !named {
			return nil, false // an implicit use of the pair
		}
		if named {
			code[k] = "    " + strings.ToUpper(in.mn) + " " + strings.Join(ops, ", ")
		}
	}
	return code, true
}
