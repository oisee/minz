package mir2

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/blockprof"
)

func TestInsertProfileProbes(t *testing.T) {
	asm := strings.Join([]string{
		"; fun fw() ; clobbers: A",
		"fw:",
		"    LD A, 3",
		".fw_head:",
		"    DEC A",
		"    RET Z",
		".fw_body:",
		"    NOP",
		"    ; loop rotation: test of head repeated at the back edge",
		"    DEC A",
		"    JR NZ, .fw_body",
		"    RET",
		"_spill_x: DB 0",
	}, "\n")
	funcs := []blockprof.FuncMap{{Name: "fw", Hash: "h", Blocks: []blockprof.BlockMap{
		{Label: "entry", Syms: []string{"fw"}},
		{Label: "head", Depth: 1, Syms: []string{".fw_head"}},
		{Label: "body", Depth: 1, Syms: []string{".fw_body"}},
		{Label: "gone", Syms: []string{".fw_gone"}},
	}}}
	out, m := InsertProfileProbes(asm, funcs)
	want := [][]string{{"fw"}, {"fw.fw_head", "fw.__prof_rot0"}, {"fw.fw_body"}, nil}
	for i, b := range m[0].Blocks {
		if strings.Join(b.Syms, ",") != strings.Join(want[i], ",") {
			t.Errorf("%s: syms %v, want %v", b.Label, b.Syms, want[i])
		}
	}
	if m[0].Blocks[2].Empty || m[0].Blocks[1].Empty {
		t.Fatal("blocks with code marked empty")
	}
	if !strings.Contains(out, "back edge\n.__prof_rot0:\n    DEC A") {
		t.Fatalf("probe not placed after the marker:\n%s", out)
	}
	// Idempotent: a second pass replaces the probes.
	again, m2 := InsertProfileProbes(out, funcs)
	if again != out || strings.Join(m2[0].Blocks[1].Syms, ",") != "fw.fw_head,fw.__prof_rot0" {
		t.Fatalf("second pass changed the text or the map:\n%q\n%q\n%v", again, out, m2)
	}
	// Removing the probes gives back the input.
	var kept []string
	for _, l := range strings.Split(out, "\n") {
		if !strings.HasPrefix(l, ".__prof_rot") {
			kept = append(kept, l)
		}
	}
	if strings.Join(kept, "\n") != asm {
		t.Fatal("probes changed other lines")
	}
}

func TestMeasuredBlockWeights(t *testing.T) {
	f := &Func{Name: "g", Blocks: []*Block{
		{Label: "entry", Term: &TermJmp{Target: "head"}},
		{Label: "head", Term: &TermBrIf{Then: "body", Else: "exit"}},
		{Label: "body", Term: &TermJmp{Target: "head"}},
		{Label: "lost", Term: &TermJmp{Target: "exit"}},
		{Label: "exit", Term: &TermRet{}},
	}}
	counts := map[string]uint64{"entry": 10, "head": 1010, "body": 1000, "exit": 10, "lost": 0}
	w := MeasuredBlockWeights(f, counts, nil, 64)
	if w["entry"] != 1 || w["head"] != 64 || w["body"] != 64 || w["exit"] != 1 || w["lost"] != 1 {
		t.Fatalf("weights %v", w)
	}
	if w := MeasuredBlockWeights(f, counts, nil, 4096); w["head"] != 101 || w["body"] != 100 {
		t.Fatalf("uncapped weights %v", w)
	}
	if w := MeasuredBlockWeights(f, map[string]uint64{"head": 5}, nil, 64); w != nil {
		t.Fatalf("an entry that never ran must give no weights, got %v", w)
	}
	// An unlocated block weighs as much as its heaviest located predecessor.
	if w := MeasuredBlockWeights(f, map[string]uint64{"entry": 1, "head": 9, "body": 8}, []string{"exit"}, 64); w["exit"] != 9 {
		t.Fatalf("unmapped exit weight %d, want 9 (from head)", w["exit"])
	}
}
