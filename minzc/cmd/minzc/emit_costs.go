package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/minz/minzc/pkg/pipeline"
	"github.com/minz/minzc/pkg/wcet"
)

// validateEmitCostsCLI refuses --emit-costs where no bound can be computed,
// before any compilation work.
func validateEmitCostsCLI(sourceFile string) error {
	if emitCosts == "" {
		return nil
	}
	switch backend {
	case "z80", "z80n":
	case "ez80":
		return fmt.Errorf("--emit-costs: -b ez80 is not supported yet")
	default:
		return fmt.Errorf("--emit-costs needs -b z80 or -b z80n (got -b %s)", backend)
	}
	if emitFormat != "" {
		return fmt.Errorf("--emit-costs cannot be combined with --emit=%s", emitFormat)
	}
	switch filepath.Ext(sourceFile) {
	case ".plm", ".nanz", ".minz", ".hir", ".lanz", ".lizp", ".pas", ".c", ".m", ".abap", ".frl":
		return nil
	}
	return fmt.Errorf("--emit-costs: %s is not compiled through the HIR pipeline", sourceFile)
}

// writeCostReport writes the JSON report and returns the assembly with a
// "; cost:" line under each function header.
func writeCostReport(steps pipeline.Steps, path string) (string, error) {
	report, err := pipeline.CostReport(steps)
	if err != nil {
		return "", fmt.Errorf("--emit-costs: %w", err)
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(path, append(data, '\n'), 0644); err != nil {
		return "", fmt.Errorf("write %s: %w", path, err)
	}
	return wcet.Annotate(steps.Assembly, report), nil
}
