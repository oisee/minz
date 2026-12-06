package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/wcet"
	"github.com/minz/minzc/pkg/z80asm"
)

func TestEmitCosts(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "prog.a80")
	text := `    ORG $8000
main:
    CALL clear
    RET
clear:
    XOR A
    LD B, 4
.l:
    LD (HL), A
    INC HL
    DJNZ .l
    RET
`
	if err := os.WriteFile(src, []byte(text), 0644); err != nil {
		t.Fatal(err)
	}
	a := z80asm.NewAssembler()
	result, err := a.AssembleFile(src)
	if err != nil || len(result.Errors) > 0 {
		t.Fatal(err, result.Errors)
	}
	costs, listing := filepath.Join(dir, "costs.json"), filepath.Join(dir, "costs.lst")
	if err := writeCosts(result, z80asm.TargetGeneric, costs, listing); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(costs)
	if err != nil {
		t.Fatal(err)
	}
	var r wcet.Report
	if err := json.Unmarshal(data, &r); err != nil {
		t.Fatal(err)
	}
	if r.Mode != "mza" || r.Target != "z80" || len(r.Assumptions) == 0 || len(r.Functions) != 2 {
		t.Fatalf("report %s", data)
	}
	clear, _ := r.Function("clear")
	want := int64(4 + 7 + 3*(7+6+13) + 7 + 6 + 8 + 10)
	if clear.Max == nil || *clear.Max != want || clear.Min != want || clear.Address != 0x8004 || clear.Size != 8 {
		t.Fatalf("clear %+v, want %d", clear, want)
	}
	lst, err := os.ReadFile(listing)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(lst), "; cost clear: 120..120 T\n8004") {
		t.Fatalf("listing:\n%s", lst)
	}
	src2, _ := os.ReadFile(src)
	if string(src2) != text {
		t.Fatal("source changed")
	}
	if _, _, err := costReport(result, z80asm.TargetAgonLight2); err == nil {
		t.Fatal("eZ80 accepted")
	}
}
