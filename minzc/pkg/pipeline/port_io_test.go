package pipeline

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/mir2c"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/z80asm"
)

// portDevice is the test I/O: ports whose low byte is $10-$2F are 8-bit
// ports (@in8/@out8: the high byte is not defined, only the low byte is
// decoded); any other address is a 16-bit port (@in16/@out16, decoded in
// full). A read returns the next byte queued for the port ($FF when none);
// writes are logged in order.
type portDevice struct {
	in   map[uint16][]byte
	outs []string
}

func byteDecoded(p uint16) bool { return byte(p) >= 0x10 && byte(p) <= 0x2F }

func (d *portDevice) key(p uint16) uint16 {
	if byteDecoded(p) {
		return p & 0xFF
	}
	return p
}

func (d *portDevice) ReadPort(p uint16) byte {
	k := d.key(p)
	q := d.in[k]
	if len(q) == 0 {
		return 0xFF
	}
	d.in[k] = q[1:]
	return q[0]
}

func (d *portDevice) WritePort(p uint16, v byte) {
	if byteDecoded(p) {
		d.outs = append(d.outs, fmt.Sprintf("%02X=%02X", byte(p), v))
		return
	}
	d.outs = append(d.outs, fmt.Sprintf("%04X=%02X", p, v))
}

func copyIn(in map[uint16][]byte) map[uint16][]byte {
	c := map[uint16][]byte{}
	for k, v := range in {
		c[k] = append([]byte(nil), v...)
	}
	return c
}

func compilePorts(t *testing.T, src string) Steps {
	t.Helper()
	hm, err := nanz.ParseWithOpts(src, "ports.nanz", nanz.ParseOpts{})
	if err != nil {
		t.Fatalf("parse: %v\n%s", err, src)
	}
	st, err := CompileHIRSteps(hm, DefaultOptions())
	if err != nil {
		t.Fatalf("compile: %v\n%s", err, src)
	}
	return st
}

// runPortsZ80 runs main on the Z80 emulator and returns the port writes.
func runPortsZ80(t *testing.T, st Steps, in map[uint16][]byte) ([]string, map[uint16][]byte) {
	t.Helper()
	res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n  LD SP, 0xFF00\n  CALL main\n  HALT\n" + st.Assembly)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		t.Fatalf("assemble: %v\n%s", err, st.Assembly)
	}
	d := &portDevice{in: copyIn(in)}
	z := emulator.NewRemogattoZ80()
	copy(z.Memory()[0x8000:], res.Binary)
	z.SetIOHandlers(d.ReadPort, d.WritePort)
	z.SetRegisters(emulator.Registers{PC: 0x8000, SP: 0xFF00})
	for i := 0; i < 2_000_000 && !z.IsHalted(); i++ {
		z.Step()
	}
	if !z.IsHalted() {
		t.Fatalf("did not finish\n%s", st.Assembly)
	}
	return d.outs, d.in
}

// runPortsVM runs main on the MIR2 VM with the same device.
func runPortsVM(t *testing.T, st Steps, in map[uint16][]byte) []string {
	t.Helper()
	d := &portDevice{in: copyIn(in)}
	vm := mir2.NewVM(st.MIR2Module)
	vm.Ports = d
	if _, err := vm.Call("main", nil); err != nil {
		t.Fatalf("vm: %v", err)
	}
	return d.outs
}

