package z80asm

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/ez80emu"
)

// eZ80 instruction encoder.
//
// In both eZ80 modes (.ASSUME ADL=0 / ADL=1, or an eZ80 target) every real
// instruction is encoded from the eZ80 core's decode table
// (ez80emu.DecodeTable, testdata/decode_table.txt there): one form per legal
// opcode slot, with the UM0077 spelling as canonical mnemonic. The Z80 table
// in instruction_table.go is not used in these modes except to explain why a
// Z80 instruction is refused. Z80 targets never reach this file.
//
// Memory-mode suffixes follow UM0077 "Suffix Completion by the Assembler"
// (Table 11) and the per-instruction rules of Tables 14-20; see
// ez80SuffixClass and ez80ResolveSuffix.

// ez80Form is one legal eZ80 instruction (one decode-table slot).
type ez80Form struct {
	Page  string   // decode-table page: main, CB, ED, DD, FD, DDCB, FDCB
	Op    byte     // opcode within the page
	Text  string   // canonical UM0077 text, e.g. "LD BC,(IX+d)"
	Mn    string   // mnemonic, e.g. "LD"
	Ops   []string // operand templates, e.g. ["BC", "(IX+d)"]
	code  []byte   // page prefix bytes + opcode (DDCB: DD CB op; d is inserted before op)
	idxCB bool
	Class ez80SfxClass
}

// ez80SfxClass is the set of full suffixes an instruction accepts.
type ez80SfxClass int

const (
	ez80SfxNone ez80SfxClass = iota // no suffix (register-only, I/O, JR, DJNZ, ...)
	ez80SfxAll                      // .SIS .LIS .SIL .LIL
	ez80SfxJP                       // JP Mmn / JP cc,Mmn: .SIS and .LIL only (UM0077 Table 15)
	ez80SfxRet                      // RET, RET cc, RETI, RETN: .LIS and .LIL only (Tables 18-20)
)

func (c ez80SfxClass) allows(s byte) bool {
	switch c {
	case ez80SfxAll:
		return s != 0
	case ez80SfxJP:
		return s == ADLSuffixSIS || s == ADLSuffixLIL
	case ez80SfxRet:
		return s == ADLSuffixLIS || s == ADLSuffixLIL
	}
	return false
}

var (
	ez80Forms     map[string][]*ez80Form // by mnemonic
	ez80FormList  []*ez80Form            // in decode-table order
	ez80Dupes     []string               // canonical texts produced by more than one slot
	ez80TableLine = regexp.MustCompile(`^(main|CB|ED|DD/FD|DDCB/FDCB)\s+([0-9A-F]{2})\s+(.*?)\s*(\||$)`)
	ez80IXIY      = strings.NewReplacer("IX", "IY", "IY", "IX")
)

func init() {
	ez80Forms = map[string][]*ez80Form{}
	seen := map[string]bool{}
	for _, l := range strings.Split(ez80emu.DecodeTable(), "\n") {
		m := ez80TableLine.FindStringSubmatch(l)
		if m == nil || !strings.Contains(l, "|") {
			continue // TRAP, prefix and suffix slots
		}
		op64, _ := strconv.ParseUint(m[2], 16, 8)
		op := byte(op64)
		text := m[3]
		var variants []struct {
			page, text string
			code       []byte
			idxCB      bool
		}
		add := func(page, text string, idxCB bool, code ...byte) {
			variants = append(variants, struct {
				page, text string
				code       []byte
				idxCB      bool
			}{page, text, code, idxCB})
		}
		switch m[1] {
		case "main":
			add("main", text, false, op)
		case "CB":
			add("CB", text, false, 0xCB, op)
		case "ED":
			add("ED", text, false, 0xED, op)
		case "DD/FD":
			add("DD", text, false, 0xDD, op)
			add("FD", ez80IXIY.Replace(text), false, 0xFD, op)
		case "DDCB/FDCB":
			add("DDCB", text, true, 0xDD, 0xCB, op)
			add("FDCB", ez80IXIY.Replace(text), true, 0xFD, 0xCB, op)
		}
		for _, v := range variants {
			f := &ez80Form{Page: v.page, Op: op, Text: v.text, code: v.code, idxCB: v.idxCB}
			if i := strings.IndexByte(v.text, ' '); i >= 0 {
				f.Mn = v.text[:i]
				f.Ops = strings.Split(v.text[i+1:], ",")
			} else {
				f.Mn = v.text
			}
			f.Class = ez80SuffixClass(f.Mn, f.Ops)
			if seen[f.Text] {
				ez80Dupes = append(ez80Dupes, f.Text)
				continue
			}
			seen[f.Text] = true
			ez80Forms[f.Mn] = append(ez80Forms[f.Mn], f)
			ez80FormList = append(ez80FormList, f)
		}
	}
	sort.Strings(ez80Dupes)
}

