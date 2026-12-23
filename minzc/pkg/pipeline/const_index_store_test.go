package pipeline

import (
	"strings"
	"testing"
)

// constIndexCases store to and load from constant indices of global byte and
// word arrays. The MIR2 VM is the oracle; the Z80 must agree, and the
// addresses must be folded to `sym + k` displacements.
var constIndexCases = map[string]asmOperandCase{
	"byte_updates": {
		src: `global tab: [u8; 8]
global v: u8
global result: u16
fun execute() {
    tab[1] = tab[1] + v
    tab[3] = tab[3] + v
    tab[5] = tab[5] + v
    tab[7] = tab[7] + v
    tab[0] = 9
    result = u16(tab[0]) + u16(tab[1]) + u16(tab[3]) * 3 + u16(tab[5]) * 5 + u16(tab[7]) * 7 + u16(tab[2])
}
`,
		globals: map[string][]byte{"tab": {1, 2, 3, 4, 5, 6, 7, 8}, "v": {10}, "result": {0xef, 0xbe}},
	},
	"word_updates": {
		src: `global wtab: [u16; 8]
global v: u16
global result: u16
fun execute() {
    wtab[2] = wtab[2] + v
    wtab[5] = wtab[5] + v
    wtab[7] = 0x1234
    result = wtab[2] + wtab[5] * 3 + wtab[7] + wtab[4]
}
`,
		globals: map[string][]byte{"wtab": {1, 0, 2, 0, 3, 0, 4, 0, 5, 0, 6, 1, 7, 0, 8, 0}, "v": {0x10, 0x02}, "result": {0xef, 0xbe}},
	},
	// The index is only constant after the frontend's constant folding.
	"folded_index": {
		src: `global tab: [u8; 8]
global wtab: [u16; 4]
global result: u16
fun execute() {
    let k: u8 = 2
    tab[k + 3] = tab[k + 3] + 1
    wtab[k + 1] = wtab[k] + 5
    result = u16(tab[5]) + wtab[3]
}
`,
		globals: map[string][]byte{"tab": {1, 2, 3, 4, 5, 6, 7, 8}, "wtab": {1, 0, 2, 0, 3, 1, 4, 0}, "result": {0xef, 0xbe}},
	},
}

func TestConstIndexStoreValue(t *testing.T) {
	for name, c := range constIndexCases {
		t.Run(name, func(t *testing.T) {
			b := asmOperandBuildCase(t, c)
			want := asmOperandVMResult(t, b.raw, c.globals)
			if got := asmOperandVMResult(t, b.final, c.globals); got != want {
				t.Fatalf("MIR2 VM disagrees with itself: raw=%d final=%d", want, got)
			}
			if got := asmOperandZ80Result(t, b, c.globals); got != want {
				t.Fatalf("Z80=%d, MIR2 VM=%d", got, want)
			}
		})
	}
}

// TestConstIndexStoreAddressFolded: a constant-index store addresses the
// element directly; no index is materialised and added at run time.
func TestConstIndexStoreAddressFolded(t *testing.T) {
	src := `global tab: [u8; 8]
global wtab: [u16; 8]
fun upd(v: u8) {
  tab[1] = tab[1] + v
  tab[3] = tab[3] + v
  tab[5] = tab[5] + v
  tab[7] = tab[7] + v
}
fun wupd(v: u16) {
  wtab[2] = wtab[2] + v
  wtab[5] = wtab[5] + v
}
fun main() {
  upd(2)
  wupd(7)
}
`
	s, err := exactCompile(t, src)
	if err != nil {
		t.Fatal(err)
	}
	fn := func(name string) string {
		i := strings.Index(s.Assembly, "\n"+name+":")
		if i < 0 {
			t.Fatalf("no %s in\n%s", name, s.Assembly)
		}
		rest := s.Assembly[i:]
		return rest[:strings.Index(rest, "RET\n")]
	}
	body := fn("upd") + fn("wupd")
	if strings.Contains(body, "LD HL, tab\n") || strings.Contains(body, "LD HL, wtab\n") || strings.Contains(body, "tab^") {
		t.Fatalf("constant-index address computed at run time:\n%s", body)
	}
	for _, want := range []string{"tab + 1", "tab + 3", "tab + 5", "tab + 7", "LD (wtab + 4), ", "LD (wtab + 10), "} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q:\n%s", want, body)
		}
	}
}
