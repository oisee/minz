package pipeline

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/blockprof"
	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/z80asm"
)

// Measured block profiles (ADR 0056 Stage D): map -> count -> fold round
// trips on the three targets, stale-profile detection, determinism, and
// profiles that must never change what a program computes.

const blockProfileProgram = `
global acc: u16 = 0
global spare: u16 = 0
global na: u8 = 12
global nb: u8 = 5
global nz: u8 = 0
fun walk(n: u8, k: u16) -> u16 {
    var s: u16 = 0
    var i: u8 = 0
    while i < n {
        if (i & 3) == 0 {
            s = s + k
        } else {
            s = s + 1
        }
        i = i + 1
    }
    return s
}
fun run_all() -> void {
    acc = walk(na, STEP) + walk(nb, 3)
    spare = walk(nz, 9)
}
fun main() -> void {
    run_all()
}
`

func blockProfileOptions(target string) Options {
	opt := DefaultOptions()
	opt.AssertMode = "none"
	switch target {
	case "ez80":
		opt.Backend, opt.EZ80Bare, opt.EZ80Origin = "ez80", true, 0x040000
	case "z80n":
		opt.Backend = "z80n"
	}
	return opt
}

// compileBlockProfileProgram compiles the program with step k.
func compileBlockProfileProgram(t *testing.T, target string, k int, opt Options) Steps {
	t.Helper()
	src := strings.ReplaceAll(blockProfileProgram, "STEP", fmt.Sprint(k))
	po := nanz.ParseOpts{}
	if target == "ez80" {
		po.PointerBits = 24
	}
	hm, err := nanz.ParseWithOpts(src, "block_profile.nanz", po)
	if err != nil {
		t.Fatal(err)
	}
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	return steps
}

// runBlockProfileProgram assembles and runs the product, returning the two
// globals, per-address execution counts and the symbols.
func runBlockProfileProgram(t *testing.T, target, asm string) (uint16, uint16, blockprof.Counts, map[string]int, []byte) {
	t.Helper()
	counts := blockprof.Counts{}
	if target == "ez80" {
		res, err := z80asm.NewAssembler().AssembleString(asm)
		if err != nil || len(res.Errors) > 0 {
			t.Fatalf("assemble: %v %v", err, res.Errors)
		}
		bus := &ez80emu.FlatBus{}
		c := ez80emu.New(agonBus{bus})
		exit := false
		bus.In = func(uint16) byte { return 0xFF }
		bus.Out = func(port uint16, v byte) {
			if byte(port) == 0 {
				exit = true
			}
		}
		bus.Load(uint32(res.Origin), res.Binary)
		c.Reset()
		c.ADL = true
		c.SPL = 0x0AFF00
		c.PC = uint32(res.Origin)
		for !exit {
			if c.Cycles > 10_000_000 || c.Halted {
				t.Fatalf("no exit")
			}
			counts[c.PCAddr()]++
			c.Step()
		}
		rd := func(name string) uint16 {
			a := res.Symbols[name]
			return binary.LittleEndian.Uint16(bus.Mem[a : a+2])
		}
		return rd("acc"), rd("spare"), counts, res.Symbols, res.Binary
	}
	asmr := z80asm.NewAssembler()
	if target == "z80n" {
		asmr.SetCPUMode(z80asm.CPUModeZ80N)
	}
	res, err := asmr.AssembleString("ORG 0x8000\n" + asm)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("assemble: %v %v", err, res.Errors)
	}
	z := emulator.NewRemogattoZ80()
	if target == "z80n" {
		z.EnableZ80N()
	}
	mem := z.Memory()
	copy(mem[0x8000:], res.Binary)
	mem[0xeffe], mem[0xefff] = 0x00, 0xf1
	z.SetRegisters(emulator.Registers{PC: uint16(res.Symbols["run_all"]), SP: 0xeffe})
	for steps := 0; z.GetPC() != 0xf100; steps++ {
		if steps > 1_000_000 {
			t.Fatal("no return")
		}
		counts[uint32(z.GetPC())]++
		z.Step()
	}
	rd := func(name string) uint16 {
		a := res.Symbols[name]
		return binary.LittleEndian.Uint16(mem[a : a+2])
	}
	return rd("acc"), rd("spare"), counts, res.Symbols, res.Binary
}

var blockProfileTargets = []string{"z80", "z80n", "ez80"}

