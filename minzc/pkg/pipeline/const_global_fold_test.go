package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

func compileNanzAssembly(t *testing.T, source, file string) (string, hir.AssertStats) {
	t.Helper()
	hm, err := nanz.Parse(source, file)
	if err != nil {
		t.Fatal(err)
	}
	hm.AssertStats = &hir.AssertStats{}
	s, err := CompileHIRSteps(hm, DefaultOptions())
	if err != nil {
		t.Fatalf("compile: %v\nassert stats %+v", err, *hm.AssertStats)
	}
	return s.Assembly, *hm.AssertStats
}

// TestConstGlobalFoldsToImmediate: a top-level `const` is a value, not a
// variable: its reads are immediates and, when its address never escapes,
// it has no storage. It used to be a memory word read with LD HL,(LIMIT) on
// every pass of the loop.
func TestConstGlobalFoldsToImmediate(t *testing.T) {
	const source = `const LIMIT: u16 = 159
const STEP: u8 = 3
const NEG: i8 = -5
global hits: u16 = 0

fun count_up() -> u16 {
    hits = 0
    var i: u16 = 0
    while i < LIMIT {
        hits = hits + STEP as u16
        i = i + 1
    }
    return hits
}

fun offset(x: i8) -> i8 {
    return x + NEG
}

assert count_up() == 477
assert offset(2) == -3
`
	asm, stats := compileNanzAssembly(t, source, "const_fold.nanz")
	if stats.Executed != 4 || stats.Passed != 4 {
		t.Fatalf("assert stats = %+v", stats)
	}
	for _, name := range []string{"LIMIT", "STEP", "NEG"} {
		if strings.Contains(asm, name) {
			t.Errorf("%s is still a memory variable:\n%s", name, asm)
		}
	}
}

// TestConstGlobalKeepsStorageWhenAddressEscapes: a const whose address is
// passed on (or that inline assembly names) keeps its storage, and the reads
// through the pointer still see its value.
func TestConstGlobalKeepsStorageWhenAddressEscapes(t *testing.T) {
	const source = `const TABLE_BASE: u16 = 0x1234
const PORT: u8 = 0x5A

fun read_word(p: ^u16) -> u16 {
    return p^
}

fun via_pointer() -> u16 {
    return read_word(&TABLE_BASE)
}

fun via_asm() -> u8 {
    asm z80 (ret A) (clob all) {
        LD A, (PORT)
    }
}

assert via_pointer() == 0x1234
assert via_asm() == 0x5A via z80
`
	asm, stats := compileNanzAssembly(t, source, "const_escape.nanz")
	if stats.Executed != 3 || stats.Passed != 3 {
		t.Fatalf("assert stats = %+v", stats)
	}
	for _, label := range []string{"TABLE_BASE:", "PORT:"} {
		if !strings.Contains(asm, label) {
			t.Errorf("storage %s was dropped:\n%s", label, asm)
		}
	}
}
