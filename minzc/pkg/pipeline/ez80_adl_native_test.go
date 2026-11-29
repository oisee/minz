package pipeline

import (
	"path/filepath"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
)

// runEZ80Native compiles src for -b ez80 (default and --Osize) and runs every
// assert on pkg/ez80emu with poisoned registers (--asserts-force ez80).
func runEZ80Native(t *testing.T, name, src string) {
	t.Helper()
	for _, size := range []bool{false, true} {
		var hm *hir.Module
		var err error
		switch filepath.Ext(name) {
		case ".c":
			hm, err = c89.CompileWithOpts(src, name, c89.CompileOpts{NoLibc: true, PointerBits: 24})
		default:
			hm, err = nanz.ParseWithOpts(src, name, nanz.ParseOpts{PointerBits: 24})
		}
		if err != nil {
			t.Fatal(err)
		}
		hm.AssertStats = &hir.AssertStats{}
		opt := DefaultOptions()
		opt.Backend = "ez80"
		opt.AssertMode = "ez80"
		opt.OptSize = size
		if _, err := CompileHIRSteps(hm, opt); err != nil {
			t.Fatalf("%s (OptSize=%v): %v", name, size, err)
		}
		if hm.AssertStats.Executed == 0 || hm.AssertStats.Failed != 0 {
			t.Fatalf("%s (OptSize=%v): asserts %+v", name, size, *hm.AssertStats)
		}
	}
}

// Cause C: stack slots and memory stores are 3 bytes wide in ADL.
func TestEZ80ADLStackAndMemoryWidths(t *testing.T) {
	cases := map[string]string{
		// A struct local lives in an OpAlloca frame; its address is formed
		// from SP past pushed registers (3 bytes each in ADL).
		"struct_local.c": `typedef struct { int x; int y; } Point;
int test_point(void) { Point p = {10, 20}; return p.x + p.y; }
int test_neg(void) { Point p = {-7, 3}; return p.x * p.y; }
// assert test_point() == 30
// assert test_neg() == -21
`,
		// A u16 store must not write the byte after the global.
		"global16.nanz": `global a: u16 = 0
global b: u8 = 7
global c: u16 = 0
global d: u8 = 9
fun f() -> u8 {
    a = 300
    c = 65535
    return b + d
}
fun g() -> u16 { a = 4660
 return a }
assert f() == 16
assert g() == 4660
`,
		// 32-bit values: spilled across a call in a 4-byte home whose high
		// word must not run past the home.
		"long_spill.c": `long f(void) { return 1234; }
long twice(long x) { return x + x; }
unsigned char after = 5;
long g(long a, long b) { long t = twice(a); return t + b; }
unsigned char tail(void) { long v = g(70000L, 3L); return after + (v == 140003L); }
// assert f() == 1234
// assert g(70000, 3) == 140003
// assert tail() == 6
`,
		// Recursion: no TSMC tunnels; values live across recursive calls in
		// spill homes saved on the stack.
		"recursion.nanz": `fun sum(n: u16) -> u16 {
    if n == 0 { return 0 }
    return n + sum(n - 1)
}
fun fib(n: u8) -> u16 {
    if n < 2 { return n }
    return fib(n - 1) + fib(n - 2)
}
assert sum(100) == 5050
assert fib(15) == 610
`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) { runEZ80Native(t, name, src) })
	}
}

