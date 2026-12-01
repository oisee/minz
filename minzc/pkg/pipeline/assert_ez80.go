package pipeline

import (
	"fmt"
	"os"
	"strings"

	"github.com/minz/minzc/pkg/asmutil"
	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/z80asm"
)

// eZ80 assertion runner (--asserts-force ez80 with -b ez80).
//
// Every assertion runs on pkg/ez80emu in ADL mode, in process. The program
// (the eZ80 body, without its output-shape wrapper) is assembled once at
// ez80AssertProgramOrg; each assertion gets its own bootstrap at
// ez80AssertBootOrg that refers to the program's symbols by EQU.
//
// The bootstrap POISONS the machine before the call: every register pair
// (HL, DE, BC, IX, IY and the alternate HL', DE', BC') is loaded with a
// distinct non-zero 24-bit pattern, and A with a non-zero byte. Arguments are
// then loaded over that: an 8-bit argument writes only its byte register, so
// the rest of its pair keeps the pattern; an argument of 16 bits or less in a
// pair is loaded as `LD rr, (pattern<<16)|value`, so bits 16-23 hold the
// pattern, not zero. Only a 24-bit argument (pointer, u24/i24) is loaded with
// all 24 bits significant. Code that reads bits 16-23 of a narrow value, or of
// a register it never wrote, therefore sees garbage that differs from pair to
// pair (and from assertion to assertion) instead of the zero an emulator reset
// would leave there.
//
// Results are judged at their width: 8-bit registers by byte, results of 16
// bits or less on the low 16 bits of the pair (bits 16-23 are unspecified),
// 24-bit results on all 24 bits of one pair, 32-bit results as low word in the
// pair and high word in the low 16 bits of the alternate pair (the Z80
// convention the eZ80 target keeps).

const (
	ez80AssertProgramOrg = 0x040000
	ez80AssertBootOrg    = 0x0B0000 // inside Agon RAM, above the stack
	ez80AssertStackTop   = 0x0AFF00
	ez80AssertMaxCycles  = 400_000_000
)

// ez80PoisonSeeds are distinct non-zero bytes; EZ80PoisonPattern rotates them
// per assertion so that no two pairs share a pattern within one call.
var ez80PoisonSeeds = [...]byte{0xA5, 0x5A, 0xC3, 0x3C, 0x96, 0x69, 0xE1, 0x1E, 0xB4}

// EZ80PoisonPairs lists the pairs the eZ80 assert bootstraps poison, in the
// order of EZ80PoisonPattern's result.
var EZ80PoisonPairs = [...]string{"HL", "DE", "BC", "IX", "IY", "HL'", "DE'", "BC'", "A"}

// EZ80PoisonPattern returns the poison byte of each entry of EZ80PoisonPairs
// for assertion number k.
func EZ80PoisonPattern(k int) [9]byte {
	var p [9]byte
	for i := range p {
		p[i] = ez80PoisonSeeds[(i+k)%len(ez80PoisonSeeds)]
	}
	return p
}

// EZ80PoisonPrologue returns ADL instructions that poison every pair and A
// for assertion k (see the package comment above). It clobbers flags.
func EZ80PoisonPrologue(k int) string {
	p := EZ80PoisonPattern(k)
	rep := func(b byte) uint32 { return uint32(b)<<16 | uint32(b^0xFF)<<8 | uint32(b) }
	var b strings.Builder
	b.WriteString("    EXX\n")
	fmt.Fprintf(&b, "    LD HL, $%06X\n    LD DE, $%06X\n    LD BC, $%06X\n", rep(p[5]), rep(p[6]), rep(p[7]))
	b.WriteString("    EXX\n")
	fmt.Fprintf(&b, "    LD HL, $%06X\n    LD DE, $%06X\n    LD BC, $%06X\n", rep(p[0]), rep(p[1]), rep(p[2]))
	fmt.Fprintf(&b, "    LD IX, $%06X\n    LD IY, $%06X\n", rep(p[3]), rep(p[4]))
	fmt.Fprintf(&b, "    LD A, $%02X\n", p[8])
	return b.String()
}

// EZ80PoisonFor returns the poison byte that sits in bits 16-23 of pair name
// (HL, DE, BC, IX, IY) for assertion k.
func EZ80PoisonFor(k int, pair string) byte {
	p := EZ80PoisonPattern(k)
	for i, n := range EZ80PoisonPairs {
		if n == pair {
			return p[i]
		}
	}
	return 0
}