func TestPortIOIntrinsics(t *testing.T) {
	src := `const P_A: u8 = 0x10
const BANK: u16 = 0x7FFD
fun triple(x: u8) -> u8 { return x * 3 }
fun main() -> void {
    let a: u8 = @in8(P_A)
    let b: u8 = @in8(0x10)
    let c: u8 = @in8(0x11)
    @out8(0x20, a)
    @out8(0x21, triple(b))
    let d: u8 = @in8(0x10)
    @in8(0x11)
    @out8(0x22, a + b + c + d)
    var port: u8 = 0x12
    @out8(0x23, @in8(port))
    port = port + 1
    var i: u8 = 0
    var s: u8 = 0
    while i < 5 {
        s = s + @in8(port)
        @out8(0x24, s)
        i = i + 1
    }
    @out16(BANK, s xor a)
    var wide: u16 = 0xBFFD
    @out16(wide, c)
    @out8(0x25, @in16(0x243B))
    wide = wide + 0x4000
    @out8(0x26, @in16(wide))
    var op: u8 = 0x27
    @out8(op, a)
}
`
	in := map[uint16][]byte{
		0x10: {7, 11, 13}, 0x11: {5, 99}, 0x12: {0x42}, 0x13: {1, 2, 3, 4, 5},
		0x243B: {0x5A}, 0xFFFD: {0x6B},
	}
	a, b, c, d := byte(7), byte(11), byte(5), byte(13)
	s := byte(1 + 2 + 3 + 4 + 5)
	want := []string{
		fmt.Sprintf("20=%02X", a), fmt.Sprintf("21=%02X", b*3), fmt.Sprintf("22=%02X", a+b+c+d), "23=42",
		"24=01", "24=03", "24=06", "24=0A", "24=0F",
		fmt.Sprintf("7FFD=%02X", s^a), fmt.Sprintf("BFFD=%02X", c), "25=5A", "26=6B", fmt.Sprintf("27=%02X", a),
	}
	st := compilePorts(t, src)
	got, left := runPortsZ80(t, st, in)
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Z80 port writes\n got %v\nwant %v\n%s", got, want, st.Assembly)
	}
	for _, p := range []uint16{0x10, 0x11, 0x13} {
		if len(left[p]) != 0 {
			t.Fatalf("port %02X: %v not read (a read was deleted or merged)", p, left[p])
		}
	}
	if vm := runPortsVM(t, st, in); fmt.Sprint(vm) != fmt.Sprint(want) {
		t.Fatalf("MIR2 VM port writes\n got %v\nwant %v", vm, want)
	}
}

// TestPortIOCodeShape: a constant port is one IN A,(n) / OUT (n),A with no
// call, no B/C traffic and no stack.
func TestPortIOCodeShape(t *testing.T) {
	st := compilePorts(t, `global x: [u8; 1]
fun poll() -> u8 {
    while (@in8(0xE7) & 1) == 0 { }
    @out8(0xE9, 5)
    return @in8(0xE5)
}
fun main() -> void { x[0] = poll() }
`)
	body := st.Assembly[strings.Index(st.Assembly, "\npoll:"):]
	body = body[:strings.Index(body, "RET")]
	for _, w := range []string{"IN A, (0xE7)", "OUT (0xE9), A", "IN A, (0xE5)"} {
		if !strings.Contains(body, w) {
			t.Fatalf("missing %q in\n%s", w, body)
		}
	}
	for _, bad := range []string{"CALL", "PUSH", "LD B,", "(C)"} {
		if strings.Contains(body, bad) {
			t.Fatalf("unexpected %q in\n%s", bad, body)
		}
	}
}

func TestPortIONonZ80Backend(t *testing.T) {
	st := compilePorts(t, "fun main() -> void { @out8(0x20, @in8(0x10)) }\n")
	if _, err := mir2c.Compile(st.MIR2Module); err == nil || !strings.Contains(err.Error(), "in8") {
		t.Fatalf("C backend: %v, want an error naming the port op", err)
	}
}

