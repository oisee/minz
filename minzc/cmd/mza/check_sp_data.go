package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/minz/minzc/pkg/wcet"
	"github.com/minz/minzc/pkg/z80asm"
)

// spDataReport runs the SP-as-data check (docs/SP_Data_Check.md) on the
// assembled image.
func spDataReport(result *z80asm.Result, target z80asm.Target, file string) (*wcet.SPReport, error) {
	switch {
	case result.EZ80 || target == z80asm.TargetAgonLight2:
		return nil, fmt.Errorf("eZ80 code is not supported yet")
	case target == z80asm.TargetGameBoy:
		return nil, fmt.Errorf("the Game Boy CPU has other SP instructions; not supported")
	}
	next := target == z80asm.TargetZXNext
	prog, _, err := wcet.BuildAsm(result, next)
	if err != nil {
		return nil, err
	}
	name := "z80"
	if next {
		name = "z80n"
	}
	return wcet.CheckSPData(result, prog, file, name), nil
}

// writeSPData writes the JSON report to path and one "file:line: severity:
// message" line per finding and per gave-up place to stderr. It reports
// whether the check fails (an untolerated error, or warning when strict).
func writeSPData(result *z80asm.Result, target z80asm.Target, file, path string, strict bool, stderr io.Writer) (bool, error) {
	report, err := spDataReport(result, target, file)
	if err != nil {
		return false, fmt.Errorf("--check-sp-data: %w", err)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return false, err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0644); err != nil {
		return false, fmt.Errorf("write %s: %w", path, err)
	}
	for _, f := range report.Findings {
		sev := f.Severity
		msg := f.Message
		if f.Tolerated {
			sev = "note"
			msg = fmt.Sprintf("tolerated (%s): %s", toleration(f), msg)
		}
		if f.End.Line != f.Start.Line {
			msg += fmt.Sprintf(" [to line %d]", f.End.Line)
		}
		if len(f.Entries) > 0 {
			msg += fmt.Sprintf(" [entry %s]", f.Entries[0])
		}
		fmt.Fprintf(stderr, "%s:%d: %s: %s\n", file, f.Start.Line, sev, msg)
	}
	for _, g := range report.Summary.GaveUp {
		fmt.Fprintf(stderr, "%s:%d: note: sp-data check gave up (%s): %s\n", file, g.At.Line, g.Kind, g.Message)
	}
	s := report.Summary
	fmt.Fprintf(stderr, "%s: sp-data check: %d entries, %d windows, %d errors, %d warnings, %d notes (%d tolerated), %d places not followed\n",
		file, s.Entries, s.Windows, s.Untolerated.Error, s.Untolerated.Warning, s.Untolerated.Note, s.Tolerated, len(s.GaveUp))
	return report.Failed(strict), nil
}

func toleration(f wcet.SPFinding) string {
	switch {
	case f.GuardBytes > 0 && f.TolerateReason != "":
		return fmt.Sprintf("guard %d bytes; %s", f.GuardBytes, f.TolerateReason)
	case f.GuardBytes > 0:
		return fmt.Sprintf("guard %d bytes", f.GuardBytes)
	}
	return f.TolerateReason
}
