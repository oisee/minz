// Command mzprof folds emulator execution counts into a block profile for
// mz --profile-use (ADR 0056 Stage D), and compares profiles.
//
//	mz prog.nanz -b ez80 --ez80-bare -o prog.asm --profile-map prog.map.json
//	mza -s prog.sym -o prog.bin prog.asm
//	mze80 -pc-counts prog.counts prog.bin        (Z80/Z80N: mze --profile prog.heat.json)
//	mzprof fold -map prog.map.json -sym prog.sym -counts prog.counts -o prog.prof.json
//	mz prog.nanz -b ez80 --ez80-bare -o prog2.asm --profile-use prog.prof.json
//
//	mzprof report -map prog.map.json -profile prog.prof.json
//	    every block: measured count, measured weight (per entry), static
//	    weight 8^min(depth,3)
//	mzprof diff a.prof.json b.prof.json
//	    exit 0 when the two profiles hold the same counts, 1 otherwise
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/minz/minzc/pkg/blockprof"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func usage(w io.Writer) int {
	fmt.Fprintln(w, "usage: mzprof fold -map M -sym S -counts C [-o OUT]\n       mzprof report -map M -profile P\n       mzprof diff A B")
	return 64
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return usage(stderr)
	}
	switch args[0] {
	case "fold":
		fs := flag.NewFlagSet("fold", flag.ContinueOnError)
		fs.SetOutput(stderr)
		mapPath := fs.String("map", "", "block map from mz --profile-map")
		symPath := fs.String("sym", "", "symbol file from mza -s")
		countsPath := fs.String("counts", "", "execution counts from mze80 -pc-counts or mze --profile")
		out := fs.String("o", "", "profile output (default stdout)")
		if fs.Parse(args[1:]) != nil || *mapPath == "" || *symPath == "" || *countsPath == "" {
			return usage(stderr)
		}
		m, err := blockprof.ReadMap(*mapPath)
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		sf, err := os.Open(*symPath)
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		syms, err := blockprof.ReadSymbols(sf)
		sf.Close()
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		counts, err := blockprof.ReadCountsFile(*countsPath)
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		p := blockprof.Fold(m, syms, counts)
		for _, name := range sortedFuncs(p) {
			if fp := p.Funcs[name]; len(fp.Unmapped) > 0 {
				fmt.Fprintf(stderr, "mzprof: %s: blocks not found in the symbols: %v\n", name, fp.Unmapped)
			}
		}
		if *out == "" {
			stdout.Write(blockprof.Marshal(p))
			return 0
		}
		if err := blockprof.WriteJSON(*out, p); err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		return 0
	case "report":
		fs := flag.NewFlagSet("report", flag.ContinueOnError)
		fs.SetOutput(stderr)
		mapPath := fs.String("map", "", "block map")
		profPath := fs.String("profile", "", "profile")
		if fs.Parse(args[1:]) != nil || *mapPath == "" || *profPath == "" {
			return usage(stderr)
		}
		m, err := blockprof.ReadMap(*mapPath)
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		p, err := blockprof.ReadProfile(*profPath)
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		report(stdout, m, p)
		return 0
	case "diff":
		if len(args) != 3 {
			return usage(stderr)
		}
		a, err := blockprof.ReadProfile(args[1])
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		b, err := blockprof.ReadProfile(args[2])
		if err != nil {
			fmt.Fprintln(stderr, "mzprof:", err)
			return 1
		}
		n := 0
		for _, name := range sortedFuncs(a, b) {
			fa, fb := a.Funcs[name], b.Funcs[name]
			switch {
			case fa == nil || fb == nil:
				fmt.Fprintf(stdout, "%s: only in one profile\n", name)
				n++
			case fa.Hash != fb.Hash:
				fmt.Fprintf(stdout, "%s: hash %s vs %s\n", name, fa.Hash, fb.Hash)
				n++
			default:
				labels := map[string]bool{}
				for l := range fa.Counts {
					labels[l] = true
				}
				for l := range fb.Counts {
					labels[l] = true
				}
				var keys []string
				for l := range labels {
					keys = append(keys, l)
				}
				sort.Strings(keys)
				for _, l := range keys {
					if fa.Counts[l] != fb.Counts[l] {
						fmt.Fprintf(stdout, "%s %s: %d vs %d\n", name, l, fa.Counts[l], fb.Counts[l])
						n++
					}
				}
			}
		}
		if n > 0 {
			return 1
		}
		fmt.Fprintln(stdout, "identical")
		return 0
	}
	return usage(stderr)
}

func sortedFuncs(ps ...*blockprof.Profile) []string {
	seen := map[string]bool{}
	var out []string
	for _, p := range ps {
		for name := range p.Funcs {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	sort.Strings(out)
	return out
}

// report prints, per block, the measured count, the count per function
// entry, and the static weight 8^min(depth,3) it replaces.
func report(w io.Writer, m *blockprof.Map, p *blockprof.Profile) {
	fmt.Fprintf(w, "%-28s %-24s %5s %12s %10s %6s\n", "function", "block", "depth", "count", "perEntry", "static")
	for _, f := range m.Funcs {
		fp := p.Funcs[f.Name]
		if fp == nil || fp.Hash != f.Hash || len(f.Blocks) == 0 {
			continue
		}
		entry := fp.Counts[f.Blocks[0].Label]
		if entry == 0 {
			continue
		}
		for _, b := range f.Blocks {
			static := 1
			for i := 0; i < b.Depth && i < 3; i++ {
				static *= 8
			}
			c := fp.Counts[b.Label]
			fmt.Fprintf(w, "%-28s %-24s %5d %12d %10.2f %6d\n", f.Name, b.Label, b.Depth, c, float64(c)/float64(entry), static)
		}
	}
}