var ez80BlockOps = map[string]bool{
	"LDI": true, "LDD": true, "LDIR": true, "LDDR": true, "CPI": true, "CPD": true, "CPIR": true, "CPDR": true,
	"INI": true, "IND": true, "INIR": true, "INDR": true, "OUTI": true, "OUTD": true, "OTIR": true, "OTDR": true,
	"INI2": true, "IND2": true, "INI2R": true, "IND2R": true, "INIM": true, "INDM": true, "INIMR": true, "INDMR": true,
	"INIRX": true, "INDRX": true, "OUTI2": true, "OUTD2": true, "OTI2R": true, "OTD2R": true,
	"OTIM": true, "OTDM": true, "OTIMR": true, "OTDMR": true, "OTIRX": true, "OTDRX": true,
}

var ez80WideRegs = map[string]bool{"BC": true, "DE": true, "HL": true, "SP": true, "IX": true, "IY": true, "AF": true}

// ez80SuffixClass decides which suffixes an instruction takes. The rule
// follows the UM0077 instruction pages: an instruction takes a suffix when
// its operation depends on the data width (16/24-bit registers, memory
// addresses with or without MBASE, block transfers) or the instruction-stream
// width (Mmn), and control transfers take the subsets of Tables 14-20.
// TestEZ80SuffixClassMatchesUM0077 checks it against the transcribed
// attribute rows (ez80emu/testdata/um0077_rows*.tsv).
func ez80SuffixClass(mn string, ops []string) ez80SfxClass {
	switch mn {
	case "IN", "OUT", "IN0", "OUT0", "TSTIO", "JR", "DJNZ", "RLD", "RRD":
		return ez80SfxNone
	case "RET", "RETI", "RETN":
		return ez80SfxRet
	case "CALL", "RST":
		return ez80SfxAll
	case "JP":
		if strings.HasPrefix(ops[len(ops)-1], "(") {
			return ez80SfxAll // JP (HL), JP (IX), JP (IY): Table 16
		}
		return ez80SfxJP
	case "EX":
		if ops[0] == "(SP)" {
			return ez80SfxAll
		}
		return ez80SfxNone // EX DE,HL and EX AF,AF'
	case "MLT":
		if ops[0] == "SP" {
			return ez80SfxAll
		}
		return ez80SfxNone
	case "LD":
		if (ops[0] == "I" && ops[1] == "HL") || (ops[0] == "HL" && ops[1] == "I") {
			return ez80SfxNone
		}
	}
	if ez80BlockOps[mn] {
		return ez80SfxAll
	}
	for _, o := range ops {
		if strings.HasPrefix(o, "(") || ez80WideRegs[o] || o == "Mmn" || strings.HasSuffix(o, "+d") {
			return ez80SfxAll
		}
	}
	return ez80SfxNone
}

// ez80ParseSuffix splits "LD.LIL" into "LD" and the suffix text "LIL".
func ez80ParseSuffix(mnemonic string) (base, sfx string) {
	if i := strings.IndexByte(mnemonic, '.'); i > 0 {
		return strings.ToUpper(mnemonic[:i]), strings.ToUpper(mnemonic[i+1:])
	}
	return strings.ToUpper(mnemonic), ""
}

// ez80ResolveSuffix completes a written suffix to the full suffix byte
// (UM0077 Table 11, "Opcode Suffix Completion by the Assembler"):
//
//	written  ADL=0  ADL=1
//	.S       .SIS   .SIL
//	.L       .LIS   .LIL
//	.IS      .SIS   .LIS
//	.IL      .SIL   .LIL
//	.SIS .LIS .SIL .LIL: as written
func ez80ResolveSuffix(sfx string, adl bool) (byte, bool) {
	full := map[string]byte{"SIS": ADLSuffixSIS, "LIS": ADLSuffixLIS, "SIL": ADLSuffixSIL, "LIL": ADLSuffixLIL}
	if b, ok := full[sfx]; ok {
		return b, true
	}
	pick := func(z80, adlMode byte) (byte, bool) {
		if adl {
			return adlMode, true
		}
		return z80, true
	}
	switch sfx {
	case "S":
		return pick(ADLSuffixSIS, ADLSuffixSIL)
	case "L":
		return pick(ADLSuffixLIS, ADLSuffixLIL)
	case "IS":
		return pick(ADLSuffixSIS, ADLSuffixLIS)
	case "IL":
		return pick(ADLSuffixSIL, ADLSuffixLIL)
	}
	return 0, false
}

