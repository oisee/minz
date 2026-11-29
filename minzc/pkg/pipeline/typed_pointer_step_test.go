package pipeline

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// ADR 0055: a typed pointer names the unit of a step. p.next(), p.prev(),
// p.step(n) move by elements, p.bytes(n) by bytes; bare p ± n on a pointer
// whose pointee is wider than a byte is refused.

// typedPointerStepSource exercises each form on ^u8, ^u16, ^i16, a struct
// pointer and a pointer to pointer, and checks p.step(n)^ == p[n] for
// negative and positive n. The pointer table is filled at run time so the
// same source runs with 16-bit (Z80) and 24-bit (eZ80 ADL) pointers.
const typedPointerStepSource = `struct Pt { x: u8, y: u16 }
global pts: [Pt; 4] = [Pt { x: 1, y: 10 }, Pt { x: 2, y: 20 }, Pt { x: 3, y: 30 }, Pt { x: 4, y: 40 }]
global ws: [u16; 4] = [100, 200, 300, 400]
global hs: [i16; 6] = [-1, -2, -3, -4, -5, -6]
global bs: [u8; 4] = [1, 2, 3, 4]
global wp: [^u16; 3]

fun b_forms(n: u8) -> u8 {
    let p: ^u8 = &bs[1]
    return p.next()^ + p.prev()^ + p.step(n)^ + p.bytes(n)^
}
fun b_plus(n: u8) -> u8 {
    let p: ^u8 = &bs[0]
    let q: ^u8 = p + n
    return q^
}
fun w_next() -> u16 {
    let p: ^u16 = &ws[0]
    return p.next()^
}
fun w_prev() -> u16 {
    let p: ^u16 = &ws[3]
    return p.prev()^
}
fun w_step(n: u8) -> u16 {
    let p: ^u16 = &ws[0]
    return p.step(n)^
}
fun w_bytes(n: u8) -> u16 {
    let p: ^u16 = &ws[0]
    return p.bytes(n)^
}
fun w_walk() -> u16 {
    var p: ^u16 = &ws[0]
    var s: u16 = 0
    for i in 0..4 {
        s = s + p^
        p = p.next()
    }
    return s
}
fun w_back() -> u16 {
    var p: ^u16 = &ws[3]
    var s: u16 = 0
    for i in 0..3 {
        p = p.prev()
        s = s + p^
    }
    return s
}
fun h_step8(n: i8) -> i16 {
    let p: ^i16 = &hs[3]
    return p.step(n)^
}
fun h_step16(n: i16) -> i16 {
    let p: ^i16 = &hs[3]
    return p.step(n)^
}
fun h_index16(n: i16) -> i16 {
    let p: ^i16 = &hs[3]
    return p[n]
}
fun h_same(n: i16) -> bool {
    let p: ^i16 = &hs[3]
    return p.step(n)^ == p[n]
}
fun h_lit() -> i16 {
    let p: ^i16 = &hs[3]
    return p.step(-2)^ + p.step(2)^
}
fun h_bytes() -> i16 {
    let p: ^i16 = &hs[3]
    return p.bytes(-2)^
}
fun s_step(n: u8) -> u8 {
    let p: ^Pt = &pts[0]
    let q: ^Pt = p.step(n)
    return q.x
}
fun s_next2() -> u16 {
    let p: ^Pt = &pts[0]
    let q: ^Pt = p.next().next()
    return q.y
}
fun s_prev() -> u8 {
    let p: ^Pt = &pts[3]
    let q: ^Pt = p.prev()
    return q.x
}
fun s_bytes() -> u8 {
    let p: ^Pt = &pts[0]
    let q: ^Pt = p.bytes(3)
    return q.x
}
fun pp_step(n: u8) -> u16 {
    wp[0] = &ws[0]
    wp[1] = &ws[1]
    wp[2] = &ws[2]
    let q: ^^u16 = &wp[0]
    let r: ^u16 = q.step(n)^
    let s: ^u16 = q.next()^
    return r^ + s^
}
assert b_forms(2) == 12
assert b_plus(3) == 4
assert w_next() == 200
assert w_prev() == 300
assert w_step(2) == 300
assert w_step(0) == 100
assert w_bytes(2) == 200
assert w_walk() == 1000
assert w_back() == 600
assert h_step8(-1) == -3
assert h_step8(-3) == -1
assert h_step8(2) == -6
assert h_step16(-2) == -2
assert h_step16(1) == -5
assert h_index16(-2) == -2
assert h_same(-3) == true
assert h_same(2) == true
assert h_lit() == -8
assert h_bytes() == -3
assert s_step(2) == 3
assert s_next2() == 30
assert s_prev() == 3
assert s_bytes() == 2
assert pp_step(2) == 500
`