// EZ80ArgLoad returns the instruction(s) that place argument value v of type
// ty in register loc for assertion k: byte registers by byte, pairs with the
// pair's poison in bits 16-23 unless ty is 24 bits wide, 32-bit values with
// the high word in the alternate pair.
func EZ80ArgLoad(k int, loc string, ty mir2.Ty, v int64) string {
	switch loc {
	case "A", "B", "C", "D", "E", "H", "L", "IXH", "IXL", "IYH", "IYL":
		return fmt.Sprintf("    LD %s, $%02X\n", loc, uint64(v)&0xFF)
	}
	w := 16
	if ty != nil {
		w = ty.Width()
	}
	u := uint64(v)
	if w == 24 {
		return fmt.Sprintf("    LD %s, $%06X\n", loc, u&0xFFFFFF)
	}
	lo := uint64(EZ80PoisonFor(k, loc))<<16 | u&0xFFFF
	out := fmt.Sprintf("    LD %s, $%06X\n", loc, lo)
	if w > 24 {
		switch loc {
		case "HL", "DE", "BC":
			hi := uint64(EZ80PoisonFor(k, loc+"'"))<<16 | (u>>16)&0xFFFF
			out += fmt.Sprintf("    EXX\n    LD %s, $%06X\n    EXX\n", loc, hi)
		}
	}
	return out
}

// ez80Program is the assembled assertion program.
type ez80Program struct {
	bin     []byte
	symbols map[string]int
}

func assembleEZ80Program(body string) (*ez80Program, error) {
	src := fmt.Sprintf("    .ASSUME ADL=1\n    ORG $%06X\n", ez80AssertProgramOrg) + body
	as := z80asm.NewAssembler()
	res, err := as.AssembleString(src)
	if err != nil {
		return nil, err
	}
	if len(res.Errors) > 0 {
		return nil, res.Errors[0]
	}
	if res.Origin != ez80AssertProgramOrg {
		return nil, fmt.Errorf("program origin $%06X, want $%06X", res.Origin, ez80AssertProgramOrg)
	}
	if ez80AssertProgramOrg+len(res.Binary) > ez80AssertStackTop-0x10000 {
		return nil, fmt.Errorf("program image of %d bytes reaches the assert stack", len(res.Binary))
	}
	return &ez80Program{bin: res.Binary, symbols: res.Symbols}, nil
}

func (p *ez80Program) symbol(name string) (int, bool) {
	if v, ok := p.symbols[name]; ok {
		return v, true
	}
	for k, v := range p.symbols {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return 0, false
}

// buildEZ80AssertBoot returns the bootstrap for assertion k: SP, poison,
// spilled arguments by byte, register arguments, CALL, OUT ($00),A.
func buildEZ80AssertBoot(k int, a hir.Assert, mf *mir2.Func, ar *mir2.AllocResult, prog *ez80Program) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "    .ASSUME ADL=1\n    ORG $%06X\n", ez80AssertBootOrg)
	equ := map[string]bool{}
	ref := func(label string) (string, error) {
		if !equ[label] {
			v, ok := prog.symbol(label)
			if !ok {
				return "", fmt.Errorf("symbol %s not in program", label)
			}
			equ[label] = true
			fmt.Fprintf(&b, "%s EQU $%06X\n", label, v)
		}
		return label, nil
	}
	fn := asmutil.SanitizeZ80Label(a.FuncName)
	if _, err := ref(fn); err != nil {
		return "", err
	}
	args := append([]int64(nil), a.Args...)
	top := int64(ez80AssertStackTop)
	for _, slot := range mf.Contract.StructReturnBuffers {
		top -= int64(max(1, mir2.ByteWidth(slot.Ty)))
		args = append(args, top)
	}
	fmt.Fprintf(&b, "    LD SP, $%06X\n", top)
	b.WriteString(EZ80PoisonPrologue(k))
	for i, arg := range args {
		if i >= len(mf.Contract.Params) {
			break
		}
		param := mf.Contract.Params[i]
		loc := assertParamLocation(param, ar)
		if loc.Kind != mir2.LocMem {
			continue
		}
		label, err := ref(mir2.Z80SpillLabel(mf.Name, param.Reg))
		if err != nil {
			return "", err
		}
		for by := range mir2.NativeSpillWidth(param.Ty) {
			fmt.Fprintf(&b, "    LD A, $%02X\n    LD (%s+%d), A\n", (uint64(arg)>>(8*by))&0xff, label, by)
		}
	}
	if len(args) > 0 {
		// The spill stores above used A: poison it again before the register
		// arguments (one of which may be A itself).
		fmt.Fprintf(&b, "    LD A, $%02X\n", EZ80PoisonPattern(k)[8])
	}
	for i, arg := range args {
		if i >= len(mf.Contract.Params) {
			break
		}
		param := mf.Contract.Params[i]
		loc := assertParamLocation(param, ar)
		if loc.Kind == mir2.LocMem || loc.Name == "" {
			continue
		}
		ty := param.Ty
		if mir2.IsPointer(ty) {
			ty = mir2.TyU24 // ADL pointers are 24 bits significant
		}
		b.WriteString(EZ80ArgLoad(k, loc.Name, ty, arg))
	}
	fmt.Fprintf(&b, "    CALL %s\n", fn)
	b.WriteString("    OUT ($00), A\n    HALT\n")
	return b.String(), nil
}

