package wcet

import (
	"fmt"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/z80asm"
	"github.com/minz/minzc/pkg/z80effects"
)

// SP-as-data check (mza --check-sp-data, docs/SP_Data_Check.md).
//
// A Z80 program may point SP at a table and POP it, or at a buffer and PUSH
// into it. An interrupt accepted meanwhile pushes PC below SP and destroys
// two bytes of the data. The check is a forward dataflow over the
// instruction-level control-flow graph, per entry, of two facts per program
// point: whether a maskable interrupt may be accepted (IFF1 off / on /
// unknown, plus the one-instruction delay after EI) and whether SP may point
// at data rather than at a stack.
//
// SP becomes data when it is loaded (LD SP,nn / HL / IX / IY / (nn)) while
// the old stack pointer is saved: in a memory cell (LD (nn),SP, or
// LD (nn),rr of a register holding it) or in a register (LD rr,0 / ADD rr,SP
// for HL, IX, IY; EX DE,HL moves it to DE and back). It is a stack again when
// SP is reloaded from that save: LD SP,(nn) of a saved cell, LD SP,nn whose
// immediate is a saved cell (the self-modifying restore), LD SP,rr of a
// register holding the save. A load of SP with no save on the path is a stack
// setup. LD SP,rr of a register holding SP plus a constant (LD rr,n /
// ADD rr,SP) moves SP within whatever it points at (stack frames).

// SPReportVersion is the version of the JSON written by --check-sp-data.
const SPReportVersion = 1

// SPReport is the machine form of the check.
type SPReport struct {
	Version  int         `json:"version"`
	Target   string      `json:"target"`
	File     string      `json:"file"`
	Findings []SPFinding `json:"findings"`
	Summary  SPSummary   `json:"summary"`
}

// SPSummary counts the findings and lists where the analysis was blind.
type SPSummary struct {
	Entries     int           `json:"entries_analysed"`
	Windows     int           `json:"windows"`
	Findings    SPSeverities  `json:"findings_by_severity"`
	Untolerated SPSeverities  `json:"untolerated_by_severity"`
	Tolerated   int           `json:"tolerated"`
	GaveUp      []SPGaveUp    `json:"gave_up"`
	Assumptions []string      `json:"assumptions"`
	Entrypoints []SPEntryInfo `json:"entries"`
}

// SPSeverities counts findings per severity.
type SPSeverities struct {
	Error   int `json:"error"`
	Warning int `json:"warning"`
	Note    int `json:"note"`
}

// SPEntryInfo is one analysed entry and the interrupt state assumed there.
type SPEntryInfo struct {
	Name       string `json:"name"`
	Address    int    `json:"address"`
	Interrupts string `json:"interrupts"` // off, on, unknown
	Source     string `json:"source"`     // declared, callers, default
}

// SPPoint is one instruction.
type SPPoint struct {
	Line    int    `json:"line"`
	Address int    `json:"address"`
	Label   string `json:"label"`
	Text    string `json:"text"`
}

// SPRange is a run of consecutive instructions.
type SPRange struct {
	Start SPPoint `json:"start"`
	End   SPPoint `json:"end"`
}

// SPFinding is one finding. Kinds:
//
//   - interrupt-in-window: SP may be data and an interrupt may be accepted;
//   - ei-in-window: the same, caused by an EI executed while SP is data;
//   - call-in-window: CALL or RST while SP may be data (writes a return
//     address into the data);
//   - ret-in-window: RET while SP may be data (returns to a data word);
//   - annotation: a malformed or misplaced "@sp" annotation.
type SPFinding struct {
	Kind     string  `json:"kind"`
	Severity string  `json:"severity"` // error, warning, note
	Message  string  `json:"message"`
	Start    SPPoint `json:"start"`
	End      SPPoint `json:"end"`
	// Ranges are the runs of consecutive instructions before which an
	// interrupt may be accepted (interrupt findings only).
	Ranges []SPRange `json:"ranges,omitempty"`
	// OpenedBy is the instruction that made SP data; OpenedHow is "save"
	// (a load of SP after the old SP was saved) or "annotation".
	OpenedBy  *SPPoint `json:"opened_by,omitempty"`
	OpenedHow string   `json:"opened_how,omitempty"`
	// Interrupts lists why interrupts may be accepted.
	Interrupts []string `json:"interrupts,omitempty"`
	Entries    []string `json:"entries,omitempty"`
	// StackOps is what the window does with SP as a data pointer: pops,
	// pushes, both or none.
	StackOps       string `json:"stack_ops,omitempty"`
	Tolerated      bool   `json:"tolerated"`
	TolerateReason string `json:"tolerate_reason,omitempty"`
	GuardBytes     int    `json:"guard_bytes,omitempty"`
}

