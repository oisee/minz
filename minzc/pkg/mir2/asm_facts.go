package mir2

import (
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// AsmFacts is what an inline-asm template says about itself, read with the
// z80effects tables. The facts are lexical: they describe the instructions of
// the template, not code it calls.
//
//   - Writes: the registers the template's own instructions change. For a
//     straight-line template (no labels, no jumps) a POP rr that pops the slot
//     of a PUSH rr made while rr was still unwritten restores rr, so balanced
//     saves do not count. With control flow the union of every instruction's
//     writes is kept (any path writes a subset of it).
//   - Known: every instruction other than a call has known effects.
//   - Calls: labels named by CALL/JP/JR/DJNZ that the template does not define
//     (module functions or other symbols; the caller decides which).
//   - External: RST, or CALL/JP to a numeric address: code outside the module
//     whose register effects the tables do not know.
//   - Opaque: an indirect jump or call, data, or an instruction the tables do
//     not know. Nothing about the template can be relied on.
//   - SP: the template reads or moves SP other than by balanced PUSH/POP.
//   - Returns: the template contains a RET form (it leaves the function).
//   - Flow: the template defines labels or jumps.
type AsmFacts struct {
	Writes   z80effects.Registers
	Known    bool
	Calls    []string
	External bool
	Opaque   bool
	SP       bool
	Returns  bool
	Flow     bool
	Insns    []string // the instructions, upper-cased mnemonic, labels removed
}

// EffectiveClobbers is the register-class set an inline-asm block can
// change: the derived write set when the template can be analysed (it is never
// larger than a correct declaration, and it is right where a declaration is
// wrong; see UndeclaredAsmWrites), otherwise the declared set.
func (a *AsmExtra) EffectiveClobbers() ClassSet {
	if a == nil {
		return 0
	}
	if facts := AnalyzeAsm(a.Template); facts.Analysable() && !facts.Returns {
		// The text's writes, plus the delay(N) builtin's declared registers.
		return Z80WrittenClasses(facts.Writes | a.DeclaredWrites)
	}
	return a.Clobbers
}

// EffectiveWrites is the physical register set behind EffectiveClobbers when
// the template can be analysed (the same text writes plus the delay(N)
// builtin's declared registers); ok is false when only the declared class set
// is known. The allocator excludes exactly the homes these registers make up,
// instead of every home a written register's classes could also use.
func (a *AsmExtra) EffectiveWrites() (writes z80effects.Registers, ok bool) {
	if a == nil {
		return 0, false
	}
	if facts := AnalyzeAsm(a.Template); facts.Analysable() && !facts.Returns {
		return facts.Writes | a.DeclaredWrites, true
	}
	return 0, false
}

// Analysable reports whether Writes is the complete register effect of the
// template: nothing it runs is outside its text, and SP comes back unchanged.
func (a AsmFacts) Analysable() bool {
	return a.Known && !a.Opaque && !a.External && len(a.Calls) == 0 && !a.SP
}

// asmMainAndAlt are the registers an asm write set is expressed in.
const asmMainAndAlt = z80effects.A | z80effects.F | z80effects.BC | z80effects.DE | z80effects.HL | z80effects.IX | z80effects.IY |
	z80effects.I | z80effects.R | z80effects.AFAlt | z80effects.BCAlt | z80effects.DEAlt | z80effects.HLAlt

// AnalyzeAsm reads an inline-asm template (lines separated by '\n' or '/').
func AnalyzeAsm(template string) AsmFacts {
	facts := AsmFacts{Known: true}
	type line struct {
		op, operands string
	}
	var lines []line
	local := map[string]bool{}
	for _, raw := range strings.Split(strings.ReplaceAll(template, "/", "\n"), "\n") {
		code := strings.TrimSpace(strings.SplitN(raw, ";", 2)[0])
		for {
			colon := strings.IndexByte(code, ':')
			if colon < 0 {
				break
			}
			name := strings.TrimSpace(code[:colon])
			if name == "" || strings.ContainsAny(name, " \t(),'") {
				break
			}
			local[name] = true
			facts.Flow = true
			code = strings.TrimSpace(code[colon+1:])
		}
		if code == "" {
			continue
		}
		mnemonic := strings.Fields(code)[0]
		lines = append(lines, line{op: strings.ToUpper(mnemonic), operands: strings.TrimSpace(code[len(mnemonic):])})
	}
	numeric := func(s string) bool {
		if s == "" {
			return false
		}
		c := s[0]
		return c == '$' || c == '#' || c >= '0' && c <= '9' || c == '-' || c == '+'
	}
	type save struct {
		reg   z80effects.Registers
		clean bool
	}
	var stack []save
	depth := 0
	var dirty, written z80effects.Registers
	for _, l := range lines {
		facts.Insns = append(facts.Insns, strings.TrimSpace(l.op+" "+l.operands))
		op := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(l.op, ".LIL"), ".SIS"), ".S")
		switch op {
		case "RST":
			facts.External = true
			continue
		case "CALL", "JP", "JR", "DJNZ":
			args := strings.Split(l.operands, ",")
			target := strings.TrimSpace(args[len(args)-1])
			switch {
			case strings.HasPrefix(target, "("):
				facts.Opaque = true // JP (HL)/(IX)/(IY): any code
			case local[target]:
				facts.Flow = true
				if op == "CALL" {
					facts.Opaque = true // a call into its own text: stack bookkeeping not modelled
				}
			case numeric(target):
				facts.External = true
			default:
				facts.Calls = append(facts.Calls, target)
			}
			if op != "CALL" {
				facts.Flow = true
			}
			if op == "DJNZ" {
				written |= z80effects.B
			}
			continue
		}
		e := z80effects.Instruction(l.op + " " + l.operands)
		if !e.Known {
			facts.Opaque = true
			facts.Known = false
			continue
		}
		if e.Flow == z80effects.Return {
			// Leaves the function: the caller's return address is the slot.
			facts.Returns = true
			if e.Conditional {
				facts.Flow = true
			}
			if depth != 0 || op != "RET" {
				facts.SP = true // RETI/RETN or a return with pushed bytes
			}
			continue
		}
		if e.Flow == z80effects.Jump || e.Flow == z80effects.ConditionalJump {
			facts.Flow = true
		}
		w := e.Writes & asmMainAndAlt
		switch {
		case op == "PUSH":
			r := z80effects.Register(l.operands)
			stack = append(stack, save{reg: r, clean: r != 0 && dirty&r == 0})
			depth += 2
			continue
		case op == "POP":
			r := z80effects.Register(l.operands)
			depth -= 2
			if depth < 0 {
				facts.SP = true
			}
			if n := len(stack); n > 0 {
				top := stack[n-1]
				stack = stack[:n-1]
				if top.reg == r && top.clean {
					dirty &^= r // restored to its value before the PUSH
					written |= r
					continue
				}
			}
			dirty |= w
			written |= w
			continue
		case op == "EX" && strings.Contains(strings.ToUpper(l.operands), "(SP)"):
			// Swaps with the slot at SP: only safe on a slot this text pushed.
			if depth < 2 {
				facts.SP = true
			}
			if n := len(stack); n > 0 {
				stack[n-1].clean = false
			}
		case e.Writes&z80effects.SP != 0 || e.ReplacesSP || e.StackDelta != 0 || e.Reads&z80effects.SP != 0:
			facts.SP = true
		}
		dirty |= w
		written |= w
	}
	if depth != 0 {
		facts.SP = true
	}
	if facts.Flow {
		facts.Writes = written // no netting across paths
	} else {
		facts.Writes = dirty
	}
	return facts
}