func TestTypedPointerStepVMZ80(t *testing.T) {
	stats := runNanzAsserts(t, typedPointerStepSource, "typed_pointer_step.nanz")
	if stats.Failed != 0 || stats.Executed != 48 {
		t.Fatalf("assert stats = %+v", stats)
	}
}

func TestTypedPointerStepEZ80(t *testing.T) {
	runEZ80Native(t, "typed_pointer_step.nanz", typedPointerStepSource)
}

// The S01 finding (eZ80 scene port): hp + u16(i) on ^i16 added bytes while
// hp[i] scaled. The bare form is now refused; .step is the element walk the
// author meant and .bytes keeps the old meaning.
func TestTypedPointerS01Repro(t *testing.T) {
	const prefix = `global hz: [i16; 8] = [10, 11, 12, 13, 14, 15, 16, 17]
fun idx(i: u8) -> i16 {
    let hp: ^i16 = &hz[0]
    return hp[i]
}
fun plus(i: u8) -> i16 {
    let hp: ^i16 = &hz[0]
`
	_, err := nanz.Parse(prefix+"    let q: ^i16 = hp + u16(i)\n    return q^\n}\nassert plus(3) == 13\n", "s01.nanz")
	if err == nil || !strings.Contains(err.Error(), "s01.nanz:8:22: pointer arithmetic on ^i16 is ambiguous") {
		t.Fatalf("s01 bare add not refused at its position: %v", err)
	}
	fixed := prefix + `    let q: ^i16 = hp.step(u16(i))
    return q^
}
fun plus_bytes(i: u8) -> i16 {
    let hp: ^i16 = &hz[0]
    let q: ^i16 = hp.bytes(u16(i))
    return q^
}
assert idx(3) == 13
assert plus(3) == 13
assert plus_bytes(3) == 3072
`
	if stats := runNanzAsserts(t, fixed, "s01.nanz"); stats.Failed != 0 || stats.Executed != 6 {
		t.Fatalf("assert stats = %+v", stats)
	}
	runEZ80Native(t, "s01.nanz", fixed)
}

