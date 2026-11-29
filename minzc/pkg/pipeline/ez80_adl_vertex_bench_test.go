package pipeline

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/c89"
	"github.com/minz/minzc/pkg/ez80emu"
	"github.com/minz/minzc/pkg/hir"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/z80asm"
)

// A micro-benchmark shaped like the demo's scene code (W29): rotate N
// vertices about the y axis by an s0.7 sine/cosine pair,
//
//	x' = (x*c - z*s) >> 7,  z' = (x*s + z*c) >> 7,
//
// then project with a table reciprocal, sx = 160 + (x'*rk) >> 10 and
// sy = 120 - (y*rk) >> 10, written in Nanz and in C. The outputs are checked
// against the same arithmetic on the host; the cycles per vertex (from the
// difference of a 32-vertex and a 0-vertex run on pkg/ez80emu, registers
// poisoned) must stay within a budget.

const vertexN = 32

// vertexBudget is the cycle budget per vertex (W29 measured 765 for the Nanz
// and 823 for the C source; the generic 32-bit code took 22548).
const vertexBudget = 900

type vertexData struct {
	vx, vy, vz []int
	recip      []int
	c, s       int
}

func newVertexData() vertexData {
	r := rand.New(rand.NewSource(7))
	d := vertexData{c: 118, s: -49}
	for i := 0; i < vertexN; i++ {
		d.vx = append(d.vx, r.Intn(801)-400)
		d.vy = append(d.vy, r.Intn(601)-300)
		d.vz = append(d.vz, r.Intn(801)-400)
	}
	for i := 0; i < 256; i++ {
		d.recip = append(d.recip, 32767*16/(i+16))
	}
	return d
}

func (d vertexData) model() (sx, sy []int) {
	s16 := func(v int) int {
		v &= 0xFFFF
		if v >= 0x8000 {
			v -= 0x10000
		}
		return v
	}
	for i := 0; i < vertexN; i++ {
		x, y, z := d.vx[i], d.vy[i], d.vz[i]
		xr := s16((x*d.c - z*d.s) >> 7)
		zr := s16((x*d.s + z*d.c) >> 7)
		rk := d.recip[((zr+600)>>2)&0xFF]
		sx = append(sx, s16(160+s16((xr*rk)>>10)))
		sy = append(sy, s16(120-s16((y*rk)>>10)))
	}
	return
}

func joinInts(v []int) string {
	s := make([]string, len(v))
	for i, x := range v {
		s[i] = fmt.Sprint(x)
	}
	return strings.Join(s, ", ")
}

func (d vertexData) nanzSource(n int) string {
	return fmt.Sprintf(`global vx: [i16; %[1]d] = [ %[2]s ]
global vy: [i16; %[1]d] = [ %[3]s ]
global vz: [i16; %[1]d] = [ %[4]s ]
global recip: [u16; 256] = [ %[5]s ]
global sx: [i16; %[1]d]
global sy: [i16; %[1]d]
global gc: i8 = %[6]d
global gs: i8 = %[7]d
global gn: u8 = %[8]d

fun project(n: u8, c: i8, s: i8) -> void {
    var i: u8 = 0
    while i < n {
        var x: i16 = vx[i]
        var y: i16 = vy[i]
        var z: i16 = vz[i]
        var xr: i16 = ((x as i32 * c as i32 - z as i32 * s as i32) >> 7) as i16
        var zr: i16 = ((x as i32 * s as i32 + z as i32 * c as i32) >> 7) as i16
        var d: u8 = ((zr + 600) >> 2) as u8
        var rk: u16 = recip[d]
        sx[i] = 160 + ((xr as i32 * rk as i32) >> 10) as i16
        sy[i] = 120 - ((y as i32 * rk as i32) >> 10) as i16
        i = i + 1
    }
}

fun main() -> void {
    project(gn, gc, gs)
}
`, vertexN, joinInts(d.vx), joinInts(d.vy), joinInts(d.vz), joinInts(d.recip), d.c, d.s, n)
}

func (d vertexData) cSource(n int) string {
	return fmt.Sprintf(`short vx[%[1]d] = { %[2]s };
short vy[%[1]d] = { %[3]s };
short vz[%[1]d] = { %[4]s };
unsigned short recip[256] = { %[5]s };
short sx[%[1]d];
short sy[%[1]d];
signed char gc = %[6]d;
signed char gs = %[7]d;
unsigned char gn = %[8]d;

void project(unsigned char n, signed char c, signed char s)
{
    unsigned char i;
    for (i = 0; i < n; i++) {
        short x = vx[i], y = vy[i], z = vz[i];
        short xr = (short)(((long)x * c - (long)z * s) >> 7);
        short zr = (short)(((long)x * s + (long)z * c) >> 7);
        unsigned char d = (unsigned char)((zr + 600) >> 2);
        unsigned short rk = recip[d];
        sx[i] = 160 + (short)(((long)xr * (long)rk) >> 10);
        sy[i] = 120 - (short)(((long)y * (long)rk) >> 10);
    }
}

void main(void)
{
    project(gn, gc, gs);
}
`, vertexN, joinInts(d.vx), joinInts(d.vy), joinInts(d.vz), joinInts(d.recip), d.c, d.s, n)
}