// SPGaveUp is a place where the analysis could not follow the program.
type SPGaveUp struct {
	Kind    string  `json:"kind"`
	At      SPPoint `json:"at"`
	Message string  `json:"message"`
}

// Failed reports whether the check fails: an untolerated error (or warning,
// when strict).
func (r *SPReport) Failed(strict bool) bool {
	return r.Summary.Untolerated.Error > 0 || (strict && r.Summary.Untolerated.Warning > 0)
}

// --- lattice ------------------------------------------------------------

type iffV uint8

const (
	iffBot iffV = iota
	iffOff
	iffOn
	iffUnk
)

type causeK uint8

const (
	cPass  causeK = iota // routine summaries: the caller's state, unchanged
	cEI                  // EI at pc
	cEntry               // unknown at the entry pc
	cCall                // unknown after a CALL at pc to code outside the image
	cRETI                // RETI/RETN at pc
	cAnnot               // "@sp entry ei" at entry pc
)

type cause struct {
	k  causeK
	pc int
}

func (c cause) less(d cause) bool {
	if c.k != d.k {
		return c.k < d.k
	}
	return c.pc < d.pc
}

type iffFact struct {
	v   iffV
	why cause
}

func (f iffFact) mayBeOn() bool { return f.v == iffOn || f.v == iffUnk }

func joinIFF(a, b iffFact) iffFact {
	switch {
	case a.v == iffBot:
		return b
	case b.v == iffBot:
		return a
	case a.v == b.v:
		if b.why.less(a.why) {
			return b
		}
		return a
	}
	out := iffFact{v: iffUnk}
	first := true
	for _, x := range []iffFact{a, b} {
		if x.v == iffOff {
			continue
		}
		if first || x.why.less(out.why) {
			out.why = x.why
			first = false
		}
	}
	return out
}

// Tracked 16-bit registers.
const (
	rHL uint8 = 1 << iota
	rDE
	rIX
	rIY
	rAll = rHL | rDE | rIX | rIY
)

var regNames = map[uint8]string{rHL: "HL", rDE: "DE", rIX: "IX", rIY: "IY"}

// spState is the fact before an instruction.
type spState struct {
	ok     bool
	iff    iffFact
	shadow bool // the previous instruction was EI: no interrupt before this one
	stack  bool // SP may be a real stack
	data   bool // SP may point at data
	origin int  // the instruction that made SP data (smallest, when several)
	cells  []int
	// saved: registers holding the saved stack pointer exactly; rel:
	// registers holding SP plus a constant; zero / konst: registers loaded
	// with 0 / with a constant.
	saved, rel, zero, konst uint8
}

func (s spState) cares() bool { return s.data || s.saved != 0 || len(s.cells) > 0 }

func joinState(a, b spState) spState {
	if !a.ok {
		return b
	}
	if !b.ok {
		return a
	}
	out := spState{ok: true, iff: joinIFF(a.iff, b.iff), shadow: a.shadow && b.shadow, stack: a.stack || b.stack, data: a.data || b.data}
	switch {
	case a.data && b.data:
		out.origin = min(a.origin, b.origin)
	case a.data:
		out.origin = a.origin
	case b.data:
		out.origin = b.origin
	}
	out.cells = unionInts(a.cells, b.cells)
	switch {
	case a.cares() && !b.cares():
		out.saved = a.saved
	case b.cares() && !a.cares():
		out.saved = b.saved
	default:
		out.saved = a.saved & b.saved
	}
	out.rel = a.rel & b.rel
	out.zero = a.zero & b.zero
	out.konst = a.konst & b.konst
	return out
}

func sameState(a, b spState) bool {
	if a.ok != b.ok || a.iff != b.iff || a.shadow != b.shadow || a.stack != b.stack || a.data != b.data || a.origin != b.origin ||
		a.saved != b.saved || a.rel != b.rel || a.zero != b.zero || a.konst != b.konst || len(a.cells) != len(b.cells) {
		return false
	}
	for i := range a.cells {
		if a.cells[i] != b.cells[i] {
			return false
		}
	}
	return true
}

