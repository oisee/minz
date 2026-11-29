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