// runEZ80Bare compiles src for the bare eZ80 shape, runs it from its entry
// with poisoned registers until OUT ($00),A and returns the cycles, the
// assembly and a reader of memory at a symbol.
func runEZ80Bare(t *testing.T, name, src string) (uint64, string, func(sym string, i int) int) {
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
	opt.Backend, opt.EZ80Bare, opt.EZ80Origin, opt.AssertMode = "ez80", true, 0x040000, "none"
	steps, err := CompileHIRSteps(hm, opt)
	if err != nil {
		t.Fatal(err)
	}
	res, err := z80asm.NewAssembler().AssembleString(steps.Assembly)
	if err != nil || len(res.Errors) > 0 {
		t.Fatalf("assemble %s: %v %v", name, err, res.Errors)
	}
	bus := &ez80emu.FlatBus{}
	exit := false
	bus.In = func(uint16) byte { return 0xFF }
	bus.Out = func(port uint16, v byte) { exit = exit || byte(port) == 0 }
	bus.Load(uint32(res.Origin), res.Binary)
	c := ez80emu.New(agonBus{bus})
	c.Reset()
	c.ADL = true
	p := EZ80PoisonPattern(3)
	rep3 := func(b byte) uint32 { return uint32(b)<<16 | uint32(b^0xFF)<<8 | uint32(b) }
	c.HL, c.DE, c.BC, c.IX, c.IY = rep3(p[0]), rep3(p[1]), rep3(p[2]), rep3(p[3]), rep3(p[4])
	c.HL_, c.DE_, c.BC_, c.A = rep3(p[5]), rep3(p[6]), rep3(p[7]), p[8]
	c.SPL = 0x0AFF00
	c.PC = uint32(res.Origin)
	for !exit {
		if c.Cycles > 50_000_000 || c.Halted {
			t.Fatalf("%s: no exit (PC $%06X)", name, c.PCAddr())
		}
		c.Step()
	}
	read := func(sym string, i int) int {
		a, ok := res.Symbols[sym]
		if !ok {
			t.Fatalf("%s: no symbol %s", name, sym)
		}
		v := int(bus.Mem[a+2*i]) | int(bus.Mem[a+2*i+1])<<8
		if v >= 0x8000 {
			v -= 0x10000
		}
		return v
	}
	return c.Cycles, steps.Assembly, read
}

func TestEZ80ADLVertexBench(t *testing.T) {
	d := newVertexData()
	wantX, wantY := d.model()
	for _, lang := range []string{"nanz", "c"} {
		src := d.nanzSource
		if lang == "c" {
			src = d.cSource
		}
		c0, _, _ := runEZ80Bare(t, "vertex0."+lang, src(0))
		cn, asm, read := runEZ80Bare(t, "vertex."+lang, src(vertexN))
		for i := 0; i < vertexN; i++ {
			if gx, gy := read("sx", i), read("sy", i); gx != wantX[i] || gy != wantY[i] {
				t.Fatalf("%s: vertex %d: got (%d, %d), want (%d, %d)", lang, i, gx, gy, wantX[i], wantY[i])
			}
		}
		per := (cn - c0) / vertexN
		t.Logf("%s: %d cycles per vertex", lang, per)
		if per > vertexBudget {
			t.Errorf("%s: %d cycles per vertex, budget %d\n%s", lang, per, vertexBudget, asmFunctionBody(asm, "project"))
		}
	}
}

// ADL word loads and stores through pointers (LD rr,(HL), EX DE,HL stores),
// including a load whose base pointer a ptr_add saved on the stack and the
// load must restore (found by the corpus sweep, 30_stream_test).
func TestEZ80ADLWordAccess(t *testing.T) {
	src := `global cells: [u16; 8]
global wide: [i16; 40]

fun bump(p: ^u16) -> u16 {
    var pos: u16 = p[1]
    if pos < p[2] {
        p[1] = pos + 1
    }
    return p[0] + p[1]
}

fun t1() -> u16 {
    cells[0] = 5
    cells[1] = 7
    cells[2] = 9
    let a: u16 = bump(&cells[0])
    let b: u16 = bump(&cells[0])
    let c: u16 = bump(&cells[0])
    return a * 100 + b * 10 + c
}

fun t2(n: u8) -> i16 {
    var i: u8 = 0
    while i < n {
        wide[i] = i16(i) * 3 - 50
        i = i + 1
    }
    var s: i16 = 0
    i = 0
    while i < n {
        s = s + wide[i] - wide[n - 1 - i] * 2
        i = i + 1
    }
    return s
}

assert t1() == 1454
assert t2(1) == 50
assert t2(40) == -340
`
	runEZ80Native(t, "word_access.nanz", src)
}