func ez80SuffixName(b byte) string {
	return map[byte]string{ADLSuffixSIS: ".SIS", ADLSuffixLIS: ".LIS", ADLSuffixSIL: ".SIL", ADLSuffixLIL: ".LIL"}[b]
}

// ez80 operand templates.
type ez80Kind int

const (
	ez80KReg  ez80Kind = iota // exact register / fixed operand text
	ez80KN                    // n: 8-bit immediate
	ez80KW                    // Mmn: 16/24-bit immediate or address
	ez80KRel                  // d of JR/DJNZ: relative target
	ez80KPort                 // (n): 8-bit port / IN0 / OUT0
	ez80KIndW                 // (Mmn): memory address
	ez80KIdx                  // (IX+d) / (IY+d)
	ez80KLea                  // IX+d / IY+d (LEA, PEA)
	ez80KLit                  // fixed number: IM 0, BIT 3, RST 08h
)

var ez80LitRe = regexp.MustCompile(`^[0-9][0-9A-F]*h?$`)

func ez80TemplateKind(t string) (ez80Kind, int) {
	switch t {
	case "n":
		return ez80KN, 0
	case "Mmn":
		return ez80KW, 0
	case "d":
		return ez80KRel, 0
	case "(n)":
		return ez80KPort, 0
	case "(Mmn)":
		return ez80KIndW, 0
	case "(IX+d)", "(IY+d)":
		return ez80KIdx, 0
	case "IX+d", "IY+d":
		return ez80KLea, 0
	}
	if ez80LitRe.MatchString(t) {
		if strings.HasSuffix(t, "h") { // RST 00h .. 38h
			v, _ := strconv.ParseUint(t[:len(t)-1], 16, 8)
			return ez80KLit, int(v)
		}
		v, _ := strconv.Atoi(t)
		return ez80KLit, v
	}
	return ez80KReg, 0
}

var ez80RegNames = map[string]bool{
	"A": true, "B": true, "C": true, "D": true, "E": true, "H": true, "L": true, "F": true,
	"I": true, "R": true, "MB": true, "IXH": true, "IXL": true, "IYH": true, "IYL": true,
	"BC": true, "DE": true, "HL": true, "SP": true, "AF": true, "AF'": true, "IX": true, "IY": true,
}

// ez80SrcOp is a source operand, classified once.
type ez80SrcOp struct {
	raw   string // trimmed source text (brackets normalised)
	canon string // upper case, spaces removed
	paren bool   // whole operand is one parenthesised group
	inner string // contents of the group
	idx   string // IX or IY when the operand (or the group) is IX/IY[+-expr]
	disp  string // displacement expression after IX/IY ("" = 0)
}

func ez80ClassifyOp(s string) ez80SrcOp {
	s = normalizeBrackets(strings.TrimSpace(s))
	o := ez80SrcOp{raw: s, canon: strings.ToUpper(strings.ReplaceAll(s, " ", ""))}
	body := s
	if inner, ok := stripGroup(s); ok {
		o.paren, o.inner, body = true, strings.TrimSpace(inner), strings.TrimSpace(inner)
	}
	ub := strings.ToUpper(body)
	if len(ub) >= 2 && (ub[:2] == "IX" || ub[:2] == "IY") {
		rest := strings.TrimSpace(body[2:])
		if rest == "" || rest[0] == '+' || rest[0] == '-' {
			o.idx, o.disp = ub[:2], rest
		}
	}
	return o
}

func (o ez80SrcOp) isExpr() bool {
	return !o.paren && o.idx == "" && !ez80RegNames[o.canon] && o.raw != ""
}

func (o ez80SrcOp) isIndExpr() bool {
	return o.paren && o.idx == "" && !ez80RegNames[strings.ToUpper(strings.ReplaceAll(o.inner, " ", ""))]
}

// ez80Values holds the evaluated operands of one instruction.
type ez80Values struct {
	n, w, rel, d          int
	hasN, hasW, hasRel    bool
	hasD, portN, wantByte bool
}

