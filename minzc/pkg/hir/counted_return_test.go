package hir_test

import (
	"testing"

	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/nanz"
)

// A counted loop whose body returns early keeps its DJNZ lowering: the
// return leaves the function, so the trip count and back edge are unchanged.
// Each function is checked against the same source lowered with counted
// loops disabled, on the raw MIR VM.
const countedReturnSource = `
fun lowbit(x: u8) -> u8 {
    var v: u8 = x
    var k: u8 = 0
    for i in 0..8 {
        if (v & 1) != 0 { return k }
        v = v >> 1
        k = k + 1
    }
    return 99
}

fun twomiss(x: u8, y: u8) -> u8 {
    var a: u8 = x
    var b: u8 = y
    var miss: u8 = 0
    for i in 0..8 {
        if (a & 1) != (b & 1) {
            miss = miss + 1
            if miss == 2 { return 0 }
        }
        a = a >> 1
        b = b >> 1
    }
    return 1
}

fun down(x: u8, k: u8) -> u8 {
    var n: u8 = k
    var a: u8 = x
    var s: u8 = 0
    while n != 0 {
        if a == 0 { return s + 100 }
        s = s + n
        a = a >> 1
        n = n - 1
    }
    return s + n
}

fun first(x: u8) -> u8 {
    for i in 0..8 {
        return x + 1
    }
    return 0
}

fun downfirst(k: u8) -> u8 {
    var n: u8 = k
    while n != 0 {
        return n
        n = n - 1
    }
    return 77
}
`

func TestCountedLoopWithEarlyReturn(t *testing.T) {
	h, err := nanz.Parse(countedReturnSource, "counted_return.nanz")
	if err != nil {
		t.Fatal(err)
	}
	on := hir.LowerModuleWithOptions(h, hir.LowerOptions{})
	off := hir.LowerModuleWithOptions(h, hir.LowerOptions{DisableCountedLoops: true})
	for _, m := range []*mir2.Module{on, off} {
		if err := mir2.Verify(m); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"lowbit", "twomiss", "down"} {
		djnz := false
		for _, b := range on.FuncByName(name).Blocks {
			if _, ok := b.Term.(*mir2.TermDJNZ); ok {
				djnz = true
			}
		}
		if !djnz {
			t.Errorf("%s: early return refused the counted (DJNZ) lowering", name)
		}
	}
	call := func(m *mir2.Module, name string, args ...int64) int64 {
		t.Helper()
		vs := make([]mir2.Value, len(args))
		for i, a := range args {
			vs[i] = mir2.Value{I: a}
		}
		got, err := mir2.NewVM(m).Call(name, vs)
		if err != nil || len(got) != 1 {
			t.Fatalf("%s%v: %v %v", name, args, got, err)
		}
		return got[0].I
	}
	for x := int64(0); x < 256; x++ {
		if a, b := call(on, "lowbit", x), call(off, "lowbit", x); a != b {
			t.Fatalf("lowbit(%d) = %d, want %d", x, a, b)
		}
		for _, y := range []int64{0, 1, 3, 0x80, 0xff, x ^ 1, x ^ 0x11, x} {
			if a, b := call(on, "twomiss", x, y), call(off, "twomiss", x, y); a != b {
				t.Fatalf("twomiss(%d,%d) = %d, want %d", x, y, a, b)
			}
		}
		if a, b := call(on, "first", x), call(off, "first", x); a != b {
			t.Fatalf("first(%d) = %d, want %d", x, a, b)
		}
		if a, b := call(on, "downfirst", x), call(off, "downfirst", x); a != b {
			t.Fatalf("downfirst(%d) = %d, want %d", x, a, b)
		}
		for _, k := range []int64{0, 1, 2, 7, 8, 9, 200, 255} {
			if a, b := call(on, "down", x, k), call(off, "down", x, k); a != b {
				t.Fatalf("down(%d,%d) = %d, want %d", x, k, a, b)
			}
		}
	}
}
