//go:build ignore

// ez80_bench runs the C benchmark workloads on the eZ80 ADL target, as a
// baseline for the next stage (code quality). For each case it reads the
// frozen workload and the Z80 product that research/c89-benchmark/measure.go
// wrote into its output directory (workload.json, measurements.json,
// program.a80), compiles the same source with -b ez80 (bare shape, origin
// $040000), runs every sample on pkg/ez80emu with the Agon memory map and
// poisoned registers, checks the result and the after-images exactly as
// measure.go does, and prints one row:
//
//	case profile status  Z80_T  Z80_code_bytes  eZ80_cycles  eZ80_code_bytes
//
// Code bytes count assembled instruction bytes only (no DB/DW/DL/DS data), for
// both products, with the same assembler listing. eZ80 cycles are UM0077 bus
// cycles from pkg/ez80emu with zero wait states (not Z80 T-states).
//
// Build from minzc/:
//
//	go build -o OUT/ez80_bench ../scripts/agon/ez80_bench.go
//	OUT/ez80_bench -measure DIR/default -profile default [-asm ASMDIR] case.c...
package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/minz/minzc/pkg/blockprof"
	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/pipeline"
	"github.com/minz/minzc/pkg/z80asm"
)

type sample struct {
	ID     string            `json:"id"`
	Inputs map[string][]byte `json:"inputs"`
	Want   uint16            `json:"expected"`
	After  map[string][]byte `json:"after"`
}

const (
	org      = 0x040000
	stackTop = 0x0AFF00
	sentinel = 0x0B0000 // return address of the driver's call
)

var (
	measureDir = flag.String("measure", "", "measure.go output directory for this profile (contains CASE/)")
	profile    = flag.String("profile", "default", "default or size")
	asmDir     = flag.String("asm", "", "optional directory: write each case's eZ80 assembly as CASE.asm")
	profileOut = flag.String("profile-out", "", "optional directory: write each case's measured block profile as CASE.prof.json (ADR 0056 Stage D)")
	profileUse = flag.String("profile-use", "", "optional directory: compile each case with CASE.prof.json from it (--profile-use)")
)

func main() {
	flag.Parse()
	for _, src := range flag.Args() {
		fmt.Println(run(src))
	}
}

// codeBytes sums the bytes of instruction lines in an assembler listing.
func codeBytes(r *z80asm.Result) int {
	n := 0
	for _, l := range r.Listing {
		t := strings.TrimSpace(l.SourceLine)
		if i := strings.IndexByte(t, ';'); i >= 0 {
			t = strings.TrimSpace(t[:i])
		}
		if f := strings.Fields(t); len(f) > 0 && strings.HasSuffix(f[0], ":") {
			f = f[1:]
			t = strings.Join(f, " ")
		}
		op := strings.ToUpper(strings.SplitN(t+" ", " ", 2)[0])
		switch op {
		case "", "DB", "DW", "DL", "DS", "DEFB", "DEFW", "DEFS", "ALIGN", "ORG", "EQU", ".ASSUME":
			continue
		}
		if strings.Contains(strings.ToUpper(t), " EQU ") {
			continue
		}
		n += len(l.Bytes)
	}
	return n
}

func assemble(src string) (*z80asm.Result, error) {
	r, err := z80asm.NewAssembler().AssembleString(src)
	if err != nil {
		return nil, err
	}
	if len(r.Errors) > 0 {
		return nil, r.Errors[0]
	}
	return r, nil
}

type agonBus struct{ *ez80emu.FlatBus }

func (b agonBus) ReadMem(a uint32) byte {
	if a &= 0xFFFFFF; a < 0x040000 || a >= 0x0C0000 {
		return 0xFF
	}
	return b.FlatBus.ReadMem(a)
}
func (b agonBus) WriteMem(a uint32, v byte) {
	if a &= 0xFFFFFF; a >= 0x040000 && a < 0x0C0000 {
		b.FlatBus.WriteMem(a, v)
	}
}

func sym(syms map[string]int, name string) (int, bool) {
	for _, n := range []string{name, "v_" + name, "_" + name} {
		if v, ok := syms[n]; ok {
			return v, true
		}
	}
	return 0, false
}

