package pipeline

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
)

// Index sharing (adl_index_share.go): ptx[i] / ptx[i+1] / pty[i] share one
// scaled index, and the i+1 element is addressed from the i element. The
// adjacent rewrite needs a no-wrap proof: under "while i + 1 < n" the byte
// sum i+1 cannot wrap, under "while i < n" the sum i+2 can (i = 254), and
// that access must keep its wrapping index.
const ez80IndexShareSrc = `global ptx: [i16; 256]
global pty: [i16; 256]
global bv: [u8; 256]
global acc: i16 = 0

fun fill() -> void {
    var k: u8 = 0
    while k < 255 {
        ptx[k] = i16(k) * 3
        pty[k] = i16(k)
        bv[k] = k
        k = k + 1
    }
    bv[255] = 255
}

fun pairs(n: u8) -> i16 {
    acc = 0
    var i: u8 = 0
    while i + 1 < n {
        if bv[i] != 0 && bv[i + 1] != 0 {
            acc = acc + ptx[i] - pty[i] + ptx[i + 1] - pty[i + 1]
        }
        i = i + 1
    }
    return acc
}

fun wraps(n: u8) -> u16 {
    var s: u16 = 0
    var i: u8 = 0
    while i < n {
        s = s + u16(bv[i + 2])
        i = i + 1
    }
    return s
}

fun t_pairs() -> i16 {
    fill()
    return pairs(6)
}

fun t_wraps() -> u16 {
    fill()
    return wraps(255)
}

assert t_pairs() == 48
assert t_wraps() == 32639
`

func TestEZ80IndexShare(t *testing.T) {
	runEZ80Native(t, "index_share.nanz", ez80IndexShareSrc)
	// The MIR VM runs the asserts on the module after the rewrite.
	hm, err := nanz.ParseWithOpts(ez80IndexShareSrc, "index_share.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	hm.AssertStats = &hir.AssertStats{}
	opt := DefaultOptions()
	opt.Backend = "ez80"
	opt.AssertMode = "mir2"
	s, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	if hm.AssertStats.Executed == 0 || hm.AssertStats.Failed != 0 {
		t.Fatalf("mir2 asserts %+v", *hm.AssertStats)
	}
	fields := map[string]int{}
	for _, f := range s.MIR2Module.Funcs {
		for _, b := range f.Blocks {
			for _, x := range b.Insts {
				if x.Op == mir2.OpField {
					fields[f.Name]++
				}
			}
		}
	}
	if fields["pairs"] < 3 {
		t.Errorf("pairs: %d adjacent-element fields, want >= 3 (bv, ptx, pty at i+1)", fields["pairs"])
	}
	if fields["wraps"] != 0 {
		t.Errorf("wraps: %d fields; i+2 may wrap under i < n", fields["wraps"])
	}
}
