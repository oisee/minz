package meduzasys

import (
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/meduza"
	"github.com/minz/minzc/pkg/pipeline"
)

const prelude = "import meduza.chan { * }\nstruct S { a: u8 }\n"

// Stages that make a valid block when a case needs one.
const stages = `
fun src(o: send u8) { o.send(1) }
fun dst(i: recv u8) { for v in i { } }
fun dst16(i: recv u16) { for v in i { } }
fun pass(i: recv u8, o: send u8) { for v in i { o.send(v) } }
fun both(o: send u8, i: recv u8) { }
fun konst(o: send u8, n: u8) { o.send(n) }
`

// TestRejected: every check of ADR 0060 §2, §4 and §5 refuses a source with
// a message.
func TestRejected(t *testing.T) {
	sys := func(body string) string { return stages + "system T {\n" + body + "\n}\n" }
	ok := "chan c: u8\ncpu 1: src(c)\ncpu 2: dst(c)"
	cases := []struct{ name, src, want string }{
		// §2 ownership
		{"store local", "fun f(o: send u8) { var x: u8 = o }", "used as a value"},
		{"store global", "global g: u8\nfun f(o: send u8) { g = o }", "used as a value"},
		{"return", "fun f(o: send u8) -> u8 { return o }", "used as a value"},
		{"compare", "fun f(o: send u8) { if o == 1 { } }", "used as a value"},
		{"arithmetic", "fun f(o: send u8) -> u8 { return o + 1 }", "used as a value"},
		{"assign", "fun f(o: send u8) { o = 3 }", "used as a value"},
		{"lambda", "fun f(o: send u8) -> u8 { let g = |x: u8| x + o\n return 0 }", "endpoint o"},
		{"extern arg", "@extern fun ext(x: u8) -> void\nfun f(o: send u8) { ext(o) }", "does not take an endpoint there"},
		{"plain arg", "fun h(x: u8) { }\nfun f(o: send u8) { h(o) }", "does not take an endpoint there"},
		{"twice", "fun h(a: send u8, b: send u8) { }\nfun f(o: send u8) { h(o, o) }", "passed twice"},
		{"direction", "fun h(a: recv u8) { }\nfun f(o: send u8) { h(o) }", "is a send endpoint; parameter a of h is recv"},
		{"helper elem", "fun h(a: send u16) { }\nfun f(o: send u8) { h(o) }", "carries"},
		{"recursion", "fun f(o: send u8, n: u8) { if n > 0 { f(o, n - 1) } }", "recursion"},
		{"extern endpoint", "@extern fun e(o: send u8) -> void", "@extern function cannot take endpoints"},
		{"method direction", "fun f(i: recv u8) { i.send(1) }", "needs a send endpoint"},
		{"close recv", "fun f(i: recv u8) { i.close() }", "needs a send endpoint"},
		{"for over send", "fun f(o: send u8) { for v in o { } }", "is a send endpoint"},
		{"send type", "fun f(o: send u8) { var s: S\n o.send(s) }", "the channel carries"},
		{"send literal", "fun f(o: send u8) { o.send(300) }", "does not fit"},
		{"recv not pointer", "fun f(i: recv u8) { var x: u8 = 0\n i.recv(x) }", "takes a pointer"},
		{"recv wrong pointee", "fun f(i: recv u8) { var s: S\n i.recv(&s) }", "points to"},
		{"no method", "fun f(o: send u8) { o.post(1) }", "has no method post"},
		{"field", "fun f(o: send u8) -> u8 { return o.n }", "has no field n"},
		{"not an endpoint arg", "fun h(a: send u8) { }\nfun f() { h(3) }", "must be a send endpoint"},
		{"remote", "fun f(o: remote send u8) { }", "not implemented"},
		{"intrinsic-like name", "global leaked: u8\nfun __md_ep_leak(x: u8) { leaked = x }\nfun f(o: send u8) { __md_ep_leak(o) }", "reserved"},
		{"reserved global", "global __md_closed_0: u8 = 1", "reserved"},
		{"reserved local", "fun f() -> u8 { var __md_r0: u8 = 9\n return __md_r0 }", "reserved"},
		{"lambda address", "global e: ptr\nfun f(o: send u8) { let g = || &o\n e = g() }", "captured by a lambda"},
		{"missing endpoint", "fun h(x: send u8) { }\nfun f(o: send u8) { h() }", "takes 1 arguments, got 0"},
		{"function value", "fun h(a: send u8) { }\nfun f() -> u8 { let g = h\n return 0 }", "cannot be used as a value"},
		// §4 element types
		{"pointer elem", "fun f(o: send ^u8) { }", "not a channel element type"},
		{"bare array", "fun f(o: send [u8; 4]) { }", "bare array"},
		{"too big", "struct B { a: [u8; 200], b: [u8; 100] }\nfun f(o: send B) { }", "1-255 bytes"},
		{"256", "struct B { a: [u8; 256] }\nfun f(o: send B) { }", "1-255 bytes"},
		{"chan pointer", sys("chan c: ^u8\n" + ok), "not a channel element type"},
		// §5 block
		{"two senders", sys(ok + "\ncpu 3: src(c)"), "already has a sender"},
		{"no receiver", sys("chan c: u8\ncpu 1: src(c)"), "has no receiver"},
		{"no sender", sys("chan c: u8\ncpu 2: dst(c)"), "has no sender"},
		{"unused", sys(ok + "\nchan d: u8"), "not used by any stage"},
		{"same cpu", sys("chan c: u8\ncpu 1: both(c, c)"), "both ends on cpu 1"},
		{"two stages", sys("chan c: u8\ncpu 1: src(c)\ncpu 1: dst(c)"), "already runs a stage"},
		{"cpu 9", sys("chan c: u8\ncpu 1: src(c)\ncpu 9: dst(c)"), "CPU numbers are 0-8"},
		{"dup number", sys("chan c: u8 = 3\nchan d: u8 = 3\ncpu 1: src(c)\ncpu 2: dst(c)\ncpu 3: src(d)\ncpu 4: dst(d)"), "already c"},
		{"number range", sys("chan c: u8 = 240\ncpu 1: src(c)\ncpu 2: dst(c)"), "$00-$EF"},
		{"dup name", sys("chan c: u8\nchan c: u8\ncpu 1: src(c)\ncpu 2: dst(c)"), "already declared"},
		{"binding elem", sys("chan c: u8\ncpu 1: src(c)\ncpu 2: dst16(c)"), "carries u8"},
		{"arg count", sys("chan c: u8\ncpu 1: src(c, c)\ncpu 2: dst(c)"), "takes 1 arguments, got 2"},
		{"const fits", sys("chan c: u8\ncpu 1: konst(c, 300)\ncpu 2: dst(c)"), "does not fit"},
		{"chan to plain", sys("chan c: u8\nchan d: u8\ncpu 1: konst(c, d)\ncpu 2: dst(c)"), "not an endpoint"},
		{"const to endpoint", sys("chan c: u8\ncpu 1: src(5)\ncpu 2: dst(c)"), "needs a channel"},
		{"unknown name", sys("chan c: u8\ncpu 1: src(x)\ncpu 2: dst(c)"), "x is not a channel"},
		{"unknown stage", sys("chan c: u8\ncpu 1: nope(c)\ncpu 2: dst(c)"), "nope is not a function"},
		{"net", sys("chan c: u8 net out \"t\"\ncpu 1: src(c)"), "network channels"},
		{"auto", sys("chan c: u8\ncpu auto: src(c)\ncpu 2: dst(c)"), "cpu auto"},
		{"two blocks", sys(ok) + "system U {\n}\n", "one system block"},
		{"main", "fun main() { }\n" + sys(ok), "has no main"},
		{"no block", stages, "no system block"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := prelude + c.src
			if !strings.Contains(src, "system ") && !strings.Contains(c.name, "no block") {
				src += stages + "system T {\n" + ok + "\n}\n"
			}
			m, err := parse(t, src)
			if err == nil {
				_, err = Check(m)
			}
			if err == nil {
				t.Fatalf("accepted:\n%s", src)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q, want it to contain %q", err, c.want)
			}
		})
	}
}