// UndeclaredAsmWrites returns the registers an asm template's own
// instructions change that its explicit clobber list (and its (ret REG)
// result) do not name, spelled as a sorted list; nil when the declaration
// covers them or when the text cannot be analysed (unknown instructions or
// data: the declaration stays the contract). Calls and RST are outside the
// text and are not checked. Unknown register names in the list are returned
// with a '?' prefix.
func UndeclaredAsmWrites(template string, declared []string, ret string) []string {
	facts := AnalyzeAsm(template)
	if !facts.Known {
		return nil
	}
	var allowed z80effects.Registers
	var out []string
	for _, name := range append(append([]string(nil), declared...), ret) {
		if name == "" {
			continue
		}
		r := z80effects.Register(name)
		if r == 0 {
			out = append(out, "?"+name)
		}
		allowed |= r
	}
	extra := facts.Writes &^ allowed
	for _, n := range []struct {
		name string
		r    z80effects.Registers
	}{{"A", z80effects.A}, {"F", z80effects.F}, {"B", z80effects.B}, {"C", z80effects.C}, {"D", z80effects.D}, {"E", z80effects.E},
		{"H", z80effects.H}, {"L", z80effects.L}, {"IXH", z80effects.IXH}, {"IXL", z80effects.IXL}, {"IYH", z80effects.IYH}, {"IYL", z80effects.IYL},
		{"I", z80effects.I}, {"R", z80effects.R}, {"AF'", z80effects.AFAlt}, {"BC'", z80effects.BCAlt}, {"DE'", z80effects.DEAlt}, {"HL'", z80effects.HLAlt}} {
		if extra&n.r != 0 {
			out = append(out, n.name)
			extra &^= n.r
		}
	}
	return out
}

// Z80WrittenClasses projects physical register writes onto allocator classes.
// A write to a byte also invalidates aliases allocated as pairs or hard pins.
func Z80WrittenClasses(writes z80effects.Registers) ClassSet {
	var classes ClassSet
	add := func(mask z80effects.Registers, values ...RegClass) {
		if writes&mask != 0 {
			for _, class := range values {
				classes.Add(class)
			}
		}
	}
	add(z80effects.A, ClassAcc, ClassGeneral)
	add(z80effects.B, ClassCounter, ClassGeneral, ClassPair, ClassDWord)
	add(z80effects.C, ClassRegC, ClassGeneral, ClassPair, ClassDWord)
	add(z80effects.D, ClassRegD, ClassGeneral, ClassIndex, ClassPair, ClassDWord)
	add(z80effects.E, ClassRegE, ClassGeneral, ClassIndex, ClassPair, ClassDWord)
	add(z80effects.H, ClassRegH, ClassGeneral, ClassPointer, ClassPair, ClassDWord)
	add(z80effects.L, ClassRegL, ClassGeneral, ClassPointer, ClassPair, ClassDWord)
	add(z80effects.IX, ClassIX, ClassIXY8, ClassRegIXH, ClassRegIXL, ClassGeneral, ClassPair)
	add(z80effects.IY, ClassIY, ClassIXY8, ClassRegIYH, ClassRegIYL, ClassGeneral, ClassPair)
	add(z80effects.F, ClassFlag)
	add(z80effects.SP, ClassStack)
	add(z80effects.BCAlt|z80effects.DEAlt|z80effects.HLAlt, ClassShadow, ClassDWord)
	add(z80effects.AFAlt, ClassAccShadow)
	return classes
}