// Causes A/B: 16-bit compares, carries and flags are those of the 16-bit
// values whatever bits 16-23 of the pairs hold (the assert bootstrap poisons
// them), and a 16-bit index added to a 24-bit address is extended first.
func TestEZ80ADLWordFlagsAndExtensions(t *testing.T) {
	cases := map[string]string{
		"compare16.nanz": `fun ult(a: u16, b: u16) -> bool { return a < b }
fun ueq(a: u16, b: u16) -> bool { return a == b }
fun slt(a: i16, b: i16) -> bool { return a < b }
fun sge(a: i16, b: i16) -> bool { return a >= b }
fun eqm2(a: i16) -> bool { return a == -2 }
assert ult(32767, 32768) == 1
assert ult(32768, 32767) == 0
assert ult(65535, 0) == 0
assert ult(0, 65535) == 1
assert ueq(65535, 65535) == 1
assert ueq(0, 65535) == 0
assert slt(32767, -32768) == 0
assert slt(-32768, 32767) == 1
assert slt(-1, 0) == 1
assert sge(-1, -1) == 1
assert sge(-2, -1) == 0
assert eqm2(-2) == 1
assert eqm2(65534) == 1
`,
		"carry32.c": `unsigned long add32(unsigned long a, unsigned long b) { return a + b; }
unsigned long sub32(unsigned long a, unsigned long b) { return a - b; }
long neg_sum(long a, long b) { return a + b; }
// assert add32(65535, 1) == 65536
// assert add32(0x0000FFFF, 0x0000FFFF) == 0x0001FFFE
// assert sub32(65536, 1) == 65535
// assert sub32(0, 1) == 0xFFFFFFFF
// assert neg_sum(-1, -1) == -2
`,
		"saturate.c": `unsigned char saturate_add(unsigned char a, unsigned char b) {
    int sum = a + b;
    if (sum > 255) return 255;
    return sum;
}
unsigned char m(unsigned char x) { return x % 10; }
unsigned char d(unsigned char x) { return x / 10; }
unsigned char f(unsigned char d) {
    switch (d) { case 0: return 0; case 1: return 1; case 6: return 1; default: return 2; }
}
// assert saturate_add(100, 100) == 200
// assert saturate_add(200, 100) == 255
// assert m(15) == 5
// assert d(99) == 9
// assert f(6) == 1
// assert f(9) == 2
`,
		"table_index.c": `const unsigned char lut[] = {0, 1, 4, 9, 16, 25, 36, 49, 64, 81, 100, 121, 144, 169, 196, 225};
int wtab[] = {-5, 1000, -30000, 7};
unsigned char square(unsigned char n) { if (n >= 16) return 0; return lut[n]; }
int word_at(unsigned char i) { return wtab[i & 3]; }
// assert square(3) == 9
// assert square(15) == 225
// assert word_at(2) == -30000
// assert word_at(1) == 1000
`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) { runEZ80Native(t, name, src) })
	}
}