// TestContextual: send and recv stay ordinary names outside a parameter
// type followed by a type.
func TestContextual(t *testing.T) {
	src := `struct send { a: u8 }
fun recv(x: send) -> u8 { return x.a + 1 }
fun main() -> u8 {
    var s: send
    s.a = 4
    let send2: u8 = recv(s)
    return send2
}
`
	m, err := parse(t, src)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if _, err := pipeline.CompileHIRSteps(m, pipeline.DefaultOptions()); err != nil {
		t.Fatalf("compile: %v", err)
	}
}

// TestNumbering: explicit numbers are reserved first, then the lowest free
// numbers in declaration order.
func TestNumbering(t *testing.T) {
	m, err := parse(t, prelude+stages+`system T {
    chan a: u8; chan b: u8 = 0; chan c: u8; chan d: u8 = 0x10
    cpu 1: src(a); cpu 2: pass(a, b); cpu 3: pass(b, c); cpu 4: pass(c, d); cpu 5: dst(d)
}`)
	if err != nil {
		t.Fatal(err)
	}
	pl, err := Check(m)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, ch := range pl.Channels {
		got[ch.Name] = ch.N
	}
	if got["a"] != 1 || got["b"] != 0 || got["c"] != 2 || got["d"] != 0x10 {
		t.Fatalf("numbers %v", got)
	}
}