// genPortProg builds a random program over u8 locals mixing constant and
// variable 8-bit ports, 16-bit ports, arithmetic, a call, branches and a
// loop, and computes the port writes it must make by interpreting the same
// steps.
func genPortProg(r *rand.Rand) (string, map[uint16][]byte, []string) {
	ports8 := []uint16{0x10, 0x11, 0x12, 0x13}
	ports16 := []uint16{0x7FFD, 0xBFFD, 0x243B}
	in := map[uint16][]byte{}
	pos := map[uint16]int{}
	for _, p := range append(append([]uint16{}, ports8...), ports16...) {
		for i := 0; i < 96; i++ {
			in[p] = append(in[p], byte(r.Intn(256)))
		}
	}
	read := func(p uint16) byte { v := in[p][pos[p]]; pos[p]++; return v }
	var vals []byte
	var b strings.Builder
	var want []string
	w8 := func(p uint16, v byte) { want = append(want, fmt.Sprintf("%02X=%02X", byte(p), v)) }
	w16 := func(p uint16, v byte) { want = append(want, fmt.Sprintf("%04X=%02X", p, v)) }
	b.WriteString("fun h(x: u8) -> u8 { return x * 3 + 1 }\nfun main() -> void {\n")
	ops := []string{"+", "-", "&", "|", "xor"}
	apply := func(op string, x, y byte) byte {
		switch op {
		case "+":
			return x + y
		case "-":
			return x - y
		case "&":
			return x & y
		case "|":
			return x | y
		}
		return x ^ y
	}
	newVar := func(v byte, expr string) {
		fmt.Fprintf(&b, "    var v%d: u8 = %s\n", len(vals), expr)
		vals = append(vals, v)
	}
	// a variable 8-bit port and a variable 16-bit port
	pv := ports8[r.Intn(4)]
	fmt.Fprintf(&b, "    var pv: u8 = 0x%02X\n", pv)
	pw := ports16[r.Intn(3)]
	fmt.Fprintf(&b, "    var pw: u16 = 0x%04X\n", pw)
	newVar(read(0x10), "@in8(0x10)")
	n := 10 + r.Intn(16)
	for s := 0; s < n; s++ {
		i, j := r.Intn(len(vals)), r.Intn(len(vals))
		op := ops[r.Intn(len(ops))]
		p := ports8[r.Intn(4)]
		q := uint16(0x20 + r.Intn(4))
		wp := ports16[r.Intn(3)]
		switch r.Intn(13) {
		case 0:
			newVar(read(p), fmt.Sprintf("@in8(0x%02X)", p))
		case 1:
			newVar(read(pv), "@in8(pv)")
		case 2:
			vals[i] = apply(op, vals[i], vals[j])
			fmt.Fprintf(&b, "    v%d = v%d %s v%d\n", i, i, op, j)
		case 3:
			w8(q, apply(op, vals[i], vals[j]))
			fmt.Fprintf(&b, "    @out8(0x%02X, v%d %s v%d)\n", q, i, op, j)
		case 4:
			read(p)
			fmt.Fprintf(&b, "    @in8(0x%02X)\n", p)
		case 5:
			vals[i] = apply(op, vals[i], read(p))
			fmt.Fprintf(&b, "    v%d = v%d %s @in8(0x%02X)\n", i, i, op, p)
		case 6:
			vals[i] = vals[j]*3 + 1
			fmt.Fprintf(&b, "    v%d = h(v%d)\n", i, j)
		case 7:
			if vals[i] < vals[j] {
				w8(q, vals[i])
			} else {
				vals[j]++
			}
			fmt.Fprintf(&b, "    if v%d < v%d { @out8(0x%02X, v%d) } else { v%d = v%d + 1 }\n", i, j, q, i, j, j)
		case 8:
			w8(pv, vals[i])
			fmt.Fprintf(&b, "    @out8(pv, v%d)\n", i)
		case 9:
			pv = ports8[(int(pv)-0x10+1)%4]
			fmt.Fprintf(&b, "    pv = ((pv - 0x10 + 1) & 3) + 0x10\n")
		case 10:
			newVar(read(wp), fmt.Sprintf("@in16(0x%04X)", wp))
			w16(pw, vals[i])
			fmt.Fprintf(&b, "    @out16(pw, v%d)\n", i)
		case 11:
			newVar(read(pw), "@in16(pw)")
			w16(wp, vals[j])
			fmt.Fprintf(&b, "    @out16(0x%04X, v%d)\n", wp, j)
		case 12:
			k := 1 + r.Intn(3)
			fmt.Fprintf(&b, "    var k%d: u8 = 0\n    while k%d < %d {\n        v%d = v%d %s @in8(pv)\n        k%d = k%d + 1\n    }\n", s, s, k, i, i, op, s, s)
			for t := 0; t < k; t++ {
				vals[i] = apply(op, vals[i], read(pv))
			}
		}
	}
	for i := range vals {
		w8(0x2F, vals[i])
		fmt.Fprintf(&b, "    @out8(0x2F, v%d)\n", i)
	}
	b.WriteString("}\n")
	return b.String(), in, want
}