// Step 1 (24-bit pointers): pointers are 3 bytes in memory, layout and
// sizeof; data and pointer walks cross a 64 KB boundary (the pad puts arr
// across $050000 with the assert program at $040000); pointer compares are
// 24-bit; function-pointer tables hold 3-byte addresses.
func TestEZ80ADLPointers(t *testing.T) {
	cases := map[string]string{
		"boundary.c": `unsigned char pad0[8064]; unsigned char pad1[8064]; unsigned char pad2[8064]; unsigned char pad3[8064];
unsigned char pad4[8064]; unsigned char pad5[8064]; unsigned char pad6[8064]; unsigned char pad7[7000];
unsigned char arr[4096];
int crosses(void) {
    unsigned long a = (unsigned long)(arr + 0), b = (unsigned long)(arr + 4095);
    return (a >> 16) != (b >> 16);
}
unsigned walk_sum(void) {
    unsigned i; unsigned s = 0; unsigned char *p = arr;
    for (i = 0; i < 4096; i++) arr[i] = (unsigned char)(i * 7);
    while (p < arr + 4096) { s += *p; p++; }
    return s;
}
int ptr_lt(int i, int j) { return &arr[i] < &arr[j]; }
int ptr_diff(int i, int j) { return &arr[j] - &arr[i]; }
unsigned char back(int i) { unsigned char *p = &arr[4000]; arr[4000 - i] = 77; return *(p - i); }
// assert crosses() == 1
// assert walk_sum() == 63488
// assert ptr_lt(10, 4000) == 1
// assert ptr_lt(4000, 10) == 0
// assert ptr_diff(10, 4000) == 3990
// assert back(3500) == 77
`,
		"fnptr.c": `int add1(int x) { return x + 1; }
int dbl(int x) { return x * 2; }
int neg(int x) { return -x; }
int (*tab[3])(int) = { add1, dbl, neg };
int call_tab(unsigned char i, int x) { return tab[i](x); }
int size_fp(void) { return sizeof(tab); }
// assert call_tab(0, 41) == 42
// assert call_tab(1, 21) == 42
// assert call_tab(2, 5) == -5
// assert size_fp() == 9
`,
		"struct_ptr.c": `struct S { unsigned a; unsigned char *p; unsigned b; };
struct S s;
unsigned char buf[4] = { 1, 2, 3, 4 };
unsigned check(void) {
    s.a = 0x1111; s.b = 0x2222; s.p = &buf[2];
    return (s.a == 0x1111) + (s.b == 0x2222) + (*s.p == 3) + (sizeof(struct S) == 7);
}
unsigned offs(void) { return (unsigned)((char *)&s.b - (char *)&s); }
// assert check() == 4
// assert offs() == 5
`,
		"mixed_args.c": `unsigned char g8 = 3;
long mix(unsigned char a, int b, unsigned char *p, unsigned long c, int d, unsigned char e) {
    return (long)a + b + *p + (long)c + d + e;
}
long go(void) { return mix(1, -2, &g8, 100000L, 1000, 7); }
// assert go() == 101009
`,
		"struct_ptr.nanz": `struct Node { a: u16, p: ^u8, b: u16 }
global n: Node
global data: [u8; 4] = [9, 8, 7, 6]
fun check() -> u16 {
    n.a = 4369
    n.p = &data[1]
    n.b = 8738
    return n.a + n.b + u16(n.p^)
}
fun walk() -> u16 {
    var p: ^u8 = &data[0]
    var s: u16 = 0
    var k: u8 = 0
    while k < 4 { s = s + u16(p^)
        p = p + 1
        k = k + 1 }
    return s
}
assert check() == 13115
assert walk() == 30
`,
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) { runEZ80Native(t, name, src) })
	}
}

// Step 3: compiler runtime helpers under the upper-byte rule: the
// quarter-square table multiply (speed profile, byte multiply in a loop),
// CPIR scan, fill/copy (LDIR counts 24 bits of BC), 16/32-bit multiply and
// divide.
func TestEZ80ADLRuntimeHelpers(t *testing.T) {
	runEZ80Native(t, "runtime_helpers.c", `unsigned char a[8] = {1, 2, 3, 200, 5, 6, 7, 255};
unsigned char b[8] = {9, 8, 7, 100, 5, 4, 3, 255};
unsigned dot(void) { unsigned s = 0; unsigned char i; for (i = 0; i < 8; i++) s += a[i] * b[i]; return s; }
char msg[] = "hello, agon";
unsigned slen(const char *p) { unsigned n = 0; while (*p++) n++; return n; }
unsigned msglen(void) { return slen(msg); }
unsigned char dst[40];
unsigned char fillcopy(unsigned char n) { unsigned char i; for (i = 0; i < n; i++) dst[i] = 0x5A; for (i = 0; i < n; i++) dst[i + 20] = dst[i]; return dst[20 + n - 1]; }
unsigned long mul32(unsigned long x, unsigned long y) { return x * y; }
unsigned long div32(unsigned long x, unsigned long y) { return x / y; }
unsigned div16(unsigned x, unsigned y) { return x / y; }
int sdiv16(int x, int y) { return x / y; }
// assert dot() == 19605
// assert msglen() == 11
// assert fillcopy(17) == 90
// assert mul32(70000, 3) == 210000
// assert div32(1000000, 7) == 142857
// assert div16(60000, 7) == 8571
// assert sdiv16(-30000, 7) == -4285
`)
}
