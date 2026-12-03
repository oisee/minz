package blockprof

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCountsRoundTrip(t *testing.T) {
	c := Counts{0x040010: 3, 0x8000: 1, 0x040000: 7}
	var buf bytes.Buffer
	if err := WriteCounts(&buf, c); err != nil {
		t.Fatal(err)
	}
	if buf.String() != "008000 1\n040000 7\n040010 3\n" {
		t.Fatalf("counts text %q", buf.String())
	}
	back, err := ReadCounts(&buf)
	if err != nil || len(back) != 3 || back[0x040010] != 3 {
		t.Fatalf("read back %v %v", back, err)
	}
	// mze --profile heatmap JSON.
	dir := t.TempDir()
	p := filepath.Join(dir, "heat.json")
	if err := os.WriteFile(p, []byte(`{"meta":{},"exec":{"8000":5,"8003":2}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	heat, err := ReadCountsFile(p)
	if err != nil || heat[0x8000] != 5 || heat[0x8003] != 2 {
		t.Fatalf("heatmap %v %v", heat, err)
	}
}

func TestReadSymbols(t *testing.T) {
	syms, err := ReadSymbols(strings.NewReader("f.f_head = $040091 (262289)\nf          = $04008F (262287)\n"))
	if err != nil || syms["f.f_head"] != 0x040091 || syms["f"] != 0x04008F {
		t.Fatalf("%v %v", syms, err)
	}
}

func TestFold(t *testing.T) {
	m := &Map{Schema: MapSchema, Funcs: []FuncMap{{Name: "f", Hash: "h", Blocks: []BlockMap{
		{Label: "entry", Succs: []string{"head"}, Syms: []string{"f"}},
		// head's test was folded into the latch (a DJNZ): its address runs
		// once per entry only, the flow bound raises it.
		{Label: "head", Depth: 1, Succs: []string{"body", "exit"}, Syms: []string{"f.h"}},
		{Label: "body", Depth: 1, Succs: []string{"head"}, Syms: []string{"f.b"}},
		{Label: "empty", Succs: []string{"exit"}, Syms: []string{"f.e"}},
		{Label: "exit", Syms: []string{"f.x"}},
		{Label: "gone", Syms: []string{"f.g"}},
	}}}}
	syms := map[string]int{"f": 0x10, "f.h": 0x12, "f.b": 0x14, "f.e": 0x20, "f.x": 0x20}
	counts := Counts{0x10: 2, 0x12: 2, 0x14: 50, 0x20: 2}
	p := Fold(m, syms, counts)
	fp := p.Funcs["f"]
	want := map[string]uint64{"entry": 2, "head": 52, "body": 50, "empty": 2, "exit": 2, "gone": 0}
	for l, n := range want {
		if fp.Counts[l] != n {
			t.Errorf("%s: %d, want %d (%v)", l, fp.Counts[l], n, fp.Counts)
		}
	}
	if strings.Join(fp.Unmapped, ",") != "gone" || strings.Join(fp.Shared, ",") != "empty,exit" {
		t.Fatalf("unmapped %v shared %v", fp.Unmapped, fp.Shared)
	}
	if !strings.Contains(strings.Join(fp.Repaired, ","), "head") {
		t.Fatalf("repaired %v", fp.Repaired)
	}
	if !Equal(p, Fold(m, syms, counts)) {
		t.Fatal("fold is not deterministic")
	}
}

// An empty block that shares its successor's address must not feed a flow
// bound: its address count is its successor's count, not its own.
func TestFoldSharedEmptyArm(t *testing.T) {
	m := &Map{Schema: MapSchema, Funcs: []FuncMap{{Name: "f", Hash: "h", Blocks: []BlockMap{
		{Label: "entry", Succs: []string{"head"}, Syms: []string{"f"}},
		{Label: "head", Succs: []string{"body", "exit"}, Syms: []string{"f.h"}},
		{Label: "body", Succs: []string{"then", "else"}, Syms: []string{"f.b"}},
		{Label: "then", Succs: []string{"join"}, Syms: []string{"f.t"}, Empty: true},
		{Label: "else", Succs: []string{"join"}, Syms: []string{"f.e"}},
		{Label: "join", Succs: []string{"head"}, Syms: []string{"f.j"}},
		{Label: "exit", Syms: []string{"f.x"}},
	}}}}
	// 10 iterations, 4 through then (empty: same address as join).
	syms := map[string]int{"f": 0, "f.h": 1, "f.b": 2, "f.e": 3, "f.t": 4, "f.j": 4, "f.x": 5}
	counts := Counts{0: 1, 1: 11, 2: 10, 3: 6, 4: 10, 5: 1}
	fp := Fold(m, syms, counts).Funcs["f"]
	if fp.Counts["head"] != 11 || fp.Counts["body"] != 10 || fp.Counts["join"] != 10 || fp.Counts["then"] != 4 {
		t.Fatalf("counts %v (repaired %v)", fp.Counts, fp.Repaired)
	}
}