func unionInts(a, b []int) []int {
	if len(b) == 0 {
		return a
	}
	if len(a) == 0 {
		return b
	}
	seen := map[int]bool{}
	var out []int
	for _, x := range append(append([]int(nil), a...), b...) {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	sort.Ints(out)
	return out
}

func hasInt(a []int, x int) bool {
	i := sort.SearchInts(a, x)
	return i < len(a) && a[i] == x
}

// spSum summarises a routine for its callers.
type spSum struct {
	returns bool
	out     [2]iffFact // interrupt state at return, for entry off and on
	data    bool       // SP may be data at a return (window left open)
	stack   bool       // SP may be a stack at a return
	origin  int
	cells   []int
	clob    uint8 // tracked registers the routine may write
}

func sameSum(a, b *spSum) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.returns == b.returns && a.out == b.out && a.data == b.data && a.stack == b.stack && a.origin == b.origin && a.clob == b.clob && fmt.Sprint(a.cells) == fmt.Sprint(b.cells)
}

// --- checker -------------------------------------------------------------

type spChecker struct {
	p      *Program
	r      *z80asm.Result
	marks  *spMarks
	sums   map[int]*spSum
	lines  map[int]z80asm.ListingLine
	names  map[int]string
	how    map[int]string // window origin -> "save" or "annotation"
	isCall map[int]bool   // routine entries (CALL targets, RST vectors with code)
}

// recorder collects observations in the final pass.
type recorder struct {
	entry    string
	gaveUp   map[string]SPGaveUp
	eiInData map[int]bool
}

func (c *spChecker) gaveUp(rec *recorder, kind string, pc int, format string, args ...any) {
	if rec == nil {
		return
	}
	key := fmt.Sprintf("%s@%d", kind, pc)
	if _, ok := rec.gaveUp[key]; ok {
		return
	}
	rec.gaveUp[key] = SPGaveUp{Kind: kind, At: c.point(pc), Message: fmt.Sprintf(format, args...)}
}

// effective applies the "@sp data" / "@sp stack" annotations at pc.
func (c *spChecker) effective(pc int, s spState) spState {
	if _, ok := c.marks.data[pc]; ok {
		s.data, s.stack, s.origin = true, false, pc
		c.how[pc] = "annotation"
	}
	if _, ok := c.marks.stack[pc]; ok {
		s.data, s.stack = false, true
	}
	return s
}

func trackedRegs(w z80effects.Registers) uint8 {
	var out uint8
	if w&z80effects.HL != 0 {
		out |= rHL
	}
	if w&z80effects.DE != 0 {
		out |= rDE
	}
	if w&z80effects.IX != 0 {
		out |= rIX
	}
	if w&z80effects.IY != 0 {
		out |= rIY
	}
	return out
}

func imm16(b []byte, at int) int { return int(b[at]) | int(b[at+1])<<8 }

// pairOf decodes the tracked register of a "base"/DD/FD-prefixed opcode.
func pairOf(b []byte, op byte) (uint8, int, bool) {
	switch {
	case len(b) >= 1 && b[0] == op:
		return rHL, 1, true
	case len(b) >= 2 && b[0] == 0xdd && b[1] == op:
		return rIX, 2, true
	case len(b) >= 2 && b[0] == 0xfd && b[1] == op:
		return rIY, 2, true
	}
	return 0, 0, false
}

func swapHLDE(m uint8) uint8 {
	out := m &^ (rHL | rDE)
	if m&rHL != 0 {
		out |= rDE
	}
	if m&rDE != 0 {
		out |= rHL
	}
	return out
}

type spEdge struct {
	to int
	s  spState
}

// retAcc collects the states at the returns of a routine.
type retAcc struct {
	iff   iffFact
	any   bool
	data  bool
	stack bool
	orig  int
	cells []int
	clob  uint8
}

func (ra *retAcc) add(s spState, iff iffFact) {
	ra.iff = joinIFF(ra.iff, iff)
	if s.data {
		if !ra.data || s.origin < ra.orig {
			ra.orig = s.origin
		}
		ra.data = true
	}
	ra.stack = ra.stack || s.stack
	ra.cells = unionInts(ra.cells, s.cells)
	ra.any = true
}