// TestPortIOFuzz compares the Z80 and the MIR2 VM with the interpreter on
// PORTFUZZ_COUNT random programs (default 120) from PORTFUZZ_SEED (1).
func TestPortIOFuzz(t *testing.T) {
	count, seed := 120, int64(1)
	if v, err := strconv.Atoi(os.Getenv("PORTFUZZ_COUNT")); err == nil {
		count = v
	}
	if v, err := strconv.ParseInt(os.Getenv("PORTFUZZ_SEED"), 10, 64); err == nil {
		seed = v
	}
	for k := 0; k < count; k++ {
		src, in, want := genPortProg(rand.New(rand.NewSource(seed + int64(k))))
		st := compilePorts(t, src)
		if got, _ := runPortsZ80(t, st, in); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("seed %d Z80\n%s\n got %v\nwant %v\n%s", seed+int64(k), src, got, want, st.Assembly)
		}
		if got := runPortsVM(t, st, in); fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("seed %d VM\n%s\n got %v\nwant %v", seed+int64(k), src, got, want)
		}
	}
}

// TestPortIOFlagsAcrossIN: IN r,(C) writes S, Z and P/V, so a comparison
// held in F across @in16 (or a variable-port @in8) must be kept elsewhere.
// The port bytes are chosen so the flags of the IN contradict the
// comparison.
func TestPortIOFlagsAcrossIN(t *testing.T) {
	src := `fun pick(a: u8, b: u8) -> u8 {
    let lt: bool = a < b
    let x: u8 = @in16(0x7FFD)
    if lt { return x + 1 }
    return x
}
fun pick8(a: u8, b: u8, p: u8) -> u8 {
    let eq: bool = a == b
    let x: u8 = @in8(p)
    if eq { return x + 1 }
    return x
}
fun main() -> void {
    @out8(0x20, pick(1, 2))
    @out8(0x21, pick(2, 1))
    @out8(0x22, pick8(3, 3, 0x10))
    @out8(0x23, pick8(3, 4, 0x10))
}
`
	in := map[uint16][]byte{0x7FFD: {0x00, 0x80}, 0x10: {0x00, 0x00}}
	want := []string{"20=01", "21=80", "22=01", "23=00"}
	st := compilePorts(t, src)
	if got, _ := runPortsZ80(t, st, in); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("got %v want %v\n%s", got, want, st.Assembly)
	}
}

// TestPortIORejected: a constant 8-bit port out of range and a variable port
// wider than u8 are source diagnostics with a line number (not a Go panic,
// not a silent truncation to the low byte), and both name the 16-bit form.
// An explicit `as u8` and the 16-bit forms are accepted.
func TestPortIORejected(t *testing.T) {
	const pre = "const BANK: u16 = 0x7FFD\n"
	bad := []struct{ body, want string }{
		{"@out8(300, 1)", "@out16"},
		{"@out8(0x7FFD, 1)", "@out16"},
		{"@out8(BANK, 1)", "@out16"},
		{"let v: u8 = @in8(0x1FF)\n  @out8(0, v)", "@in16"},
		{"var w: u16 = 0x1234\n  @out8(w, 1)", "wider than u8"},
		{"var w: u16 = 0x1234\n  let v: u8 = @in8(w)\n  @out8(0, v)", "wider than u8"},
		{"@out16(0x10000, 1)", "out of range"},
	}
	for _, c := range bad {
		src := pre + "fun main() -> void {\n  " + c.body + "\n}\n"
		hm, err := nanz.ParseWithOpts(src, "ports.nanz", nanz.ParseOpts{})
		if err != nil {
			t.Fatalf("parse: %v\n%s", err, src)
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("%q: panic %v, want a diagnostic", c.body, r)
				}
			}()
			_, err := CompileHIRSteps(hm, DefaultOptions())
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "line ") {
				t.Errorf("%q: error %v, want a line number and %q", c.body, err, c.want)
			}
		}()
	}
	for _, body := range []string{
		"var w: u16 = 0x1234\n  @out8(w as u8, 1)",
		"@out16(BANK, 1)",
		"var w: u16 = 0x1234\n  @out16(w, 1)",
		"@out8(255, 1)",
	} {
		compilePorts(t, pre+"fun main() -> void {\n  "+body+"\n}\n")
	}
}