type ez80Mismatch struct{ lit string } // a literal (bit number, IM mode, RST target) did not match

// ez80Aliases rewrites accepted alternative spellings to the canonical
// operand list: the one-operand ALU forms (SUB B = SUB A,B; TST n = TST A,n).
func ez80Aliases(mn string, ops []string) []string {
	switch mn {
	case "ADD", "ADC", "SUB", "SBC", "AND", "XOR", "OR", "CP", "TST":
		if len(ops) == 1 {
			return []string{"A", ops[0]}
		}
	}
	return ops
}

// encodeEZ80 encodes one instruction in an eZ80 mode.
func (a *Assembler) encodeEZ80(line *Line) ([]byte, error) {
	mn, sfxText := ez80ParseSuffix(line.Mnemonic)
	text := ez80SourceText(mn, sfxText, line.Operands)
	var sfx byte
	if sfxText != "" {
		var ok bool
		if sfx, ok = ez80ResolveSuffix(sfxText, a.IsADLMode()); !ok {
			return nil, fmt.Errorf("%s: unknown suffix .%s (eZ80 suffixes: .S .L .IS .IL .SIS .LIS .SIL .LIL)", text, sfxText)
		}
	}
	raw := ez80Aliases(mn, line.Operands)
	ops := make([]ez80SrcOp, len(raw))
	for i, s := range raw {
		ops[i] = ez80ClassifyOp(s)
	}
	var litMiss *ez80Mismatch
	for _, f := range ez80Forms[mn] {
		vals, ok, miss, err := a.ez80Match(f, ops)
		if miss != nil && litMiss == nil {
			litMiss = miss
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", text, err)
		}
		if !ok {
			continue
		}
		return a.ez80Emit(f, vals, sfx, sfxText, line, text)
	}
	if litMiss != nil {
		return nil, fmt.Errorf("%s: operand is not one of the values the eZ80 encodes (%s)", text, litMiss.lit)
	}
	return nil, a.ez80Refusal(line, mn, text)
}

func ez80SourceText(mn, sfx string, ops []string) string {
	s := mn
	if sfx != "" {
		s += "." + sfx
	}
	if len(ops) > 0 {
		s += " " + strings.Join(ops, ",")
	}
	return s
}

// ez80Match checks the operand shapes of form f, then evaluates the values.
// A shape match with a bad value is an error (err); a literal operand with a
// different value is no match (miss).
func (a *Assembler) ez80Match(f *ez80Form, ops []ez80SrcOp) (ez80Values, bool, *ez80Mismatch, error) {
	var v ez80Values
	if len(ops) != len(f.Ops) {
		return v, false, nil, nil
	}
	for i, t := range f.Ops {
		o := ops[i]
		k, _ := ez80TemplateKind(t)
		ok := false
		switch k {
		case ez80KReg:
			ok = o.canon == t ||
				(t == "AF'" && o.canon == "AF") ||
				(t == "(BC)" && o.canon == "(C)" && (f.Mn == "IN" || f.Mn == "OUT"))
		case ez80KN, ez80KW, ez80KRel, ez80KLit:
			ok = o.isExpr()
		case ez80KPort, ez80KIndW:
			ok = o.isIndExpr()
		case ez80KIdx:
			ok = o.paren && o.idx == t[1:3]
		case ez80KLea:
			ok = !o.paren && o.idx == t[0:2]
		}
		if !ok {
			return v, false, nil, nil
		}
	}
	for i, t := range f.Ops {
		o := ops[i]
		k, lit := ez80TemplateKind(t)
		switch k {
		case ez80KLit:
			x, err := a.EvaluateExpression(o.raw)
			if err != nil {
				return v, false, nil, err
			}
			if x != lit {
				return v, false, &ez80Mismatch{ez80LitChoices(f)}, nil
			}
		case ez80KN:
			x, err := a.EvaluateExpression(o.raw)
			if err != nil {
				return v, false, nil, err
			}
			v.n, v.hasN = x, true
		case ez80KPort:
			x, err := a.EvaluateExpression(o.inner)
			if err != nil {
				return v, false, nil, err
			}
			v.n, v.hasN, v.portN = x, true, true
		case ez80KW:
			x, err := a.EvaluateExpression(o.raw)
			if err != nil {
				return v, false, nil, err
			}
			v.w, v.hasW = x, true
		case ez80KIndW:
			x, err := a.EvaluateExpression(o.inner)
			if err != nil {
				return v, false, nil, err
			}
			v.w, v.hasW = x, true
		case ez80KRel:
			x, err := a.EvaluateExpression(o.raw)
			if err != nil {
				return v, false, nil, err
			}
			v.rel, v.hasRel = x, true
		case ez80KIdx, ez80KLea:
			d := 0
			if o.disp != "" {
				x, err := a.EvaluateExpression("0" + o.disp)
				if err != nil {
					return v, false, nil, err
				}
				d = x
			}
			v.d, v.hasD = d, true
		}
	}
	return v, true, nil, nil
}