// step applies the instruction at pc to s and returns its successors.
func (c *spChecker) step(pc int, s spState, rec *recorder, ra *retAcc) []spEdge {
	n := c.p.Nodes[pc]
	b := n.Bytes
	in := n.Instr
	out := s
	out.shadow = false
	// Interrupt enable.
	switch {
	case len(b) == 1 && b[0] == 0xf3: // DI
		out.iff = iffFact{v: iffOff}
	case len(b) == 1 && b[0] == 0xfb: // EI
		out.iff = iffFact{v: iffOn, why: cause{k: cEI, pc: pc}}
		out.shadow = true
		if s.data && rec != nil {
			rec.eiInData[pc] = true
		}
	}
	// Registers.
	var written uint8
	if in.Kind == Seq {
		w, known := seqWrites(b, c.p.nextExt)
		written = rAll
		if known {
			written = trackedRegs(w)
		}
	}
	if ra != nil {
		ra.clob |= written
	}
	special := false
	switch {
	case len(b) == 1 && b[0] == 0xeb: // EX DE,HL
		out.saved, out.rel, out.zero, out.konst = swapHLDE(s.saved), swapHLDE(s.rel), swapHLDE(s.zero), swapHLDE(s.konst)
		special = true
	default:
		out.saved &^= written
		out.rel &^= written
		out.zero &^= written
		out.konst &^= written
		if r, k, ok := pairOf(b, 0x21); ok && len(b) == k+2 { // LD rr,nn
			out.konst |= r
			if imm16(b, k) == 0 {
				out.zero |= r
			}
		} else if len(b) == 3 && b[0] == 0x11 { // LD DE,nn
			out.konst |= rDE
			if imm16(b, 1) == 0 {
				out.zero |= rDE
			}
		} else if r, _, ok := pairOf(b, 0x39); ok { // ADD rr,SP
			if s.konst&r != 0 {
				out.rel |= r
			}
			if s.zero&r != 0 && s.stack && !s.data {
				out.saved |= r
			}
			special = true
		}
	}
	if !special && s.data && s.saved&written != 0 && rec != nil {
		for _, r := range []uint8{rHL, rDE, rIX, rIY} {
			if s.saved&written&r != 0 {
				c.gaveUp(rec, "save-register-clobbered", pc, "%s held the saved stack pointer and is overwritten while SP may be data (window opened at line %d); the window stays open", regNames[r], c.line(s.origin))
			}
		}
	}
	if s.data && rec != nil && in.Kind == Seq {
		switch classifyStack(b, c.p.nextExt) {
		case stackInc, stackDec, stackExchange:
			c.gaveUp(rec, "sp-adjust-in-window", pc, "INC SP / DEC SP / EX (SP) while SP may be data: treated as a data access, not as a restore")
		}
	}
	// Saves of SP.
	addCell := func(cell int) { out.cells = unionInts(out.cells, []int{cell}) }
	switch {
	case len(b) == 4 && b[0] == 0xed && b[1] == 0x73: // LD (nn),SP
		if s.stack {
			addCell(imm16(b, 2))
		}
	case len(b) == 3 && b[0] == 0x22: // LD (nn),HL
		if s.saved&rHL != 0 {
			addCell(imm16(b, 1))
		}
	case len(b) == 4 && b[0] == 0xed && (b[1] == 0x63 || b[1] == 0x53): // LD (nn),HL / DE
		r := rHL
		if b[1] == 0x53 {
			r = rDE
		}
		if s.saved&r != 0 {
			addCell(imm16(b, 2))
		}
	case len(b) == 4 && (b[0] == 0xdd || b[0] == 0xfd) && b[1] == 0x22: // LD (nn),IX / IY
		r := rIX
		if b[0] == 0xfd {
			r = rIY
		}
		if s.saved&r != 0 {
			addCell(imm16(b, 2))
		}
	}
	// Loads of SP.
	load, restore, adjust := false, false, false
	switch {
	case len(b) == 3 && b[0] == 0x31: // LD SP,nn (restore when its immediate holds a save)
		load, restore = true, hasInt(s.cells, pc+1)
	case len(b) == 4 && b[0] == 0xed && b[1] == 0x7b: // LD SP,(nn)
		load, restore = true, hasInt(s.cells, imm16(b, 2))
	default:
		if r, _, ok := pairOf(b, 0xf9); ok { // LD SP,HL / IX / IY
			load = true
			restore = s.saved&r != 0
			adjust = !restore && s.rel&r != 0
		}
	}
	if load {
		switch {
		case restore:
			out.data, out.stack = false, true
		case adjust:
		default:
			saved := len(s.cells) > 0 || s.saved != 0
			if s.stack && saved {
				if !s.data || pc < out.origin {
					out.origin = pc
				}
				if _, ok := c.how[pc]; !ok {
					c.how[pc] = "save"
				}
				out.data = true
				out.stack = false
			}
		}
	}
	if !out.data {
		out.origin = 0
	}
	// Successors.
	next := func(to int, st spState) []spEdge {
		if c.p.Nodes[to] == nil {
			c.gaveUp(rec, "leaves-code", pc, "control reaches $%04X, which is not an instruction of the image", to&0xffff)
			return nil
		}
		return []spEdge{{to, st}}
	}
	switch in.Kind {
	case Halt:
		if s.iff.v == iffOff {
			return nil // waits for ever (NMI is not modelled)
		}
		return next(in.Next, out)
	case Seq, BlockRepeat:
		return next(in.Next, out)
	case Jump:
		return next(in.Target, out)
	case JumpCC:
		return append(next(in.Target, out), next(in.Next, out)...)
	case Call, CallCC, Restart:
		var es []spEdge
		if in.Kind == CallCC {
			es = next(in.Next, out)
		}
		after, ok := c.afterCall(pc, in.Target, out, ra)
		if ok {
			es = append(es, next(in.Next, after)...)
		}
		return es
	case Ret, RetCC, RetInterrupt:
		if ra != nil {
			iff := s.iff
			if in.Kind == RetInterrupt {
				iff = iffFact{v: iffUnk, why: cause{k: cRETI, pc: pc}}
			}
			ra.add(s, iff)
		}
		if in.Kind == RetCC {
			return next(in.Next, out)
		}
		return nil
	case JumpIndirect:
		c.gaveUp(rec, "indirect-jump", pc, "computed jump: its targets are not followed")
		return nil
	}
	c.gaveUp(rec, "unsupported", pc, "instruction encoding not modelled: path not followed")
	return nil
}

