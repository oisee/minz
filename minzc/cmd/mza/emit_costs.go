package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/minz/minzc/pkg/wcet"
	"github.com/minz/minzc/pkg/z80asm"
)

// costReport bounds every function of the assembled image
// (docs/Cost_Report.md, "Assembly sources").
func costReport(result *z80asm.Result, target z80asm.Target) (*wcet.Report, []string, error) {
	switch {
	case result.EZ80 || target == z80asm.TargetAgonLight2:
		return nil, nil, fmt.Errorf("eZ80 code is not supported yet")
	case target == z80asm.TargetGameBoy:
		return nil, nil, fmt.Errorf("the Game Boy CPU has other timings; not supported")
	}
	next := target == z80asm.TargetZXNext
	prog, warnings, err := wcet.BuildAsm(result, next)
	if err != nil {
		return nil, nil, err
	}
	name := "z80"
	if next {
		name = "z80n"
	}
	return wcet.Analyze(prog, wcet.Facts{}, name), warnings, nil
}

// writeCosts writes the JSON report and, when listing is set, a listing
// with a "; cost:" line before the first instruction of every function.
func writeCosts(result *z80asm.Result, target z80asm.Target, path, listing string) error {
	report, warnings, err := costReport(result, target)
	if err != nil {
		return fmt.Errorf("--emit-costs: %w", err)
	}
	for _, w := range warnings {
		fmt.Fprintf(os.Stderr, "Warning: --emit-costs: %s\n", w)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0644); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if listing == "" {
		return nil
	}
	return os.WriteFile(listing, []byte(annotatedListing(result, report)), 0644)
}

// annotatedListing is the assembly listing (address, bytes, source) with each
// function's "; cost:" line before its first instruction. The source file
// itself is never changed.
func annotatedListing(result *z80asm.Result, report *wcet.Report) string {
	byAddr := map[int][]wcet.FuncCost{}
	for _, f := range report.Functions {
		byAddr[f.Address] = append(byAddr[f.Address], f)
	}
	var b strings.Builder
	done := map[int]bool{}
	for _, line := range result.Listing {
		if fs := byAddr[line.Address]; len(fs) > 0 && len(line.Bytes) > 0 && line.Directive == "" && !done[line.Address] {
			done[line.Address] = true
			sort.Slice(fs, func(i, j int) bool { return fs[i].Name < fs[j].Name })
			for _, f := range fs {
				fmt.Fprintf(&b, "%-20s%s\n", "", strings.Replace(f.Comment(), "; cost:", "; cost "+f.Name+":", 1))
			}
		}
		hex := make([]string, len(line.Bytes))
		for i, x := range line.Bytes {
			hex[i] = fmt.Sprintf("%02X", x)
		}
		if len(line.Bytes) > 0 {
			fmt.Fprintf(&b, "%04X  %-12s  %s\n", line.Address, strings.Join(hex, " "), line.SourceLine)
		} else {
			fmt.Fprintf(&b, "%-20s%s\n", "", line.SourceLine)
		}
	}
	return b.String()
}