// ez80LitChoices lists the fixed values (bit numbers, IM modes, RST
// targets) the forms of f's mnemonic accept, for the error message.
func ez80LitChoices(f *ez80Form) string {
	var vals []string
	seen := map[string]bool{}
	for _, g := range ez80Forms[f.Mn] {
		for _, t := range g.Ops {
			if k, _ := ez80TemplateKind(t); k == ez80KLit && !seen[t] {
				seen[t] = true
				vals = append(vals, t)
			}
		}
	}
	return f.Mn + " accepts " + strings.Join(vals, ", ")
}

func (a *Assembler) ez80Emit(f *ez80Form, v ez80Values, sfx byte, sfxText string, line *Line, text string) ([]byte, error) {
	if sfx != 0 && !f.Class.allows(sfx) {
		return nil, ez80SuffixError(f, sfx, sfxText, a.IsADLMode())
	}
	var out []byte
	if sfx != 0 {
		out = append(out, sfx)
	}
	if v.hasD && (v.d < -128 || v.d > 127) {
		return nil, fmt.Errorf("%s: index displacement %d is outside -128..127", text, v.d)
	}
	if f.idxCB {
		out = append(out, f.code[0], f.code[1], byte(v.d), f.code[2])
		return out, nil
	}
	out = append(out, f.code...)
	if v.hasD {
		out = append(out, byte(v.d))
	}
	if v.hasN {
		if v.portN && (v.n < 0 || v.n > 0xFF) {
			return nil, fmt.Errorf("%s: port %d is outside 0..255", text, v.n)
		}
		if v.n < -128 || v.n > 0xFF {
			return nil, fmt.Errorf("%s: immediate %d does not fit the 8-bit operand (-128..255)", text, v.n)
		}
		out = append(out, byte(v.n))
	}
	if v.hasW {
		long := a.IsADLMode()
		if sfx != 0 {
			long = sfx == ADLSuffixSIL || sfx == ADLSuffixLIL
		}
		if long {
			if v.w < -0x800000 || v.w > 0xFFFFFF {
				return nil, fmt.Errorf("%s: value $%X does not fit the 24-bit operand", text, v.w)
			}
			out = append(out, byte(v.w), byte(v.w>>8), byte(v.w>>16))
		} else {
			if v.w < -0x8000 || v.w > 0xFFFF {
				why := "ADL=0"
				if sfx != 0 {
					why = ez80SuffixName(sfx)
				}
				return nil, fmt.Errorf("%s: value $%X does not fit the 16-bit operand (%s fetches 2 bytes; a 24-bit address needs .IL or ADL=1)", text, v.w&0xFFFFFF, why)
			}
			out = append(out, byte(v.w), byte(v.w>>8))
		}
	}
	if v.hasRel {
		return a.ez80Relative(f, v.rel, out, line, text)
	}
	return out, nil
}

// jrsStickyPass is the first pass whose long JRS decisions are final.
// Earlier passes decide freely, so layouts that converged before are kept
// byte for byte.
const jrsStickyPass = 5