// TestElementSizes: 1-byte and 255-byte elements travel whole.
func TestElementSizes(t *testing.T) {
	p := build(t, `import meduza.chan { * }
struct Big { b: [u8; 255] }
global big: Big
global sum: u16
global first: u8
global last: u8
global n: u8
fun make(o: send Big) {
    var i: u8 = 0
    while i < 255 {
        big.b[i] = i + 7
        i = i + 1
    }
    o.send(big)
    big.b[0] = 99
    o.send(big)
}
fun take(i: recv Big) {
    for v in i {
        var k: u8 = 0
        while k < 255 {
            sum = sum + u16(v.b[k])
            k = k + 1
        }
        first = v.b[0]
        last = v.b[254]
        n = n + 1
    }
}
system Sizes {
    chan c: Big
    cpu 1: make(c)
    cpu 2: take(c)
}
`)
	if p.Plan.Channels[0].Width != 255 {
		t.Fatalf("width %d", p.Plan.Channels[0].Width)
	}
	m := run(t, p, meduza.Options{}, meduza.AllDone)
	want := 0
	for i := 0; i < 255; i++ {
		want += 2 * int(byte(i+7))
	}
	want += 99 - 7
	s := peek(t, m, p, 2, "sum", 2)
	if got := int(s[0]) | int(s[1])<<8; got != want&0xFFFF {
		t.Errorf("sum %d, want %d", got, want&0xFFFF)
	}
	if f, l, n := peek(t, m, p, 2, "first", 1)[0], peek(t, m, p, 2, "last", 1)[0], peek(t, m, p, 2, "n", 1)[0]; f != 99 || l != byte((254+7)&0xFF) || n != 2 {
		t.Errorf("first %d last %d n %d", f, l, n)
	}
}

// TestHelperClones: a helper called with two channels gets two clones, and
// each sends on its own channel.
func TestHelperClones(t *testing.T) {
	p := build(t, `import meduza.chan { * }
global got: u8
fun put(o: send u8, v: u8) { o.send(v) }
fun two(a: send u8, b: send u8) {
    put(a, 11)
    put(b, 22)
}
fun get(i: recv u8) { for v in i { got = v } }
system Clones {
    chan x: u8
    chan y: u8
    cpu 1: two(x, y)
    cpu 2: get(x)
    cpu 3: get(y)
}
`)
	for _, img := range p.Images {
		if img.CPU == 1 && img.Clones != 3 {
			t.Errorf("cpu1: %d clones, want 3 (two, put for x, put for y)", img.Clones)
		}
		if img.CPU == 2 && img.Clones != 1 {
			t.Errorf("cpu2: %d clones, want 1", img.Clones)
		}
	}
	m := run(t, p, meduza.Options{}, meduza.AllDone)
	if a, b := peek(t, m, p, 2, "got", 1)[0], peek(t, m, p, 3, "got", 1)[0]; a != 11 || b != 22 {
		t.Errorf("got %d and %d, want 11 and 22", a, b)
	}
}

// closes counts CLOSE commands CPU cpu issued on channel n.
func closes(m *meduza.Machine, cpu int, n byte) int {
	sel, k := byte(0), 0
	for _, e := range m.Trace {
		if int(e.CPU) != cpu || e.Op != meduza.OpOut {
			continue
		}
		if e.Port == meduza.PortSelect {
			sel = e.Val
		}
		if e.Port == meduza.PortCmd && e.Val == meduza.CmdClose && sel == n {
			k++
		}
	}
	return k
}

// TestCloseOnce: an explicit close, then the stage end: one CLOSE. Without
// the explicit close, the stage end closes.
func TestCloseOnce(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		cl := ""
		if explicit {
			cl = "o.close()"
		}
		p := build(t, `import meduza.chan { * }
global n: u8
fun s(o: send u8) {
    o.send(5)
    `+cl+`
}
fun r(i: recv u8) { for v in i { n = n + v } }
system C {
    chan c: u8
    cpu 1: s(c)
    cpu 2: r(c)
}
`)
		m := run(t, p, meduza.Options{}, meduza.AllDone)
		if k := closes(m, 1, 0); k != 1 {
			t.Errorf("explicit=%v: %d CLOSE commands, want 1", explicit, k)
		}
		if v := peek(t, m, p, 2, "n", 1)[0]; v != 5 {
			t.Errorf("explicit=%v: n = %d", explicit, v)
		}
	}
}