// agonRAM is the Agon Light 2's external RAM, [$040000, $0C0000). Below it
// is flash (MOS); the assert machine treats everything outside RAM as
// read-only $FF, so a program that writes through a 16-bit absolute address
// (bank 0, flash on the Agon) fails here as it would on the machine instead
// of passing on a flat 16 MB RAM.
const agonRAMStart, agonRAMEnd = 0x040000, 0x0C0000

type agonBus struct{ *ez80emu.FlatBus }

func (b agonBus) ReadMem(a uint32) byte {
	if a &= 0xFFFFFF; a < agonRAMStart || a >= agonRAMEnd {
		return 0xFF
	}
	return b.FlatBus.ReadMem(a)
}

func (b agonBus) WriteMem(a uint32, v byte) {
	if a &= 0xFFFFFF; a >= agonRAMStart && a < agonRAMEnd {
		b.FlatBus.WriteMem(a, v)
	}
}

// ez80Machine is one emulated eZ80 with the program loaded.
type ez80Machine struct {
	bus  *ez80emu.FlatBus
	cpu  *ez80emu.CPU
	prog *ez80Program
	exit bool
}

func newEZ80Machine(prog *ez80Program) *ez80Machine {
	m := &ez80Machine{bus: &ez80emu.FlatBus{}, prog: prog}
	m.bus.In = func(uint16) byte { return 0xFF }
	m.bus.Out = func(port uint16, v byte) {
		if byte(port) == 0x00 {
			m.exit = true
		}
	}
	m.cpu = ez80emu.New(agonBus{m.bus})
	m.reload()
	return m
}

// reload restores the program image (code and initialised globals) and
// clears the stack region, as a fresh Z80 assert emulator would start.
func (m *ez80Machine) reload() {
	m.bus.Load(ez80AssertProgramOrg, m.prog.bin)
	for a := ez80AssertStackTop - 0x10000; a < ez80AssertStackTop+0x100; a++ {
		m.bus.Mem[a] = 0
	}
}

// call runs one bootstrap until it reaches OUT ($00),A.
func (m *ez80Machine) call(boot string) error {
	as := z80asm.NewAssembler()
	res, err := as.AssembleString(boot)
	if err != nil {
		return fmt.Errorf("assemble bootstrap: %w", err)
	}
	if len(res.Errors) > 0 {
		return fmt.Errorf("assemble bootstrap: %v", res.Errors[0])
	}
	m.bus.Load(uint32(res.Origin), res.Binary)
	c := m.cpu
	c.Reset()
	c.ADL = true
	c.PC = uint32(res.Origin)
	trapped := false
	c.OnTrap = func(*ez80emu.CPU, uint32) bool { trapped = true; return true }
	m.exit = false
	start := c.Cycles
	for !m.exit {
		if trapped {
			return fmt.Errorf("illegal instruction at $%06X", c.TrapAddr)
		}
		if c.Halted {
			return fmt.Errorf("halted at $%06X before returning", c.PCAddr())
		}
		if c.Cycles-start > ez80AssertMaxCycles {
			return fmt.Errorf("no return after %d cycles (PC $%06X)", ez80AssertMaxCycles, c.PCAddr())
		}
		c.Step()
	}
	return nil
}

