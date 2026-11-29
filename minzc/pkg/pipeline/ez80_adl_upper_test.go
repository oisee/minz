package pipeline

import "testing"

// Upper-byte facts (adl_upper.go): widenings removed, rewritten or hoisted
// out of loops must leave the same results with poisoned bits 16-23.
func TestEZ80ADLUpperFacts(t *testing.T) {
	cases := map[string]string{
		"byte_index.c": `unsigned char tab[40];
unsigned char out[40];
unsigned char fill(unsigned char n, unsigned char v) {
    unsigned char i;
    for (i = 0; i < n; i++) tab[i] = v + i;
    return tab[n - 1];
}
unsigned short sum(unsigned char n) {
    unsigned short s = 0;
    unsigned char i;
    fill(n, 3);
    for (i = 0; i < n; i++) s += tab[i];
    return s;
}
unsigned char copy(unsigned char *d, const unsigned char *s, unsigned char n) {
    unsigned char i;
    for (i = 0; i < n; i++) d[i] = s[i];
    return d[n - 1];
}
unsigned char copy40(void) { fill(40, 3); return copy(out, tab, 40); }
unsigned char nested(void) {
    unsigned char i, j, r = 0;
    for (i = 0; i < 6; i++)
        for (j = 0; j < 6; j++) { out[i * 6 + j] = i ^ j; r += out[i * 6 + j]; }
    return r;
}
// assert fill(40, 3) == 42
// assert sum(10) == 75
// assert copy40() == 42
// assert nested() == 114
`,
		"word_index.c": `unsigned char buf[300];
short sbuf[8];
unsigned short walk(unsigned short n);
unsigned char at(unsigned short i) { walk(300); return buf[i]; }
unsigned short walk(unsigned short n) {
    unsigned short i, s = 0;
    for (i = 0; i < n; i++) buf[i] = (unsigned char)i;
    for (i = 0; i < n; i++) s += buf[i];
    return s;
}
short back(short k) { short *p = &sbuf[4]; sbuf[1] = 77; return p[k]; }
unsigned char wrap(unsigned short a, unsigned short b) { walk(300); return buf[(unsigned short)(a + b)]; }
// assert walk(300) == 33586
// assert at(299) == 43
// assert back(-3) == 77
// assert wrap(65535, 300) == 43
`,
		"loops.nanz": `global tab: [u8; 64]
global ptrs: [^u8; 4]
fun fill(n: u8) -> u8 {
    var i: u8 = 0
    while i < n {
        tab[i] = i + 1
        i = i + 1
    }
    return tab[n - 1]
}
fun through(n: u8) -> u8 {
    ptrs[2] = &tab[0]
    fill(n)
    var i: u8 = 0
    var s: u8 = 0
    while i < n {
        let p: ^u8 = ptrs[2]
        s = s + p[i]
        i = i + 1
    }
    return s
}
assert fill(64) == 64
assert through(10) == 55
`,
	}
	for name, src := range cases {
		runEZ80Native(t, name, src)
	}
}

// Pointer walks on 24-bit pointers (walkPointerTy): a walk replaces
// base + ext(i) only where the 16-bit index provably does not wrap.
func TestEZ80ADLPointerWalks(t *testing.T) {
	cases := map[string]string{
		"walks.c": `unsigned char b[600];
unsigned short w[40];
unsigned short up(unsigned short n) {
    unsigned short i, s = 0;
    for (i = 0; i < n; i++) b[i] = (unsigned char)(i * 3);
    for (i = 0; i < n; i++) s += b[i];
    return s;
}
unsigned short words(unsigned char n) {
    unsigned char i;
    unsigned short s = 0;
    for (i = 0; i < n; i++) w[i] = i * 1000u;
    for (i = 0; i < n; i++) s += w[i];
    return s;
}
unsigned short down(unsigned short n) {
    unsigned short i, s = 0;
    up(600);
    for (i = n; i > 0; i--) s += b[i - 1];
    return s;
}
unsigned short off(unsigned char n) {
    unsigned char i;
    unsigned short s = 0;
    up(600);
    for (i = 0; i < n; i++) s += b[i + 300] + b[2 * i];
    return s;
}
short neg(void) {
    short i, s = 0;
    short *p = (short *)&w[20];
    words(40);
    for (i = 0; i < 10; i++) s += p[i - 10];
    return s;
}
unsigned char big(void) {
    unsigned short i;
    unsigned char r = 0;
    for (i = 60000u; i < 60010u; i++) r += (unsigned char)i;
    return r;
}
// assert up(600) == 10716
// assert words(40) == 59104
// assert down(600) == 10716
// assert off(100) == 24726
// assert neg() == 13928
// assert big() == 237
`,
		"walks.nanz": `global buf: [u8; 256]
fun fill(n: u8) -> u8 {
    var i: u8 = 0
    while i < n {
        buf[i] = i xor 0x5A
        i = i + 1
    }
    var s: u8 = 0
    var j: u8 = 0
    while j < n {
        s = s + buf[j]
        j = j + 1
    }
    return s
}
assert fill(200) == 124
`,
	}
	for name, src := range cases {
		runEZ80Native(t, name, src)
	}
}

// F07..F12 (nordic-port compiler findings): the rewritten forms keep their
// results.
func TestEZ80ADLFindingsF07F12(t *testing.T) {
	src := `global hasf: [u8; 14]
global cbase: [^u8; 14]
global fbm: [u16; 14]
global blob: [u8; 64]
fun isp(p: ^u8) -> u8 {
    if p == ptr(0x050002) { return 1 }
    return 0
}
fun seg(k: u8) -> ^u8 {
    if k == 0 { return ptr(0x050002) }
    return ptr(0x074000)
}
fun isp0() -> u8 { return isp(seg(0)) }
fun isp1() -> u8 { return isp(seg(1)) }
fun pack(a: u8, b: u8) -> u16 { return u16(a) * 256 + u16(b) }
fun probe(c: u8, k: u8) -> u8 {
    hasf[c] = 1
    cbase[c] = &blob[0]
    fbm[c] = 5
    blob[5 + u16(k >> 3)] = 0x5A
    if hasf[c] != 0 {
        return cbase[c][fbm[c] + u16(k >> 3)] & 0x0F
    }
    return 0
}
assert isp0() == 1
assert isp1() == 0
assert pack(1, 2) == 258
assert pack(255, 255) == 65535
assert probe(3, 5) == 10
assert probe(13, 200) == 10
`
	runEZ80Native(t, "findings.nanz", src)
}
