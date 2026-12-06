package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/wcet"
	"github.com/minz/minzc/pkg/z80asm"
)

func TestCheckSPData(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "prog.a80")
	text := `    ORG $8000
main:
    LD (save), SP
    LD SP, table
    POP HL
    LD SP, (save)
    RET
save:  DW 0
table: DW 1
`
	if err := os.WriteFile(src, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
	result, err := z80asm.NewAssembler().AssembleFile(src)
	if err != nil || len(result.Errors) > 0 {
		t.Fatal(err, result.Errors)
	}
	out := filepath.Join(dir, "sp.json")
	var stderr bytes.Buffer
	failed, err := writeSPData(result, z80asm.TargetGeneric, "prog.a80", out, false, &stderr)
	if err != nil || failed {
		t.Fatalf("failed=%v err=%v", failed, err)
	}
	if !strings.HasPrefix(stderr.String(), "prog.a80:5: warning: SP is data from line 4") {
		t.Fatalf("stderr:\n%s", stderr.String())
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var r wcet.SPReport
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if r.Version != wcet.SPReportVersion || r.Summary.Untolerated.Warning != 1 || len(r.Summary.Assumptions) == 0 || r.Summary.GaveUp == nil {
		t.Fatalf("report %s", data)
	}
	// Strict mode fails on the warning.
	if failed, _ := writeSPData(result, z80asm.TargetGeneric, "prog.a80", out, true, &stderr); !failed {
		t.Fatal("strict mode passed a warning")
	}
	if _, err := spDataReport(result, z80asm.TargetAgonLight2, "prog.a80"); err == nil {
		t.Fatal("eZ80 accepted")
	}
}