// readEZ80Return reads a return value at its width (see the comment at the
// top of this file).
func readEZ80Return(c *ez80emu.CPU, ret mir2.Return) (int64, error) {
	location := mir2.ReturnLocation(ret.Class, ret.Ty)
	width := ret.Ty.Width()
	if mir2.IsPointer(ret.Ty) {
		width = 24 // ADL pointers are 24 bits significant
	}
	pair := func(name string, alt bool) (uint32, bool) {
		switch name {
		case "HL":
			if alt {
				return c.HL_, true
			}
			return c.HL, true
		case "DE":
			if alt {
				return c.DE_, true
			}
			return c.DE, true
		case "BC":
			if alt {
				return c.BC_, true
			}
			return c.BC, true
		case "IX":
			return c.IX, !alt
		case "IY":
			return c.IY, !alt
		}
		return 0, false
	}
	var value uint64
	switch location {
	case "A":
		value = uint64(c.A)
	case "B":
		value = uint64(c.BC >> 8 & 0xFF)
	case "C":
		value = uint64(c.BC & 0xFF)
	case "D":
		value = uint64(c.DE >> 8 & 0xFF)
	case "E":
		value = uint64(c.DE & 0xFF)
	case "H":
		value = uint64(c.HL >> 8 & 0xFF)
	case "L":
		value = uint64(c.HL & 0xFF)
	case "F":
		truth, err := flagReturnHolds(ret.FlagCond, c.F)
		if err != nil {
			return 0, err
		}
		if truth {
			value = 1
		}
	default:
		v, ok := pair(location, false)
		if !ok {
			return 0, fmt.Errorf("unsupported return location %s", location)
		}
		switch {
		case width == 24:
			value = uint64(v & 0xFFFFFF)
		case width > 24:
			hi, ok := pair(location, true)
			if !ok {
				return 0, fmt.Errorf("unsupported wide return location %s", location)
			}
			value = uint64(v&0xFFFF) | uint64(hi&0xFFFF)<<16
		default:
			value = uint64(v & 0xFFFF)
		}
	}
	return int64(value), nil
}

func checkEZ80AssertResult(c *ez80emu.CPU, a hir.Assert, mf *mir2.Func, hirFuncs map[string]*hir.Func) error {
	if len(a.ExpectedMulti) > 0 {
		if len(mf.Contract.Returns) < len(a.ExpectedMulti) {
			return fmt.Errorf("line %d: assert %q [ez80]: function returned %d values, want %d",
				a.Line, a.Source, len(mf.Contract.Returns), len(a.ExpectedMulti))
		}
		for i, want := range a.ExpectedMulti {
			ret := mf.Contract.Returns[i]
			value, err := readEZ80Return(c, ret)
			if err != nil {
				return fmt.Errorf("line %d: assert %q [ez80]: %w", a.Line, a.Source, err)
			}
			if !hir.AssertValueMatches(value, want, ret.Ty) {
				return fmt.Errorf("line %d: assert %q [ez80]: return[%d] got %s, want %d",
					a.Line, a.Source, i, hir.FormatAssertValue(value, ret.Ty), want)
			}
		}
		return nil
	}
	ret := mir2.Return{Ty: mir2.TyU8, Class: mir2.ClassAcc}
	if len(mf.Contract.Returns) > 0 {
		ret = mf.Contract.Returns[0]
	} else if hf := hirFuncs[a.FuncName]; hf != nil && hf.RetTy != mir2.TyVoid {
		ret.Ty = hf.RetTy
		if hf.RetTy.Width() > 8 {
			ret.Class = mir2.ClassPointer
		}
	}
	got, err := readEZ80Return(c, ret)
	if err != nil {
		return fmt.Errorf("line %d: assert %q [ez80]: %w", a.Line, a.Source, err)
	}
	// The eZ80 expectation overrides the target-independent one when the
	// assert declares one (24-bit pointer ABI facts).
	want := a.Expected
	if a.ExpectedEZ80 != nil {
		want = *a.ExpectedEZ80
	}
	if !hir.AssertValueMatches(got, want, ret.Ty) {
		return fmt.Errorf("line %d: assert %q [ez80]: got %s, want %d",
			a.Line, a.Source, hir.FormatAssertValue(got, ret.Ty), want)
	}
	return nil
}