// TestForFailStop: an error in `for v in inp` stops the CPU with the MD_*
// result and the channel, and the code after the loop does not run.
func TestForFailStop(t *testing.T) {
	p := build(t, `import meduza.chan { * }
global got: u8
global after: u8
fun s(o: send u8) {
    o.send(1)
}
fun r(i: recv u8) {
    md_select(0)
    md_out(MD_PORT_CMD, MD_CMD_COMMIT)
    for v in i { got = v }
    after = 1
}
system F {
    chan c: u8
    cpu 1: s(c)
    cpu 2: r(c)
}
`)
	m, err := p.Machine(meduza.Options{})
	if err != nil {
		t.Fatal(err)
	}
	stop := m.Run(5_000_000)
	f := m.CPUs[2].FailStop()
	if f == nil || f.Code != 2 || f.Select != 0 {
		t.Fatalf("stop %v; cpu2 fail-stop %+v, want code 2 (MD_REJECTED) on channel 0", stop, f)
	}
	if a := peek(t, m, p, 2, "after", 1)[0]; a != 0 {
		t.Errorf("code after the loop ran")
	}
	t.Logf("stop: %v (the sender waits for a receiver that stopped)", stop)
}

// TestEarlyBreak: a receiver that leaves the loop early leaves its sender
// blocked: the emulator reports a deadlock.
func TestEarlyBreak(t *testing.T) {
	p := build(t, `import meduza.chan { * }
global got: u8
fun s(o: send u8) {
    o.send(1)
    o.send(2)
    o.send(3)
}
fun r(i: recv u8) {
    for v in i {
        got = v
        break
    }
}
system B {
    chan c: u8
    cpu 1: s(c)
    cpu 2: r(c)
}
`)
	m := run(t, p, meduza.Options{}, meduza.Deadlock)
	if g := peek(t, m, p, 2, "got", 1)[0]; g != 1 {
		t.Errorf("got %d", g)
	}
	if !m.CPUs[2].Exited() || m.CPUs[1].Exited() {
		t.Errorf("receiver exited %v, sender exited %v", m.CPUs[2].Exited(), m.CPUs[1].Exited())
	}
}

// TestMovedStages: the Scope program with its stages on other CPUs (CPU 0
// without a stage) gives the same result, under several scheduler seeds.
func TestMovedStages(t *testing.T) {
	src := strings.Replace(scope, `    cpu 1: sensor(raw)
    cpu 2: smooth(raw, level)
    cpu 0: show(level)`, `    cpu 3: sensor(raw)
    cpu 1: smooth(raw, level)
    cpu 2: show(level)`, 1)
	p := build(t, src)
	last, _ := scopeModel()
	for s := 0; s <= 4; s++ {
		opt := meduza.Options{}
		if s > 0 {
			opt.Perturb = &meduza.Perturb{Seed: uint64(s), MaxDelay: 7}
		}
		m := run(t, p, opt, meduza.AllDone)
		if got := peek(t, m, p, 2, "last_level", 1)[0]; got != last {
			t.Errorf("seed %d: last_level = %d, want %d", s, got, last)
		}
	}
}

// TestReviewProbes: sources from the codex review of step 1 that must build
// and behave.
func TestReviewProbes(t *testing.T) {
	cases := []struct {
		name, decl, sbody, rbody, sym string
		want                          byte
	}{
		// A send's result passed to another call.
		{"nested send", "global got: u8\nfun eat(x: u8) { }", "eat(o.send(7))", "for v in i { got = v }", "got", 7},
		// User names that look like generated ones.
		{"clone-like name", "global got: u8\nfun s__ch0() { }", "o.send(7)", "for v in i { got = v }", "got", 7},
		{"library-like name", "global got: u8\nfun md_exit() { }", "o.send(7)", "for v in i { got = v }", "got", 7},
		// A local that shadows a global in an inner scope.
		{"global shadow", "global g: u8 = 8\nglobal got: u8", "o.send(1)", "for v in i { got = g }\n if true { var g: u8 = 2 }", "got", 8},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := "import meduza.chan { * }\n" + c.decl + "\nfun s(o: send u8) {\n " + c.sbody + "\n}\nfun r(i: recv u8) {\n " + c.rbody + "\n}\nsystem T { chan c: u8; cpu 1: s(c); cpu 2: r(c) }\n"
			p := build(t, src)
			m := run(t, p, meduza.Options{}, meduza.AllDone)
			if got := peek(t, m, p, 2, c.sym, 1)[0]; got != c.want {
				t.Errorf("%s = %d, want %d", c.sym, got, c.want)
			}
		})
	}
}
