// Command mze80 runs a flat eZ80 binary on the pkg/ez80emu core.
//
// The binary is loaded at -org and started at -entry in ADL mode (or Z80 mode
// with -adl=false). It runs until it writes to the debug exit port. The debug
// ports follow fab-agon-emulator's contract (low address byte only, so
// `OUT (n),A` works), so the same test program runs in both:
//
//	OUT (00h),A   exit with A as the process exit code
//	OUT (30h),A   write A to stdout
//	OUT (40h),A   reset the cycle counter
//	OUT (41h..4Fh),A  print the cycles elapsed since the last OUT (40h)
//
// -poison starts with non-zero garbage in every register pair (all 24 bits),
// so a program that reads bits 16-23 it never wrote fails instead of seeing 0.
//
// Exit codes beyond the program's own: 2 cycle limit reached, 3 halted with
// interrupts disabled, 4 illegal instruction (TRAP), 64 usage error.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/blockprof"
	"github.com/minz/minzc/pkg/ez80emu"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

type hexFlag struct{ v uint32 }

func (h *hexFlag) String() string { return fmt.Sprintf("%06X", h.v) }
func (h *hexFlag) Set(s string) error {
	s = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(s, "0x"), "0X"), "$")
	v, err := strconv.ParseUint(s, 16, 32)
	h.v = uint32(v) & 0xFFFFFF
	return err
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mze80", flag.ContinueOnError)
	fs.SetOutput(stderr)
	org := &hexFlag{0x040000}
	entry := &hexFlag{}
	sp := &hexFlag{0x0C0000}
	fs.Var(org, "org", "load address (hex, default 040000)")
	fs.Var(entry, "entry", "start address (hex, default = org)")
	fs.Var(sp, "sp", "initial SPL (hex; SPS gets its low 16 bits)")
	adl := fs.Bool("adl", true, "start in ADL mode (false: Z80 mode)")
	madl := fs.Bool("madl", false, "start with MADL=1")
	mbase := fs.Uint("mbase", 0, "initial MBASE")
	maxCycles := fs.Uint64("max-cycles", 1_000_000_000, "stop with exit code 2 after this many cycles (0 = no limit)")
	wait := fs.Int("wait", 0, "wait states added to every memory access")
	trace := fs.Bool("trace", false, "print every instruction and the registers after it to stderr")
	stats := fs.Bool("stats", false, "print total cycles to stderr at exit")
	fill := fs.Int("fill", -1, "fill all 16 MB with this byte before loading (default: zero), to expose reads of memory the program never wrote")
	rom := fs.String("rom", "", "load this file at $000000 first (e.g. an Agon MOS image), so reads of flash see its contents")
	agonRAM := fs.Bool("agon-ram", false, "Agon Light 2 memory map: writes outside RAM $040000-$0BFFFF are dropped (flash and unmapped space)")
	pcCounts := fs.String("pc-counts", "", "write per-address instruction execution counts (\"ADDR COUNT\" lines, hex address) to this file at exit, for mzprof fold")
	poison := fs.Bool("poison", false, "start with distinct non-zero patterns in every register pair (HL DE BC IX IY and the alternate set, all 24 bits) and A, instead of zero")
	if err := fs.Parse(args); err != nil {
		return 64
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: mze80 [flags] program.bin")
		fs.PrintDefaults()
		return 64
	}
	data, err := os.ReadFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintln(stderr, "mze80:", err)
		return 64
	}

	out := bufio.NewWriter(stdout)
	defer out.Flush()

	bus := &ez80emu.FlatBus{}
	if *wait > 0 {
		bus.Regions = []ez80emu.WaitRegion{{Start: 0, End: 0xFFFFFF, Read: *wait, Write: *wait}}
	}
	if *fill >= 0 {
		for i := range bus.Mem {
			bus.Mem[i] = byte(*fill)
		}
	}
	if *rom != "" {
		romData, err := os.ReadFile(*rom)
		if err != nil {
			fmt.Fprintln(stderr, "mze80:", err)
			return 64
		}
		bus.Load(0, romData)
	}
	bus.Load(org.v, data)
	var cpuBus ez80emu.Bus = bus
	if *agonRAM {
		cpuBus = agonRAMBus{bus}
	}
	cpu := ez80emu.New(cpuBus)

	exitCode := -1
	var mark uint64
	bus.In = func(uint16) byte { return 0xFF }
	bus.Out = func(port uint16, v byte) {
		switch p := byte(port); {
		case p == 0x00:
			fmt.Fprintf(out, "Emulator shutdown triggered by writing 0x%x IO 0x0\n", v)
			exitCode = int(v)
		case p == 0x30:
			out.WriteByte(v)
		case p == 0x40:
			mark = cpu.Cycles
		case p&0xF0 == 0x40:
			fmt.Fprintf(out, "Debug OUT(0x%x): %d CPU cycles elapsed since last OUT(0x40)\n", p, cpu.Cycles-mark)
		}
	}
	trapped := false
	cpu.OnTrap = func(*ez80emu.CPU, uint32) bool {
		trapped = true
		return true
	}
	if *trace {
		cpu.Trace = func(c *ez80emu.CPU, start uint32, mn string) {
			fmt.Fprintf(stderr, "%06X %-18s %s\n", start, mn, c)
		}
	}

	cpu.ADL, cpu.MADL = *adl, *madl
	cpu.MBASE = byte(*mbase)
	start := org.v
	if flagSet(fs, "entry") {
		start = entry.v
	}
	if *adl {
		cpu.PC = start
	} else {
		cpu.PC = start & 0xFFFF
	}
	if *poison {
		// Same seeds as pkg/pipeline's eZ80 assert bootstrap (assertion 0).
		rep := func(b byte) uint32 { return uint32(b)<<16 | uint32(b^0xFF)<<8 | uint32(b) }
		cpu.HL, cpu.DE, cpu.BC = rep(0xA5), rep(0x5A), rep(0xC3)
		cpu.IX, cpu.IY = rep(0x3C), rep(0x96)
		cpu.HL_, cpu.DE_, cpu.BC_ = rep(0x69), rep(0xE1), rep(0x1E)
		cpu.A = 0xB4
	}
	cpu.SPL = sp.v
	cpu.SPS = uint16(sp.v)

	var counts []uint32
	if *pcCounts != "" {
		counts = make([]uint32, 1<<24)
	}
	code := 0
	for {
		if exitCode >= 0 {
			code = exitCode
			break
		}
		if trapped {
			fmt.Fprintf(stderr, "mze80: illegal instruction at %06X\n", cpu.TrapAddr)
			code = 4
			break
		}
		if cpu.Halted && !cpu.IEF1 {
			fmt.Fprintf(stderr, "mze80: halted with interrupts disabled at %06X\n", cpu.PCAddr())
			code = 3
			break
		}
		if *maxCycles != 0 && cpu.Cycles >= *maxCycles {
			fmt.Fprintf(stderr, "mze80: cycle limit %d reached at %06X\n", *maxCycles, cpu.PCAddr())
			code = 2
			break
		}
		if counts != nil && !cpu.Halted {
			if a := cpu.PCAddr() & 0xFFFFFF; counts[a] != ^uint32(0) {
				counts[a]++
			}
		}
		cpu.Step()
	}
	if counts != nil {
		if err := writeCounts(*pcCounts, counts); err != nil {
			fmt.Fprintln(stderr, "mze80:", err)
			return 64
		}
	}
	if *stats {
		fmt.Fprintf(stderr, "mze80: %d cycles\n", cpu.Cycles)
	}
	return code
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

// agonRAMBus drops writes outside the Agon's external RAM (-agon-ram).
type agonRAMBus struct{ *ez80emu.FlatBus }

func (b agonRAMBus) WriteMem(a uint32, v byte) {
	if a &= 0xFFFFFF; a >= 0x040000 && a < 0x0C0000 {
		b.FlatBus.WriteMem(a, v)
	}
}

// writeCounts writes the per-address execution counts in the blockprof
// format (ADR 0056 Stage D). A counter saturates at 2^32-1.
func writeCounts(path string, counts []uint32) error {
	c := blockprof.Counts{}
	for a, n := range counts {
		if n != 0 {
			c[uint32(a)] = uint64(n)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := blockprof.WriteCounts(f, c); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
