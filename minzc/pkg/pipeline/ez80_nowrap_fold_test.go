package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// The eZ80 address fold sym + (i + k) -> (sym+k) + i is exact only when
// i + k does not wrap at 16 bits (#370). It is made with a no-wrap proof
// (mir2 nowrap_range.go) and refused otherwise. Each function below has an
// index that does wrap for the asserted input; arr[0] = 7 is what a
// wrapping index reads, the unsafe fold reads past the array (0).
const ez80NoWrapRefusedSrc = `global arr: [u8; 4] = [7, 8, 9, 10]

// i < n with n unknown: i <= 65534, so i + 2 can wrap (i = 65534).
fun up_unknown(start: u16, n: u16) -> u8 {
    var s: u8 = 0
    var i: u16 = start
    while i < n {
        s = s + arr[i + 2]
        i = i + 1
    }
    return s
}

// A down-counting loop: i > 65534 leaves i = 65535, and i + 1 wraps.
fun down(n: u16) -> u8 {
    var s: u8 = 0
    var i: u16 = n
    while i > 65534 {
        s = s + arr[i + 1]
        i = i - 1
    }
    return s
}

// The bound is checked on the other branch: no fact for the access.
fun wrong_edge(i: u16) -> u8 {
    if i < 1000 {
        return 0
    }
    return arr[i + 3]
}

assert up_unknown(65534, 65535) == 7
assert up_unknown(0, 2) == 19
assert down(65535) == 7
assert wrong_edge(65533) == 7
assert wrong_edge(1000) == 0
`

func TestEZ80NoWrapFoldRefusedWhenIndexWraps(t *testing.T) {
	runEZ80Native(t, "nowrap_refused.nanz", ez80NoWrapRefusedSrc)
	for _, size := range []bool{false, true} {
		asm := ez80TestAssembly(t, "nowrap_refused.nanz", ez80NoWrapRefusedSrc, size)
		for _, folded := range []string{"arr+1", "arr+2", "arr+3"} {
			if strings.Contains(asm, folded) {
				t.Errorf("OptSize=%v: %q folded without a no-wrap proof", size, folded)
			}
		}
	}
}

// Proven cases: a counted loop under a clamped count (the C benchmark's
// window sum), a dominating compare against a constant, and a masked index.
const ez80NoWrapProvenSrc = `unsigned char source[256];
unsigned short n, result, limit;
unsigned char small[8] = {1, 2, 3, 4, 5, 6, 7, 8};

static void fill(void) {
    unsigned short k;
    for (k = 0; k < 256; ++k) source[k] = (unsigned char)(k * 3);
}

unsigned short window(unsigned short nn, unsigned short lim) {
    unsigned short s = 0, i, count = 0;
    fill();
    n = nn;
    limit = lim;
    if (n > 4) count = n - 4;
    if (count > limit) count = limit;
    for (i = 0; i < count; ++i) s += source[i + 4];
    result = s;
    return s;
}

unsigned char guarded(unsigned short i) {
    if (i < 4) return small[i + 3];
    return 0;
}

unsigned char masked(unsigned short i) {
    return small[(i & 3) + 2];
}

// assert window(10, 100) == 117
// assert window(10, 3) == 45
// assert window(3, 100) == 0
// assert guarded(0) == 4
// assert guarded(3) == 7
// assert guarded(65535) == 0
// assert masked(65535) == 6
// assert masked(4) == 3
`

func TestEZ80NoWrapFoldMadeWithProof(t *testing.T) {
	runEZ80Native(t, "nowrap_proven.c", ez80NoWrapProvenSrc)
	for _, size := range []bool{false, true} {
		asm := ez80TestAssembly(t, "nowrap_proven.c", ez80NoWrapProvenSrc, size)
		for _, folded := range []string{"source+4", "small+3", "small+2"} {
			if !strings.Contains(asm, folded) {
				t.Errorf("OptSize=%v: %q not folded although i + k cannot wrap", size, folded)
			}
		}
	}
}

func ez80TestAssembly(t *testing.T, name, src string, size bool) string {
	t.Helper()
	var hm *hir.Module
	var err error
	if strings.HasSuffix(name, ".c") {
		hm, err = c89.CompileWithOpts(src, name, c89.CompileOpts{NoLibc: true, PointerBits: 24})
	} else {
		hm, err = nanz.ParseWithOpts(src, name, nanz.ParseOpts{PointerBits: 24})
	}
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "none"
	opt.OptSize = size
	s, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatalf("%s (OptSize=%v): %v", name, size, err)
	}
	return s.Assembly
}