// ez80Relative encodes JR/DJNZ. A JR expanded from the JRS pseudo
// instruction becomes JP when the target is out of range (or always with
// --Ospeed), exactly as in Z80 mode; a written JR or DJNZ out of range is an
// error.
func (a *Assembler) ez80Relative(f *ez80Form, target int, out []byte, line *Line, text string) ([]byte, error) {
	offset := target - (a.currentAddr + len(out) + 1)
	inRange := offset >= -128 && offset <= 127
	if line.FromJRS && f.Mn == "JR" {
		cond := ""
		if len(f.Ops) == 2 {
			cond = f.Ops[0] + ","
		}
		// JR and JP decisions taken from the previous pass's layout can
		// oscillate (one jump growing brings another into range, which
		// shrinks and pushes the first out again). From jrsStickyPass on a
		// jump that was long stays long, so the layout only grows.
		if a.pass >= jrsStickyPass && !inRange {
			if a.jrsLong == nil {
				a.jrsLong = map[*Line]bool{}
			}
			a.jrsLong[line] = true
		}
		if a.OptMode == OptSpeed || (a.pass >= 2 && !inRange) || a.jrsLong[line] {
			jp := ez80Forms["JP"]
			for _, g := range jp {
				if g.Text == "JP "+cond+"Mmn" {
					return a.ez80Emit(g, ez80Values{w: target, hasW: true}, 0, "", line, text)
				}
			}
		}
		if !inRange {
			offset = 0 // pass 1: optimistic JR, the next pass decides
		}
		return append(out, byte(offset)), nil
	}
	if a.pass >= 2 && !inRange {
		return nil, fmt.Errorf("%s: relative jump out of range (offset %d, allowed -128..127; use JP)", text, offset)
	}
	return append(out, byte(offset)), nil
}

func ez80SuffixError(f *ez80Form, sfx byte, written string, adl bool) error {
	mode := "ADL=0"
	if adl {
		mode = "ADL=1"
	}
	full := ez80SuffixName(sfx)
	how := ""
	if "."+written != full {
		how = fmt.Sprintf(" (.%s completes to %s in %s)", written, full, mode)
	}
	switch f.Class {
	case ez80SfxNone:
		return fmt.Errorf("%s takes no memory-mode suffix: UM0077 lists no suffixed form of it", f.Text)
	case ez80SfxJP:
		return fmt.Errorf("%s%s is an illegal suffix for %s: UM0077 Table 15 allows only .SIS and .LIL", full, how, f.Text)
	case ez80SfxRet:
		return fmt.Errorf("%s%s is an illegal suffix for %s: UM0077 Tables 18-20 allow only .L (.LIS, .LIL)", full, how, f.Text)
	}
	return fmt.Errorf("suffix %s not allowed on %s", full, f.Text)
}

// ez80Refusal explains why an instruction has no eZ80 encoding. When the
// Z80 table encodes it, the Z80 bytes are decoded with the eZ80 core's
// decode table: an empty slot means the eZ80 traps on it (SLL, undocumented
// ED and DD CB forms), a main-page 40/49/52/5B means it is a suffix
// (LD B,B / LD C,C / LD D,D / LD E,E).
func (a *Assembler) ez80Refusal(line *Line, mn, text string) error {
	z80 := a.encodeAsZ80(&Line{Number: line.Number, Mnemonic: mn, Operands: line.Operands})
	if len(z80) > 0 {
		hex := fmt.Sprintf("% X", z80)
		if len(z80) == 1 && (z80[0] == 0x40 || z80[0] == 0x49 || z80[0] == 0x52 || z80[0] == 0x5B) {
			return fmt.Errorf("%s is not an eZ80 instruction: its Z80 opcode %s is the eZ80 %s suffix (UM0077 Table 13)", text, hex, ez80SuffixName(z80[0]))
		}
		read := func(addr uint32) byte {
			if int(addr) < len(z80) {
				return z80[addr]
			}
			return 0
		}
		if dec := ez80emu.Mnemonic(read, 0); dec == "TRAP" {
			return fmt.Errorf("%s is not an eZ80 instruction: the eZ80 traps on its Z80 encoding %s (no UM0077 instruction has this opcode)", text, hex)
		} else {
			return fmt.Errorf("%s: not accepted in eZ80 mode; the eZ80 spelling of %s is %s", text, hex, dec)
		}
	}
	if len(ez80Forms[mn]) == 0 {
		return fmt.Errorf("unknown eZ80 instruction: %s", text)
	}
	var forms []string
	for _, f := range ez80Forms[mn] {
		forms = append(forms, f.Text)
	}
	if len(forms) > 6 {
		forms = append(forms[:6], "...")
	}
	return fmt.Errorf("%s: no eZ80 encoding for these operands (forms: %s)", text, strings.Join(forms, "; "))
}

// encodeAsZ80 runs the Z80 table on a line (no suffix), for diagnostics only.
func (a *Assembler) encodeAsZ80(line *Line) []byte {
	saved, savedSfx := a.CPUMode, a.instructionSuffix
	a.CPUMode, a.instructionSuffix = CPUModeZ80, ADLSuffixNone
	defer func() { a.CPUMode, a.instructionSuffix = saved, savedSfx }()
	b, err := a.encodeInstructionTable(line)
	if err != nil {
		return nil
	}
	return b
}