// RunAssertsEZ80 runs every non-mir2 assertion on the eZ80 ADL emulator and
// stops at the first failure, like RunAssertsZ80. body is the eZ80 emitter
// output without its output-shape wrapper (Steps.EZ80Body).
func RunAssertsEZ80(hm *hir.Module, m *mir2.Module, ar *mir2.AllocResult, body string) error {
	var first error
	err := EZ80AssertEach(hm, m, ar, body, func(a hir.Assert, sandbox string, err error) bool {
		if err := hm.RecordAssert(err); err != nil {
			if sandbox != "" {
				err = fmt.Errorf("sandbox %q: %w", sandbox, err)
			}
			first = err
			return false
		}
		return true
	})
	if err != nil {
		return err
	}
	return first
}

// EZ80AssertEach runs the non-mir2 assertions of hm on the eZ80 ADL emulator
// and reports each verdict to each (nil error = pass); each returns false to
// stop. Top-level assertions each start from the program image; a sandbox
// shares one machine, so globals persist between its calls. The returned
// error is a setup failure (the program does not assemble).
func EZ80AssertEach(hm *hir.Module, m *mir2.Module, ar *mir2.AllocResult, body string, each func(a hir.Assert, sandbox string, err error) bool) error {
	mir2Funcs := make(map[string]*mir2.Func, len(m.Funcs))
	for _, f := range m.Funcs {
		mir2Funcs[f.Name] = f
	}
	hirFuncs := make(map[string]*hir.Func, len(hm.Funcs))
	for _, f := range hm.Funcs {
		hirFuncs[f.Name] = f
	}
	wanted := false
	for _, a := range hm.Asserts {
		wanted = wanted || a.Via != "mir2"
	}
	for _, sb := range hm.Sandboxes {
		for _, a := range sb.Asserts {
			wanted = wanted || a.Via != "mir2"
		}
	}
	if !wanted {
		return nil
	}
	// The assert sandbox, like the z80 one, defines call targets that have no
	// executable body: addressless @extern functions keep a bare label in
	// product output (their bodies live on the host or a later link step), so
	// executing them here would fall through the label into unrelated code and
	// run to the cycle limit (examples/nanz/canvas_house.nanz sandbox). The
	// stub returns zeroes in A and HL, valid ADL text.
	prog, err := assembleEZ80Program(withAssertSandboxStubs(body, mir2Funcs))
	if err != nil {
		return fmt.Errorf("eZ80 asserts: assemble program: %w", err)
	}
	machine := newEZ80Machine(prog)
	k := 0
	runOne := func(a hir.Assert) error {
		k++
		mf := mir2Funcs[a.FuncName]
		if mf == nil {
			return fmt.Errorf("line %d: assert %q [ez80]: function %q not found in MIR2", a.Line, a.Source, a.FuncName)
		}
		if len(a.StringArgs) > 0 {
			return fmt.Errorf("line %d: assert %q [ez80]: string arguments are not supported", a.Line, a.Source)
		}
		boot, err := buildEZ80AssertBoot(k, a, mf, ar, prog)
		if err != nil {
			return fmt.Errorf("line %d: assert %q [ez80]: %w", a.Line, a.Source, err)
		}
		if err := machine.call(boot); err != nil {
			return fmt.Errorf("line %d: assert %q [ez80]: run: %w", a.Line, a.Source, err)
		}
		if os.Getenv("EZ80_ASSERT_DEBUG") != "" {
			fmt.Fprintf(os.Stderr, "[ez80-assert] line %d bootstrap:\n%s[ez80-assert] after call: %s HL'=%06X DE'=%06X BC'=%06X\n", a.Line, boot, machine.cpu, machine.cpu.HL_, machine.cpu.DE_, machine.cpu.BC_)
		}
		return checkEZ80AssertResult(machine.cpu, a, mf, hirFuncs)
	}
	for _, a := range hm.Asserts {
		if a.Via == "mir2" {
			continue
		}
		machine.reload()
		if !each(a, "", runOne(a)) {
			return nil
		}
	}
	for _, sb := range hm.Sandboxes {
		machine.reload()
		for _, a := range sb.Asserts {
			if a.Via == "mir2" {
				continue
			}
			if !each(a, sb.Name, runOne(a)) {
				return nil
			}
		}
	}
	return nil
}

// EZ80Body is the eZ80 emitter output without its output-shape wrapper
// (empty unless the backend was "ez80").
func (s Steps) EZ80Body() string { return s.ez80Body }
