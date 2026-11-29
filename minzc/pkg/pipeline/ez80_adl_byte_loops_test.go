package pipeline

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/nanz"
)

// Byte loops on eZ80 ADL (W29 item 3): RecognizeByteLoops runs for -b ez80
// with 24-bit pointers. Scans, fills and copies (u8 and u16 counts, base+i
// and pointer walks, overlapping forward copies) against their scalar
// semantics, poisoned upper bytes, default and --Osize; and the loops are
// block instructions.
func TestEZ80ADLByteLoops(t *testing.T) {
	nz := `global buf: [u8; 600]
global src: [u8; 600]

fun setup(n: u16) -> void {
    var i: u16 = 0
    while i < n {
        buf[i] = u8(i % 251) + 1
        src[i] = u8(i % 239) + 3
        i = i + 1
    }
    buf[n] = 0
}

fun slen() -> u16 {
    var n: u16 = 0
    while buf[n] != 0 { n = n + 1 }
    return n
}

fun pscan(p: ^u8) -> ^u8 {
    var q: ^u8 = p
    while q[0] != 0 { q = q + 1 }
    return q
}

fun plen() -> u16 {
    let b: ^u8 = &buf[0]
    return u16(pscan(b) - b)
}

fun fill8(n: u8, v: u8) -> void {
    var i: u8 = 0
    while i < n {
        buf[i] = v
        i = i + 1
    }
}

fun fill16(n: u16, v: u8) -> void {
    var i: u16 = 0
    while i < n {
        buf[i] = v
        i = i + 1
    }
}

fun copy16(n: u16) -> void {
    var i: u16 = 0
    while i < n {
        buf[i] = src[i]
        i = i + 1
    }
}

fun sum(n: u16) -> u16 {
    var s: u16 = 0
    var i: u16 = 0
    while i < n {
        s = s + u16(buf[i])
        i = i + 1
    }
    return s
}

fun t_len(n: u16) -> u16 {
    setup(n)
    return slen()
}
fun t_plen(n: u16) -> u16 {
    setup(n)
    return plen()
}
fun t_fill8(n: u8, v: u8) -> u16 {
    setup(300)
    fill8(n, v)
    return sum(300)
}
fun t_fill16(n: u16, v: u8) -> u16 {
    setup(599)
    fill16(n, v)
    return sum(599)
}
fun t_copy16(n: u16) -> u16 {
    setup(599)
    copy16(n)
    return sum(599)
}

assert t_len(0) == 0
assert t_len(1) == 1
assert t_len(255) == 255
assert t_len(256) == 256
assert t_len(599) == 599
assert t_plen(0) == 0
assert t_plen(300) == 300
assert t_plen(599) == 599
`
	// Host model of the sums.
	model := func(n int) ([]int, []int) {
		b, s := make([]int, 600), make([]int, 600)
		for i := 0; i < n; i++ {
			b[i], s[i] = i%251+1, i%239+3
		}
		b[n] = 0
		return b, s
	}
	sum := func(b []int, n int) int {
		t := 0
		for i := 0; i < n; i++ {
			t += b[i]
		}
		return t & 0xFFFF
	}
	var extra strings.Builder
	for _, c := range [][2]int{{0, 9}, {1, 9}, {2, 200}, {255, 7}, {100, 0}} {
		b, _ := model(300)
		for i := 0; i < c[0]; i++ {
			b[i] = c[1]
		}
		extra.WriteString(fmtAssert("t_fill8(%d, %d) == %d", c[0], c[1], sum(b, 300)))
	}
	for _, c := range [][2]int{{0, 9}, {1, 9}, {2, 200}, {256, 7}, {599, 1}} {
		b, _ := model(599)
		for i := 0; i < c[0]; i++ {
			b[i] = c[1]
		}
		extra.WriteString(fmtAssert("t_fill16(%d, %d) == %d", c[0], c[1], sum(b, 599)))
	}
	for _, n := range []int{0, 1, 2, 255, 256, 599} {
		b, s := model(599)
		for i := 0; i < n; i++ {
			b[i] = s[i]
		}
		extra.WriteString(fmtAssert("t_copy16(%d) == %d", n, sum(b, 599)))
	}
	src := nz + extra.String()
	runEZ80Native(t, "byte_loops.nanz", src)

	hm, err := nanz.ParseWithOpts(src, "byte_loops.nanz", nanz.ParseOpts{PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	opt := DefaultOptions()
	opt.Backend, opt.AssertMode = "ez80", "none"
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	for fn, want := range map[string]string{"slen": "CPIR", "pscan": "CPIR", "fill16": "LDIR", "copy16": "LDIR"} {
		if body := asmFunctionBody(steps.Assembly, fn); !strings.Contains(body, want) {
			t.Errorf("%s: no %s:\n%s", fn, want, body)
		}
	}

	// The C forms of the benchmark (strlen_bytes, memset_fill, copy_bytes),
	// overlapping forward copy included.
	csrc := `unsigned char a[300];
unsigned short slen(void) { unsigned short n = 0; while (a[n] != 0) n++; return n; }
void fill(unsigned char n, unsigned char v) { unsigned char i; for (i = 0; i < n; i++) a[i] = v; }
void copy(unsigned char *d, unsigned char *s, unsigned short n) { unsigned short i; for (i = 0; i < n; i++) d[i] = s[i]; }
unsigned short sum(void) { unsigned short s = 0, i; for (i = 0; i < 300; i++) s += a[i]; return s; }
void init(void) { unsigned short i; for (i = 0; i < 300; i++) a[i] = (unsigned char)(i * 7 + 1); a[299] = 0; }
unsigned short t_len(void) { init(); return slen(); }
unsigned short t_fill(unsigned char n, unsigned char v) { init(); fill(n, v); return sum(); }
unsigned short t_overlap(void) { init(); copy(a + 1, a, 100); return sum(); }
`
	ca := make([]int, 300)
	cinit := func() {
		for i := range ca {
			ca[i] = (i*7 + 1) & 0xFF
		}
		ca[299] = 0
	}
	csum := func() int {
		s := 0
		for _, v := range ca {
			s += v
		}
		return s & 0xFFFF
	}
	cinit()
	n := 0
	for ca[n] != 0 {
		n++
	}
	var ce strings.Builder
	ce.WriteString(fmtAssert("// assert t_len() == %d", n))
	for _, c := range [][2]int{{0, 5}, {1, 5}, {200, 9}, {255, 3}} {
		cinit()
		for i := 0; i < c[0]; i++ {
			ca[i] = c[1]
		}
		ce.WriteString(fmtAssert("// assert t_fill(%d, %d) == %d", c[0], c[1], csum()))
	}
	cinit()
	for i := 0; i < 100; i++ {
		ca[i+1] = ca[i] // forward propagation
	}
	ce.WriteString(fmtAssert("// assert t_overlap() == %d", csum()))
	runEZ80Native(t, "byte_loops.c", csrc+ce.String())
	chm, err := c89.CompileWithOpts(csrc, "byte_loops.c", c89.CompileOpts{NoLibc: true, PointerBits: 24})
	if err != nil {
		t.Fatal(err)
	}
	csteps, err := CompileHIRSteps(chm, opt)
	if err != nil {
		t.Fatal(err)
	}
	for fn, want := range map[string]string{"slen": "CPIR", "fill": "LDIR", "copy": "LDIR"} {
		if body := asmFunctionBody(csteps.Assembly, fn); !strings.Contains(body, want) {
			t.Errorf("C %s: no %s:\n%s", fn, want, body)
		}
	}
}

func fmtAssert(f string, args ...any) string {
	if !strings.HasPrefix(f, "//") {
		f = "assert " + f
	}
	return strings.TrimSpace(fmt.Sprintf(f, args...)) + "\n"
}