func run(source string) string {
	name := strings.TrimSuffix(filepath.Base(source), ".c")
	dir := filepath.Join(*measureDir, name)
	row := func(status string, z80T uint64, z80B, cyc, ezB int) string {
		return fmt.Sprintf("%-22s %-7s %-5s %10d %6d %10d %6d", name, *profile, status, z80T, z80B, cyc, ezB)
	}
	var samples []sample
	raw, err := os.ReadFile(filepath.Join(dir, "workload.json"))
	if err == nil {
		err = json.Unmarshal(raw, &samples)
	}
	if err != nil {
		return row("NOWL", 0, 0, 0, 0) + " " + err.Error()
	}
	var rep struct{ TotalT uint64 }
	if b, err := os.ReadFile(filepath.Join(dir, "measurements.json")); err == nil {
		_ = json.Unmarshal(b, &rep)
	}
	z80Code := 0
	if b, err := os.ReadFile(filepath.Join(dir, "program.a80")); err == nil {
		if r, err := assemble("ORG 0x8000\n" + string(b)); err == nil {
			z80Code = codeBytes(r)
		}
	}
	src, err := os.ReadFile(source)
	if err != nil {
		return row("ERR", rep.TotalT, z80Code, 0, 0) + " " + err.Error()
	}
	hm, err := c89.CompileWithOpts(string(src), source, c89.CompileOpts{NoLibc: true, BaseDir: filepath.Dir(source), PointerBits: 24})
	if err != nil {
		return row("ERR", rep.TotalT, z80Code, 0, 0) + " " + err.Error()
	}
	opts := pipeline.DefaultOptions()
	opts.Backend, opts.EZ80Bare, opts.EZ80Origin, opts.AssertMode = "ez80", true, org, "none"
	opts.OptSize = *profile == "size"
	opts.ProfileMap = *profileOut != ""
	if *profileUse != "" {
		if p, err := blockprof.ReadProfile(filepath.Join(*profileUse, name+".prof.json")); err == nil {
			opts.BlockProfile = p
		}
	}
	steps, err := pipeline.CompileHIRSteps(hm, opts)
	if err != nil {
		return row("ERR", rep.TotalT, z80Code, 0, 0) + " " + err.Error()
	}
	if *asmDir != "" {
		_ = os.WriteFile(filepath.Join(*asmDir, name+".asm"), []byte(steps.Assembly), 0o644)
	}
	res, err := assemble(steps.Assembly)
	if err != nil {
		return row("ASM", rep.TotalT, z80Code, 0, 0) + " " + err.Error()
	}
	ezCode := codeBytes(res)
	entry, ok := sym(res.Symbols, "execute")
	if !ok {
		return row("NOENT", rep.TotalT, z80Code, 0, ezCode)
	}
	bus := &ez80emu.FlatBus{}
	c := ez80emu.New(agonBus{bus})
	total := uint64(0)
	var counts blockprof.Counts
	if *profileOut != "" {
		counts = blockprof.Counts{}
	}
	for k, s := range samples {
		bus.Load(org, res.Binary)
		for n, data := range s.Inputs {
			a, ok := sym(res.Symbols, n)
			if !ok {
				return row("NOSYM", rep.TotalT, z80Code, 0, ezCode) + " " + n
			}
			bus.Load(uint32(a), data)
		}
		ra, ok := sym(res.Symbols, "result")
		if !ok {
			return row("NOSYM", rep.TotalT, z80Code, 0, ezCode) + " result"
		}
		bus.Mem[ra], bus.Mem[ra+1] = 0xEF, 0xBE
		c.Reset()
		c.ADL = true
		p := pipeline.EZ80PoisonPattern(k)
		rep3 := func(b byte) uint32 { return uint32(b)<<16 | uint32(b^0xFF)<<8 | uint32(b) }
		c.HL, c.DE, c.BC, c.IX, c.IY = rep3(p[0]), rep3(p[1]), rep3(p[2]), rep3(p[3]), rep3(p[4])
		c.HL_, c.DE_, c.BC_, c.A = rep3(p[5]), rep3(p[6]), rep3(p[7]), p[8]
		// CALL execute from a sentinel: push the 3-byte return address.
		c.SPL = stackTop - 3
		ret := uint32(sentinel)
		bus.Mem[stackTop-3], bus.Mem[stackTop-2], bus.Mem[stackTop-1] = byte(ret), byte(ret>>8), byte(ret>>16)
		c.PC = uint32(entry)
		start := c.Cycles
		trapped := false
		c.OnTrap = func(*ez80emu.CPU, uint32) bool { trapped = true; return true }
		for steps := 0; steps < 20_000_000 && c.PC != sentinel && !trapped && !c.Halted; steps++ {
			if counts != nil {
				counts[c.PC&0xFFFFFF]++
			}
			c.Step()
		}
		if c.PC != sentinel || c.SPL != stackTop {
			return row("FAIL", rep.TotalT, z80Code, 0, ezCode) + fmt.Sprintf(" sample %s: return PC/SP %06X/%06X", s.ID, c.PC, c.SPL)
		}
		total += c.Cycles - start
		if got := binary.LittleEndian.Uint16(bus.Mem[ra : ra+2]); got != s.Want {
			return row("FAIL", rep.TotalT, z80Code, 0, ezCode) + fmt.Sprintf(" sample %s: result %d want %d", s.ID, got, s.Want)
		}
		for n, want := range s.After {
			a, _ := sym(res.Symbols, n)
			if string(bus.Mem[a:a+len(want)]) != string(want) {
				return row("FAIL", rep.TotalT, z80Code, 0, ezCode) + fmt.Sprintf(" sample %s: memory %s", s.ID, n)
			}
		}
	}
	if counts != nil && steps.BlockMap != nil {
		_ = blockprof.WriteJSON(filepath.Join(*profileOut, name+".prof.json"), blockprof.Fold(steps.BlockMap, res.Symbols, counts))
	}
	status := "PASS"
	if len(steps.ProfileWarnings) > 0 {
		fmt.Fprintf(os.Stderr, "%s: %d profile warnings, first: %s\n", name, len(steps.ProfileWarnings), steps.ProfileWarnings[0])
	}
	return row(status, rep.TotalT, z80Code, int(total), ezCode)
}