func TestTypedPointerArithRefused(t *testing.T) {
	const msg = "is ambiguous: write p.step(n) for n elements, p.bytes(n) for n bytes, or index p[n]"
	cases := []struct{ name, src, want string }{
		{"u16_plus", "fun f(p: ^u16) -> ^u16 { return p + 1 }\n", "t.nanz:1:35: pointer arithmetic on ^u16 " + msg},
		{"u16_int_plus", "fun f(p: ^u16, n: u16) -> ^u16 { return n + p }\n", "t.nanz:1:43: pointer arithmetic on ^u16 " + msg},
		{"i16_minus", "fun f(p: ^i16) -> ^i16 {\n    return p - 2\n}\n", "t.nanz:2:14: pointer arithmetic on ^i16 " + msg},
		{"struct_plus", "struct Pt { x: u8, y: u16 }\nfun f(p: ^Pt) -> u8 {\n    let q: ^Pt = p + 3\n    return q.x\n}\n", "t.nanz:3:20: pointer arithmetic on ^Pt " + msg},
		{"ptr_ptr_plus", "fun f(p: ^^u8) -> ^^u8 { return p + 2 }\n", "t.nanz:1:35: pointer arithmetic on ^^u8 " + msg},
		{"u32_plus", "fun f(p: ^u32, n: u8) -> ^u32 { return p + u16(n) }\n", "t.nanz:1:42: pointer arithmetic on ^u32 " + msg},
		{"global_init", "global A: [u16; 4]\nglobal e: ^u16 = &A + 8\n", "t.nanz:2:21: pointer arithmetic on ^u16 " + msg},
		{"step_result", "fun f(p: ^u16) -> ^u16 { return p.next() + 1 }\n", "t.nanz:1:42: pointer arithmetic on ^u16 " + msg},
		{"user_step_on_pointer", "fun step(p: ^u16, n: u8) -> ^u16 { return p }\n", "t.nanz:1:5: step is a built-in pointer method"},
		{"user_struct_next", "struct N { v: u8 }\nfun N.next(self: ^N) -> u8 { return 0 }\n", "t.nanz:2:7: next is a built-in pointer method"},
		{"next_arity", "fun f(p: ^u16) -> ^u16 { return p.next(1) }\n", "t.nanz:1:35: pointer method next takes 0 argument(s), got 1"},
		{"bytes_on_int", "fun f(x: u16) -> u16 { return x.bytes(2) }\n", "unknown method .bytes(...)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hm, err := nanz.Parse(c.src, "t.nanz")
			if err == nil {
				hm.AssertStats = &hir.AssertStats{}
				_, err = CompileHIRSteps(hm, DefaultOptions())
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("got %v, want %q", err, c.want)
			}
		})
	}
}

// Byte pointers, pointer differences and user functions on non-pointers keep
// their meaning.
func TestTypedPointerArithUnchangedForms(t *testing.T) {
	const src = `global ws: [u16; 4] = [100, 200, 300, 400]
global bs: [u8; 4] = [1, 2, 3, 4]
fun step(x: u16, n: u16) -> u16 { return x + n }
fun b(n: u8) -> u8 {
    let p: ^u8 = &bs[0]
    let q: ^u8 = n + p
    return (q - 1)^
}
fun d() -> u16 {
    let a: ^u16 = &ws[0]
    let z: ^u16 = &ws[3]
    return u16(z - a)
}
fun u(x: u16) -> u16 { return x.step(5) }
assert b(3) == 3
assert d() == 6
assert u(1) == 6
`
	if stats := runNanzAsserts(t, src, "unchanged.nanz"); stats.Failed != 0 || stats.Executed != 6 {
		t.Fatalf("assert stats = %+v", stats)
	}
}

// The refusal is Nanz-only: C pointer arithmetic keeps its C meaning
// (element-scaled), including p++ and pointer difference in elements.
func TestCPointerArithKeepsCMeaning(t *testing.T) {
	const src = `short arr[6] = {10, 11, 12, 13, 14, 15};
short plus3(void) { short *p = arr; return *(p + 3); }
short minus2(void) { short *p = &arr[5]; return *(p - 2); }
short walk(void) { short *p = arr; short s = 0; int i; for (i = 0; i < 3; i++) { s += *p; p++; } return s; }
int diff(void) { short *a = &arr[1]; short *b = &arr[5]; return b - a; }
// assert plus3() == 13
// assert minus2() == 13
// assert walk() == 33
// assert diff() == 4
`
	hm, err := c89.CompileWithOpts(src, "cptr.c", c89.CompileOpts{NoLibc: true})
	if err != nil {
		t.Fatal(err)
	}
	hm.AssertStats = &hir.AssertStats{}
	if _, err := CompileHIRSteps(hm, DefaultOptions()); err != nil {
		t.Fatal(err)
	}
	if hm.AssertStats.Failed != 0 || hm.AssertStats.Executed != 8 {
		t.Fatalf("assert stats = %+v", *hm.AssertStats)
	}
	runEZ80Native(t, "cptr.c", src)
}