func TestBlockProfileRoundTrip(t *testing.T) {
	for _, target := range blockProfileTargets {
		t.Run(target, func(t *testing.T) {
			plain := compileBlockProfileProgram(t, target, 7, blockProfileOptions(target))
			opt := blockProfileOptions(target)
			opt.ProfileMap = true
			mapped := compileBlockProfileProgram(t, target, 7, opt)
			if mapped.BlockMap == nil {
				t.Fatal("no block map")
			}
			acc, spare, counts, syms, bin := runBlockProfileProgram(t, target, mapped.Assembly)
			_, _, _, _, plainBin := runBlockProfileProgram(t, target, plain.Assembly)
			if !bytes.Equal(bin, plainBin) {
				t.Fatal("--profile-map changed the assembled bytes")
			}
			// walk(12,7): i=0,4,8 add 7, else 1 -> 21+9 = 30; walk(5,3): 6+3 = 9.
			if acc != 39 || spare != 0 {
				t.Fatalf("acc %d spare %d, want 39 0", acc, spare)
			}
			prof := blockprof.Fold(mapped.BlockMap, syms, counts)
			fp := prof.Funcs["walk"]
			if fp == nil {
				t.Fatalf("walk not in profile: %s", blockprof.Marshal(prof))
			}
			if fp.Counts["entry"] != 3 {
				t.Fatalf("walk entry count %d, want 3: %v", fp.Counts["entry"], fp.Counts)
			}
			var got []uint64
			for _, n := range fp.Counts {
				got = append(got, n)
			}
			// Header 12+5+0 iterations + 3 entries = 20; body 17; the two
			// arms 3+2 = 5 and 9+3 = 12.
			for _, want := range []uint64{20, 17, 5, 12} {
				if !slices.Contains(got, want) {
					t.Errorf("no block ran %d times: %v (repaired %v, unmapped %v)", want, fp.Counts, fp.Repaired, fp.Unmapped)
				}
			}
			// Using the profile: same results, deterministic output, and a
			// second round measures the same counts (blocks keep their
			// identity, only addresses move).
			use := blockProfileOptions(target)
			use.BlockProfile = prof
			use.ProfileMap = true
			a := compileBlockProfileProgram(t, target, 7, use)
			b := compileBlockProfileProgram(t, target, 7, use)
			if a.Assembly != b.Assembly {
				t.Fatal("same input and profile gave different output")
			}
			if len(a.ProfileWarnings) != 0 {
				t.Fatalf("warnings with a fresh profile: %v", a.ProfileWarnings)
			}
			acc2, spare2, counts2, syms2, _ := runBlockProfileProgram(t, target, a.Assembly)
			if acc2 != acc || spare2 != spare {
				t.Fatalf("profile changed results: %d %d", acc2, spare2)
			}
			if prof2 := blockprof.Fold(a.BlockMap, syms2, counts2); !blockprof.Equal(prof, prof2) {
				t.Fatalf("round 2 profile differs:\n%s\n%s", blockprof.Marshal(prof), blockprof.Marshal(prof2))
			}
		})
	}
}

func TestBlockProfileStale(t *testing.T) {
	for _, target := range blockProfileTargets {
		t.Run(target, func(t *testing.T) {
			opt := blockProfileOptions(target)
			opt.ProfileMap = true
			mapped := compileBlockProfileProgram(t, target, 7, opt)
			_, _, counts, syms, _ := runBlockProfileProgram(t, target, mapped.Assembly)
			prof := blockprof.Fold(mapped.BlockMap, syms, counts)
			// A different constant changes run_all's MIR, not walk's.
			use := blockProfileOptions(target)
			use.BlockProfile = prof
			other := compileBlockProfileProgram(t, target, 6, use)
			stale := false
			for _, w := range other.ProfileWarnings {
				if strings.Contains(w, "walk") {
					t.Errorf("walk did not change but was reported: %s", w)
				}
				if strings.Contains(w, "run_all is stale") {
					stale = true
				}
			}
			if !stale {
				t.Fatalf("stale run_all not reported: %v", other.ProfileWarnings)
			}
			// A stale entry is not applied: the function compiles as with
			// no profile at all.
			plain := compileBlockProfileProgram(t, target, 6, blockProfileOptions(target))
			if fn := profileAsmFunction(other.Assembly, "run_all"); fn != profileAsmFunction(plain.Assembly, "run_all") {
				t.Fatalf("stale profile changed run_all:\n%s\n---\n%s", fn, profileAsmFunction(plain.Assembly, "run_all"))
			}
		})
	}
}

// profileAsmFunction returns the text of one function's body (its label to the
// next "; fun " header).
func profileAsmFunction(asm, name string) string {
	i := strings.Index(asm, "\n"+name+":")
	if i < 0 {
		return ""
	}
	rest := asm[i+1:]
	if j := strings.Index(rest, "\n; fun "); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

// TestBlockProfileRandomCounts: any profile of the right shape, with
// arbitrary counts, may change speed but never results. (The differential
// fuzzers run the same property through MZ_W94_RANDPROF.)
func TestBlockProfileRandomCounts(t *testing.T) {
	for _, target := range blockProfileTargets {
		t.Run(target, func(t *testing.T) {
			opt := blockProfileOptions(target)
			opt.ProfileMap = true
			mapped := compileBlockProfileProgram(t, target, 7, opt)
			rng := rand.New(rand.NewSource(94))
			distinct := map[string]bool{}
			for round := 0; round < 12; round++ {
				prof := &blockprof.Profile{Schema: blockprof.ProfileSchema, Funcs: map[string]*blockprof.FuncProfile{}}
				for _, f := range mapped.BlockMap.Funcs {
					fp := &blockprof.FuncProfile{Hash: f.Hash, Counts: map[string]uint64{}}
					for _, b := range f.Blocks {
						fp.Counts[b.Label] = uint64(rng.Int63n(1 << uint(rng.Intn(20))))
					}
					prof.Funcs[f.Name] = fp
				}
				use := blockProfileOptions(target)
				use.BlockProfile = prof
				s := compileBlockProfileProgram(t, target, 7, use)
				distinct[s.Assembly] = true
				acc, spare, _, _, _ := runBlockProfileProgram(t, target, s.Assembly)
				if acc != 39 || spare != 0 {
					t.Fatalf("round %d: acc %d spare %d, want 39 0\n%s", round, acc, spare, blockprof.Marshal(prof))
				}
			}
			t.Logf("%d distinct products from 12 random profiles", len(distinct))
		})
	}
}
