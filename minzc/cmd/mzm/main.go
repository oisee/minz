// Command mzm runs a compiled Meduza program (ADR 0060) from its manifest:
//
//	mz prog.nanz --meduza -o out/
//	mzm out/Name.meduza.json [-seed N] [-delay N] [-max T] [-trace] [-peek cpu:symbol:n]
//
// It prints why the run stopped and the state of every CPU; the exit status
// is 0 only when every CPU ended normally.
package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/meduza"
)

var mdResult = map[byte]string{0: "MD_OK", 1: "MD_EOF", 2: "MD_REJECTED", 3: "MD_EMPTY", 4: "MD_UNKNOWN"}

type peeks []string

func (p *peeks) String() string     { return strings.Join(*p, ",") }
func (p *peeks) Set(s string) error { *p = append(*p, s); return nil }

func main() {
	seed := flag.Uint64("seed", 0, "permutation mode with this seed (0: off)")
	delay := flag.Int("delay", 7, "with -seed: largest router delay per port access")
	maxT := flag.Int("max", 100_000_000, "T-state budget per CPU")
	trace := flag.Bool("trace", false, "print the port trace")
	var pk peeks
	flag.Var(&pk, "peek", "print n bytes at a symbol of a CPU's image after the run: cpu:symbol:n (reads Name.cpuN.sym next to the image)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: mzm Name.meduza.json [flags]")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() < 1 {
		flag.Usage()
		os.Exit(2)
	}
	path := flag.Arg(0)
	_ = flag.CommandLine.Parse(flag.Args()[1:]) // flags after the manifest; ExitOnError
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	opt := meduza.Options{}
	if *seed != 0 {
		opt.Perturb = &meduza.Perturb{Seed: *seed, MaxDelay: *delay}
	}
	m, mf, err := meduza.LoadManifest(path, opt)
	if err != nil {
		fmt.Fprintln(os.Stderr, "mzm:", err)
		os.Exit(2)
	}
	stop := m.Run(*maxT)
	fmt.Printf("%s: %v\n", mf.Program, stop)
	chans := map[byte]string{}
	for _, ch := range mf.Channels {
		chans[byte(ch.N)] = ch.Name
	}
	ok := stop == meduza.AllDone
	for _, c := range mf.CPUs {
		cpu := m.CPUs[c.CPU]
		state := "running"
		switch {
		case cpu.FailStop() != nil:
			f := cpu.FailStop()
			state = fmt.Sprintf("FAIL-STOP code %d (%s) on channel %d (%s)", f.Code, mdResult[f.Code], f.Select, chans[f.Select])
			ok = false
		case cpu.Exited():
			state = "exited"
		default:
			ok = false
		}
		fmt.Printf("  cpu%d %-16s T %-10d %s\n", c.CPU, c.Stage, cpu.Time(), state)
	}
	for _, e := range m.Errors {
		fmt.Printf("  protocol error: %v\n", e)
	}
	for _, p := range pk {
		if err := peek(m, mf, filepath.Dir(path), p); err != nil {
			fmt.Fprintln(os.Stderr, "mzm: -peek", p+":", err)
			ok = false
		}
	}
	if *trace {
		for _, e := range m.Trace {
			fmt.Println(e)
		}
	}
	if !ok {
		os.Exit(1)
	}
}

// peek prints n bytes at a symbol; addresses come from Name.cpuN.sym, which
// mz --meduza writes next to each image.
func peek(m *meduza.Machine, mf *meduza.Manifest, dir, spec string) error {
	parts := strings.Split(spec, ":")
	if len(parts) != 3 {
		return fmt.Errorf("want cpu:symbol:n")
	}
	cpu, err1 := strconv.Atoi(parts[0])
	n, err2 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || cpu < 0 || cpu >= len(m.CPUs) {
		return fmt.Errorf("want cpu:symbol:n")
	}
	var image string
	for _, c := range mf.CPUs {
		if c.CPU == cpu {
			image = c.Image
		}
	}
	syms, err := readSymbols(filepath.Join(dir, strings.TrimSuffix(image, ".bin")+".sym"))
	if err != nil {
		return err
	}
	a, ok := syms[parts[1]]
	if !ok {
		return fmt.Errorf("no symbol %s in cpu%d", parts[1], cpu)
	}
	fmt.Printf("  cpu%d %s @%04X:", cpu, parts[1], a)
	for i := 0; i < n; i++ {
		fmt.Printf(" %02X", m.CPUs[cpu].RAM[(a+i)&0xFFFF])
	}
	fmt.Println()
	return nil
}

// readSymbols reads a "name address" per line symbol file.
func readSymbols(path string) (map[string]int, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	out := map[string]int{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) != 2 {
			continue
		}
		v, err := strconv.ParseInt(strings.TrimPrefix(fs[1], "0x"), 16, 32)
		if err == nil {
			out[fs[0]] = int(v)
		}
	}
	return out, sc.Err()
}