// afterCall applies the summary of the routine at target to the state s
// after a CALL or RST at pc.
func (c *spChecker) afterCall(pc, target int, s spState, ra *retAcc) (spState, bool) {
	s.shadow = false
	sum := c.sums[target]
	if c.p.Nodes[target] == nil || sum == nil {
		s.iff = iffFact{v: iffUnk, why: cause{k: cCall, pc: pc}}
		s.saved, s.rel, s.zero, s.konst = 0, 0, 0, 0
		if ra != nil {
			ra.clob = rAll
		}
		return s, true
	}
	if !sum.returns {
		return s, false
	}
	apply := func(v iffV) iffFact {
		o := sum.out[v-iffOff]
		if o.v != iffOff && o.why.k == cPass {
			o.why = s.iff.why
		}
		return o
	}
	switch s.iff.v {
	case iffOff, iffOn:
		s.iff = apply(s.iff.v)
	default:
		s.iff = joinIFF(apply(iffOff), apply(iffOn))
	}
	s.cells = unionInts(s.cells, sum.cells)
	if sum.data {
		if !s.data || sum.origin < s.origin {
			s.origin = sum.origin
		}
		s.stack = s.stack && sum.stack
		s.data = true
	}
	s.saved &^= sum.clob
	s.rel &^= sum.clob
	s.zero &^= sum.clob
	s.konst &^= sum.clob
	if ra != nil {
		ra.clob |= sum.clob
	}
	return s, true
}

// flow runs the dataflow from entry with the given initial state and
// returns the state before every reached instruction (annotations applied).
func (c *spChecker) flow(entry int, init spState, rec *recorder, ra *retAcc) map[int]spState {
	in := map[int]spState{entry: init}
	work := []int{entry}
	queued := map[int]bool{entry: true}
	for len(work) > 0 {
		pc := work[len(work)-1]
		work = work[:len(work)-1]
		queued[pc] = false
		s := c.effective(pc, in[pc])
		for _, e := range c.step(pc, s, nil, ra) {
			old := in[e.to]
			nw := joinState(old, e.s)
			if !sameState(old, nw) {
				in[e.to] = nw
				if !queued[e.to] {
					queued[e.to] = true
					work = append(work, e.to)
				}
			}
		}
	}
	out := make(map[int]spState, len(in))
	for pc, s := range in {
		out[pc] = c.effective(pc, s)
	}
	if rec != nil {
		pcs := sortedKeys(out)
		for _, pc := range pcs {
			c.step(pc, out[pc], rec, nil)
		}
	}
	return out
}

func sortedKeys[V any](m map[int]V) []int {
	out := make([]int, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Ints(out)
	return out
}

// summarise computes routine summaries to a fixed point.
func (c *spChecker) summarise() {
	callees := sortedKeys(c.isCall)
	for _, pc := range callees {
		c.sums[pc] = &spSum{} // no return seen yet
	}
	for round := 0; round < 200; round++ {
		changed := false
		for _, pc := range callees {
			ns := &spSum{}
			for i, v := range []iffV{iffOff, iffOn} {
				ra := &retAcc{}
				c.flow(pc, spState{ok: true, iff: iffFact{v: v}, stack: true}, nil, ra)
				ns.clob |= ra.clob
				if !ra.any {
					continue
				}
				ns.returns = true
				ns.out[i] = ra.iff
				if ra.data && (!ns.data || ra.orig < ns.origin) {
					ns.origin = ra.orig
					ns.data = true
				}
				ns.stack = ns.stack || ra.stack
				ns.cells = unionInts(ns.cells, ra.cells)
			}
			if !sameSum(c.sums[pc], ns) {
				c.sums[pc] = ns
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

func (c *spChecker) line(pc int) int { return c.lines[pc].LineNumber }

func (c *spChecker) point(pc int) SPPoint {
	l := c.lines[pc]
	text, _, _ := strings.Cut(l.SourceLine, ";")
	return SPPoint{Line: l.LineNumber, Address: pc, Label: c.p.label(pc), Text: strings.TrimSpace(text)}
}

func (c *spChecker) describe(why cause) string {
	switch why.k {
	case cEI:
		return fmt.Sprintf("EI at line %d", c.line(why.pc))
	case cEntry:
		return fmt.Sprintf("interrupt state unknown at entry %s", c.names[why.pc])
	case cCall:
		return fmt.Sprintf("interrupt state unknown after the call at line %d (callee outside the image)", c.line(why.pc))
	case cRETI:
		return fmt.Sprintf("RETI/RETN at line %d", c.line(why.pc))
	case cAnnot:
		return fmt.Sprintf("entry %s is annotated \"@sp entry ei\"", c.names[why.pc])
	}
	return "unknown"
}

// SPAssumptions lists what the check takes for granted.
func SPAssumptions() []string {
	return []string{
		"lint, not a proof: findings are possible defects, and no finding means none was seen on the paths the analysis follows (see gave_up)",
		"only maskable interrupts are modelled; NMI is ignored",
		"an interrupt can be accepted before any instruction while IFF1 may be set, except the one directly after EI",
		"entries: the program entry, '; @func' labels, CALL targets, RST vectors with code, '@sp entry'/'@sp isr' labels; a routine entered only by CALL/RST starts with the join of its call sites' interrupt state, any other entry with 'may be enabled' unless annotated",
		"SP is data after a load of SP while the old SP is saved (cell or register) and until it is reloaded from the save; a load with no save is a stack setup (stack switches with a save are reported as windows: annotate '@sp stack')",
		"self-modifying code is followed only for the restore 'LD (L+1),SP ... L: LD SP,0'; memory holding a save is assumed not to be overwritten",
		"computed jumps (JP (HL)/(IX)/(IY)) are not followed; calls to code outside the image leave the interrupt state unknown and SP unchanged",
	}
}

// CheckSPData runs the SP-as-data check on an image decoded by BuildAsm.
func CheckSPData(r *z80asm.Result, p *Program, file, target string) *SPReport {
	c := &spChecker{p: p, r: r, sums: map[int]*spSum{}, lines: map[int]z80asm.ListingLine{}, names: map[int]string{}, how: map[int]string{}, isCall: map[int]bool{}}
	for _, l := range r.Listing {
		if len(l.Bytes) > 0 {
			if _, ok := c.lines[l.Address]; !ok {
				c.lines[l.Address] = l
			}
		}
	}
	c.marks = parseSPMarks(r, p)
	labelsAt := map[int][]string{}
	for name, pc := range r.Symbols {
		labelsAt[pc] = append(labelsAt[pc], name)
	}
	// Entries.
	external := map[int]bool{}
	for _, f := range p.Funcs {
		c.names[f.Entry] = f.Name
		if f.Marked || f.Entry == r.EntryPoint {
			external[f.Entry] = true
		}
	}
	for _, pc := range sortedKeys(p.Nodes) {
		in := p.Nodes[pc].Instr
		if (in.Kind == Call || in.Kind == CallCC || in.Kind == Restart) && in.Target >= 0 && p.Nodes[in.Target] != nil {
			c.isCall[in.Target] = true
		}
	}
	for pc := range c.marks.entry {
		external[pc] = true
	}
	all := map[int]bool{}
	for pc := range external {
		all[pc] = true
	}
	for pc := range c.isCall {
		all[pc] = true
	}
	for pc := range all {
		if _, ok := c.names[pc]; !ok {
			c.names[pc] = entryName(labelsAt[pc], pc)
		}
	}
	c.summarise()

	// Interrupt state at each entry: declared, or the join of the call
	// sites for routines entered only by CALL/RST, else unknown.
	ctx := map[int]iffFact{}
	source := map[int]string{}
	for pc := range all {
		switch {
		case c.marks.entry[pc].v != iffBot:
			ctx[pc] = c.marks.entry[pc]
			source[pc] = "declared"
		case external[pc]:
			ctx[pc] = iffFact{v: iffUnk, why: cause{k: cEntry, pc: pc}}
			source[pc] = "default"
		default:
			source[pc] = "callers"
		}
	}
	states := map[int]map[int]spState{}
	var run func()
	run = func() {
		work := sortedKeys(ctx)
		for len(work) > 0 {
			e := work[0]
			work = work[1:]
			st := c.flow(e, spState{ok: true, iff: ctx[e], stack: true}, nil, nil)
			states[e] = st
			for _, pc := range sortedKeys(st) {
				in := p.Nodes[pc].Instr
				if in.Kind != Call && in.Kind != CallCC && in.Kind != Restart {
					continue
				}
				t := in.Target
				if !all[t] || source[t] != "callers" {
					continue
				}
				nw := joinIFF(ctx[t], st[pc].iff)
				if nw != ctx[t] {
					ctx[t] = nw
					work = append(work, t)
				}
			}
		}
	}
	run()
	for _, pc := range sortedKeys(all) {
		if ctx[pc].v == iffBot {
			ctx[pc] = iffFact{v: iffUnk, why: cause{k: cEntry, pc: pc}}
			source[pc] = "default"
		}
	}
	run()

	// Observation pass.
	rep := &SPReport{Version: SPReportVersion, Target: target, File: file, Findings: []SPFinding{}}
	type window struct {
		exposed  map[int]iffFact
		entries  map[string]bool
		pops     bool
		pushes   bool
		calls    map[int]map[string]bool
		rets     map[int]map[string]bool
		eiInData bool
	}
	windows := map[int]*window{}
	win := func(o int) *window {
		w := windows[o]
		if w == nil {
			w = &window{exposed: map[int]iffFact{}, entries: map[string]bool{}, calls: map[int]map[string]bool{}, rets: map[int]map[string]bool{}}
			windows[o] = w
		}
		return w
	}
	rec := &recorder{gaveUp: map[string]SPGaveUp{}, eiInData: map[int]bool{}}
	entryPCs := sortedKeys(all)
	for _, e := range entryPCs {
		rec.entry = c.names[e]
		st := c.flow(e, spState{ok: true, iff: ctx[e], stack: true}, rec, nil)
		iffName := map[iffV]string{iffOff: "off", iffOn: "on", iffUnk: "unknown"}[ctx[e].v]
		rep.Summary.Entrypoints = append(rep.Summary.Entrypoints, SPEntryInfo{Name: c.names[e], Address: e, Interrupts: iffName, Source: source[e]})
		for _, pc := range sortedKeys(st) {
			s := st[pc]
			if !s.data {
				continue
			}
			w := win(s.origin)
			w.entries[c.names[e]] = true
			if s.iff.mayBeOn() && !s.shadow {
				w.exposed[pc] = joinIFF(w.exposed[pc], s.iff)
			}
			n := p.Nodes[pc]
			switch n.Instr.Kind {
			case Call, CallCC, Restart:
				if w.calls[pc] == nil {
					w.calls[pc] = map[string]bool{}
				}
				w.calls[pc][c.names[e]] = true
			case Ret, RetCC, RetInterrupt:
				if w.rets[pc] == nil {
					w.rets[pc] = map[string]bool{}
				}
				w.rets[pc][c.names[e]] = true
			case Seq:
				switch classifyStack(n.Bytes, p.nextExt) {
				case stackPop:
					w.pops = true
				case stackPush:
					w.pushes = true
				}
			}
		}
	}
	rep.Summary.Entries = len(entryPCs)
	rep.Summary.Windows = len(windows)

	keys := func(m map[string]bool) []string {
		var out []string
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	for _, o := range sortedKeys(windows) {
		w := windows[o]
		opened := c.point(o)
		how := c.how[o]
		ops := "none"
		switch {
		case w.pops && w.pushes:
			ops = "both"
		case w.pops:
			ops = "pops"
		case w.pushes:
			ops = "pushes"
		}
		base := SPFinding{OpenedBy: &opened, OpenedHow: how, StackOps: ops, Entries: keys(w.entries)}
		if len(w.exposed) > 0 {
			f := base
			f.Kind = "interrupt-in-window"
			f.Severity = "warning"
			causes := map[string]bool{}
			ei := false
			for _, pc := range sortedKeys(w.exposed) {
				x := w.exposed[pc]
				if x.v == iffOn {
					f.Severity = "error"
				}
				causes[c.describe(x.why)] = true
				if x.why.k == cEI && rec.eiInData[x.why.pc] {
					ei = true
				}
			}
			f.Interrupts = keys(causes)
			pcs := sortedKeys(w.exposed)
			for i := 0; i < len(pcs); {
				j := i
				for j+1 < len(pcs) && p.Nodes[pcs[j]].Instr.Next == pcs[j+1] {
					j++
				}
				f.Ranges = append(f.Ranges, SPRange{c.point(pcs[i]), c.point(pcs[j])})
				i = j + 1
			}
			f.Start, f.End = c.point(pcs[0]), c.point(pcs[len(pcs)-1])
			if ei {
				f.Kind = "ei-in-window"
				f.Message = fmt.Sprintf("EI while SP is data (opened at line %d): an interrupt can be accepted before SP is restored (%s)", opened.Line, strings.Join(f.Interrupts, "; "))
			} else {
				f.Message = fmt.Sprintf("SP is data from line %d (%s) and an interrupt may be accepted (%s)", opened.Line, opened.Text, strings.Join(f.Interrupts, "; "))
			}
			rep.Findings = append(rep.Findings, f)
		}
		for _, pc := range sortedKeys(w.calls) {
			f := base
			f.Kind, f.Severity = "call-in-window", "warning"
			f.Entries = keys(w.calls[pc])
			f.Start, f.End = c.point(pc), c.point(pc)
			f.Message = fmt.Sprintf("CALL/RST while SP is data (opened at line %d): the return address is written into the data", opened.Line)
			rep.Findings = append(rep.Findings, f)
		}
		for _, pc := range sortedKeys(w.rets) {
			f := base
			f.Kind, f.Severity = "ret-in-window", "note"
			f.Entries = keys(w.rets[pc])
			f.Start, f.End = c.point(pc), c.point(pc)
			f.Message = fmt.Sprintf("return while SP is data (opened at line %d): it jumps to a data word", opened.Line)
			rep.Findings = append(rep.Findings, f)
		}
	}
	// Tolerance.
	for i := range rep.Findings {
		f := &rep.Findings[i]
		if t, ok := c.marks.tolerate[f.OpenedBy.Address]; ok {
			f.Tolerated, f.TolerateReason, f.GuardBytes = true, t.reason, t.guard
			continue
		}
		for _, rg := range c.marks.ranges {
			if f.Start.Line > rg.from && f.End.Line < rg.to && spWithin(f, rg) {
				f.Tolerated, f.TolerateReason, f.GuardBytes = true, rg.reason, rg.guard
				break
			}
		}
	}
	// Annotation errors, including tolerations that mark no window.
	for pc, t := range c.marks.tolerate {
		if _, ok := windows[pc]; !ok {
			if _, ok2 := c.how[pc]; !ok2 {
				c.marks.errs = append(c.marks.errs, annotationError{t.line, fmt.Sprintf("@sp tolerate marks line %d, which opens no SP-data window", c.line(pc))})
			}
		}
	}
	sort.Slice(c.marks.errs, func(i, j int) bool { return c.marks.errs[i].line < c.marks.errs[j].line })
	for _, e := range c.marks.errs {
		pt := SPPoint{Line: e.line, Address: -1}
		rep.Findings = append(rep.Findings, SPFinding{Kind: "annotation", Severity: "error", Message: e.msg, Start: pt, End: pt})
	}
	sort.SliceStable(rep.Findings, func(i, j int) bool {
		a, b := rep.Findings[i], rep.Findings[j]
		if a.Start.Line != b.Start.Line {
			return a.Start.Line < b.Start.Line
		}
		return a.Kind < b.Kind
	})
	for _, f := range rep.Findings {
		count(&rep.Summary.Findings, f.Severity)
		if f.Tolerated {
			rep.Summary.Tolerated++
		} else {
			count(&rep.Summary.Untolerated, f.Severity)
		}
	}
	rep.Summary.GaveUp = []SPGaveUp{}
	for _, g := range rec.gaveUp {
		rep.Summary.GaveUp = append(rep.Summary.GaveUp, g)
	}
	sort.Slice(rep.Summary.GaveUp, func(i, j int) bool {
		a, b := rep.Summary.GaveUp[i], rep.Summary.GaveUp[j]
		if a.At.Address != b.At.Address {
			return a.At.Address < b.At.Address
		}
		return a.Kind < b.Kind
	})
	rep.Summary.Assumptions = SPAssumptions()
	return rep
}

// spWithin reports whether every instruction of f lies inside the range's lines.
func spWithin(f *SPFinding, rg tolRange) bool {
	for _, r := range f.Ranges {
		if r.Start.Line <= rg.from || r.End.Line >= rg.to {
			return false
		}
	}
	return true
}

func count(s *SPSeverities, sev string) {
	switch sev {
	case "error":
		s.Error++
	case "warning":
		s.Warning++
	default:
		s.Note++
	}
}
