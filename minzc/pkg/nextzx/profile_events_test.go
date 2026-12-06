package nextzx

import (
	"bufio"
	"bytes"
	"encoding/json"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// evMachine loads code blocks (address -> bytes), starts at $8000 with
// SP=$C000 and attaches a profiler whose events go to the returned buffer.
func evMachine(t *testing.T, code map[uint16][]byte) (*Machine, *Profiler, *bytes.Buffer) {
	t.Helper()
	m := New()
	m.SetNextReg(0x50, 0) // RAM page 0 at $0000 (IM 1 handlers)
	for a, b := range code {
		m.Load(a, b)
	}
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xC000)
	var buf bytes.Buffer
	p := &Profiler{Events: &buf}
	m.SetProfiler(p)
	return m, p, &buf
}

func addCall(t *testing.T, p *Profiler, spec string) {
	t.Helper()
	w, err := ParseWatch(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AddCall(w); err != nil {
		t.Fatal(err)
	}
}

func addMark(t *testing.T, p *Profiler, spec string) {
	t.Helper()
	w, err := ParseWatch(spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.AddMark(w); err != nil {
		t.Fatal(err)
	}
}

type rec map[string]any

func (r rec) i(k string) int64 {
	v, ok := r[k].(float64)
	if !ok {
		return -1 << 62
	}
	return int64(v)
}

// records parses the events stream: the header line, then the records.
func records(t *testing.T, b *bytes.Buffer) []rec {
	t.Helper()
	var out []rec
	sc := bufio.NewScanner(bytes.NewReader(b.Bytes()))
	first := true
	for sc.Scan() {
		var r rec
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("%s: %v", sc.Text(), err)
		}
		if first {
			if r["type"] != "header" || r["format"] != EventsFormat {
				t.Fatalf("header %v", r)
			}
			first = false
			continue
		}
		out = append(out, r)
	}
	return out
}

func finish(t *testing.T, m *Machine, p *Profiler) {
	t.Helper()
	if err := p.Finish(m); err != nil {
		t.Fatal(err)
	}
}

// A plain call with interrupts off: exact T.
func TestCallProfileSimple(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0xCD, 0x00, 0x90, 0x76}, // DI 4; CALL $9000 17; HALT
		0x9000: {0x06, 10, 0x10, 0xFE, 0xC9},   // LD B,10 7; DJNZ $ 9x13+8; RET 10
	})
	addCall(t, p, "f=9000")
	m.RunFrame()
	finish(t, m, p)
	rs := records(t, buf)
	if len(rs) != 1 {
		t.Fatalf("records %v", rs)
	}
	r := rs[0]
	const incl = 7 + 125 + 10
	if r["type"] != "call" || r["name"] != "f" || r["status"] != "ret" || r.i("t_in") != 21 || r.i("t_out") != 21+incl ||
		r.i("t_incl") != incl || r.i("t_isr") != 0 || r.i("t_excl") != incl || r.i("t_self") != incl ||
		r.i("frame_in") != 0 || r.i("frame_out") != 0 || r.i("abs_t_out") != 21+incl || r.i("depth") != 0 || r["val"] != nil {
		t.Fatalf("record %v", r)
	}
	s := p.Summary()
	c := s.Calls[0]
	if c.Count != 1 || c.Excl.Min != incl || c.Excl.Max != incl || c.Incl.Sum != incl || c.Excl.Mean != "142.0" || s.RecordsWritten != 1 {
		t.Fatalf("summary %+v", s)
	}
	if fc := p.Last.Calls; len(fc) != 1 || fc[0] != (FrameCall{"f", 1, incl}) {
		t.Fatalf("frame calls %+v", fc)
	}
	if js := string(p.Last.AppendJSON(nil)); !strings.HasSuffix(js, `,"calls":{"f":{"n":1,"max_excl":142}}}`) {
		t.Fatalf("frame line %s", js)
	}
}

// A call that spans the frame boundary and is interrupted by the frame
// interrupt of frame 1: t_isr is the handler (48 T with the acknowledge),
// t_excl the routine's own T.
func TestCallProfileAcrossFrameWithInterrupt(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x0038: {0xF5, 0xF1, 0xFB, 0xC9}, // PUSH AF; POP AF; EI; RET: 13+11+10+4+10
		0x8000: {
			0xF3, 0xED, 0x56, // DI; IM 1
			0x06, 20, 0x10, 0xFE, // LD B,20; DJNZ $: past the frame 0 pulse
			0xFB,             // EI
			0xCD, 0x00, 0x90, // CALL $9000
			0x76, 0x18, 0xFD, // HALT; JR $-1
		},
		0x9000: {
			0x21, 0xB8, 0x0B, // LD HL,3000       10
			0x2B, 0x7C, 0xB5, 0x20, 0xFB, // DEC HL; LD A,H; OR L; JR NZ: 2999x26 + 21
			0xC9, // RET 10
		},
	})
	addCall(t, p, "f=$9000")
	m.RunFrame()
	m.RunFrame()
	finish(t, m, p)
	rs := records(t, buf)
	if len(rs) != 1 {
		t.Fatalf("records %v", rs)
	}
	r := rs[0]
	const own = 10 + 2999*26 + 21 + 10
	if r.i("frame_in") != 0 || r.i("frame_out") != 1 || r.i("t_isr") != 48 || r.i("t_excl") != own || r.i("t_incl") != own+48 ||
		r.i("abs_t_out") != 70908+r.i("t_out") || r.i("abs_t_out")-r.i("abs_t_in") != own+48 || r.i("t_out")-r.i("t_in") != own+48-70908 {
		t.Fatalf("record %v", r)
	}
}

// Nested profiled calls: t_excl of the outer includes the inner, t_self
// does not.
func TestCallProfileNested(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0xCD, 0x00, 0x90, 0x76}, // DI; CALL f; HALT
		0x9000: {0xCD, 0x00, 0x91, 0xC9},       // f: CALL g 17; RET 10
		0x9100: {0x00, 0xC9},                   // g: NOP 4; RET 10
	})
	addCall(t, p, "f=9000")
	addCall(t, p, "g=9100")
	m.RunFrame()
	finish(t, m, p)
	rs := records(t, buf)
	if len(rs) != 2 || rs[0]["name"] != "g" || rs[1]["name"] != "f" {
		t.Fatalf("records %v", rs)
	}
	if g := rs[0]; g.i("t_incl") != 14 || g.i("t_self") != 14 || g.i("depth") != 1 {
		t.Fatalf("g %v", g)
	}
	if f := rs[1]; f.i("t_incl") != 41 || f.i("t_excl") != 41 || f.i("t_self") != 27 || f.i("depth") != 0 {
		t.Fatalf("f %v", f)
	}
	if s := p.Summary(); s.MaxDepth != 2 || s.Calls[0].Self.Sum != 27 {
		t.Fatalf("summary %+v", s)
	}
}

// Recursion nests: f(B) = DEC B; RET Z; CALL f; RET.
func TestCallProfileRecursion(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0x06, 3, 0xCD, 0x00, 0x90, 0x76}, // DI; LD B,3; CALL f; HALT
		0x9000: {0x05, 0xC8, 0xCD, 0x00, 0x90, 0xC9},    // DEC B 4; RET Z 11/5; CALL f 17; RET 10
	})
	addCall(t, p, "f=9000")
	m.RunFrame()
	finish(t, m, p)
	rs := records(t, buf)
	if len(rs) != 3 {
		t.Fatalf("records %v", rs)
	}
	// innermost: DEC B, RET Z taken = 15; middle: 4+5+17+15+10 = 51; outer 4+5+17+51+10 = 87
	for i, w := range []struct{ depth, incl, self int64 }{{2, 15, 15}, {1, 51, 36}, {0, 87, 36}} {
		if r := rs[i]; r.i("depth") != w.depth || r.i("t_incl") != w.incl || r.i("t_self") != w.self || r["status"] != "ret" {
			t.Fatalf("record %d: %v", i, r)
		}
	}
	if s := p.Summary(); s.MaxDepth != 3 || s.Calls[0].Count != 3 || s.Calls[0].Excl.Max != 87 || s.Calls[0].Excl.Min != 15 {
		t.Fatalf("summary %+v", s)
	}
}

// A routine that drops its return address and jumps back to the caller's
// loop: each new call closes the previous one as abandoned; the open stack
// does not grow.
func TestCallProfileAbandonedJP(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0xCD, 0x00, 0x90}, // DI; loop: CALL f
		0x9000: {0xE1, 0xC3, 0x01, 0x80}, // f: POP HL; JP loop
	})
	addCall(t, p, "f=9000")
	maxOpen := 0
	m.Trace = func(uint16) { maxOpen = max(maxOpen, p.OpenCalls()) }
	for i := 0; i < 3; i++ {
		m.RunFrame()
	}
	finish(t, m, p)
	rs := records(t, buf)
	c := p.Summary().Calls[0]
	// one iteration: CALL 17 + POP 10 + JP 10 = 37 T
	n := int64((3*70908 - 4) / 37)
	if maxOpen != 1 || c.Count != 0 || c.Open != 1 || c.Abandoned < n-1 || c.Abandoned > n || int64(len(rs)) != c.Abandoned+1 {
		t.Fatalf("max open %d, stats %+v, %d records", maxOpen, c, len(rs))
	}
	if r := rs[0]; r["status"] != "abandoned" || r.i("t_incl") != 37 {
		t.Fatalf("first record %v", r)
	}
	if r := rs[len(rs)-1]; r["status"] != "open" {
		t.Fatalf("last record %v", r)
	}
}

// A routine that reloads SP above its frame is abandoned at that
// instruction.
func TestCallProfileAbandonedSPReload(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0x31, 0x00, 0xC0, 0xCD, 0x00, 0x90}, // DI; loop: LD SP,$C000; CALL f
		0x9000: {0x00, 0x31, 0x10, 0xC0, 0xC3, 0x01, 0x80}, // f: NOP; LD SP,$C010; JP loop
	})
	addCall(t, p, "f=9000")
	m.RunFrame()
	finish(t, m, p)
	rs := records(t, buf)
	if c := p.Summary(); c.MaxDepth != 1 || c.Calls[0].Abandoned < 100 {
		t.Fatalf("summary %+v", c)
	}
	if r := rs[0]; r["status"] != "abandoned" || r.i("t_incl") != 14 { // NOP 4 + LD SP 10
		t.Fatalf("first record %v", r)
	}
}

// An entry that is also a loop head inside the routine is not a new call:
// the open stack stays at depth 1 over 10 000 iterations.
func TestCallProfileLoopHead(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0x01, 0x10, 0x27, 0xCD, 0x00, 0x90, 0x76}, // DI; LD BC,10000; CALL f; HALT
		0x9000: {0x0B, 0x78, 0xB1, 0x20, 0xFB, 0xC9},             // f: DEC BC 6; LD A,B 4; OR C 4; JR NZ,f 12/7; RET 10
	})
	addCall(t, p, "f=9000")
	maxOpen := 0
	m.Trace = func(uint16) { maxOpen = max(maxOpen, p.OpenCalls()) }
	for i := 0; i < 4; i++ {
		m.RunFrame()
	}
	finish(t, m, p)
	rs := records(t, buf)
	c := p.Summary().Calls[0]
	if maxOpen != 1 || c.Count != 1 || c.Reentered != 9999 || len(rs) != 1 || rs[0].i("t_incl") != 9999*26+21+10 {
		t.Fatalf("max open %d, stats %+v, records %v", maxOpen, c, rs)
	}
}

// A call still running at the end is reported open; Finish is idempotent.
func TestCallProfileOpenAtEnd(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0xCD, 0x00, 0x90},
		0x9000: {0x18, 0xFE}, // JR $
	})
	addCall(t, p, "f=9000")
	m.RunFrame()
	finish(t, m, p)
	finish(t, m, p)
	rs := records(t, buf)
	if len(rs) != 1 || rs[0]["status"] != "open" || rs[0].i("t_in") != 21 || p.Summary().Calls[0].Open != 1 || p.Summary().Calls[0].Count != 0 {
		t.Fatalf("records %v", rs)
	}
}

// Entries reached inside an interrupt handler are skipped and counted;
// marks there are recorded with isr true; a call interrupted by the handler
// excludes the handler.
func TestCallProfileEntryInsideHandler(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x0038: {0xCD, 0x00, 0x91, 0xFB, 0xC9}, // CALL g; EI; RET
		0x8000: {0xED, 0x56, 0xFB, 0x76, 0x18, 0xFD},
		0x9100: {0xC9}, // g: RET
	})
	addCall(t, p, "g=9100")
	addMark(t, p, "h=0038")
	for i := 0; i < 3; i++ {
		m.RunFrame()
	}
	finish(t, m, p)
	rs := records(t, buf)
	s := p.Summary()
	if s.Calls[0].SkippedISR != 3 || s.Calls[0].Count != 0 || s.Marks[0].Count != 3 || s.Marks[0].InISR != 3 || len(rs) != 3 {
		t.Fatalf("summary %+v records %v", s, rs)
	}
	for _, r := range rs {
		if r["type"] != "mark" || r["isr"] != true || r.i("t") != r.i("abs_t")-70908*r.i("frame") {
			t.Fatalf("record %v", r)
		}
	}
}

// Marks with captures; the aggregates match the stream.
func TestMarksAndCaptures(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		// DI; LD A,$5A; LD ($A000),A; LD B,5; loop: CALL f; DJNZ loop; HALT
		0x8000: {0xF3, 0x3E, 0x5A, 0x32, 0x00, 0xA0, 0x06, 5, 0xCD, 0x00, 0x90, 0x10, 0xFB, 0x76},
		0x9000: {0x78, 0xC9}, // f: LD A,B; RET
	})
	addCall(t, p, "f=9000:b")
	addMark(t, p, "loop=8008:(A000)")
	addMark(t, p, "ret=9001:A")
	m.RunFrame()
	finish(t, m, p)
	var fv, lv, rv []int64
	for _, r := range records(t, buf) {
		switch r["name"] {
		case "f":
			fv = append(fv, r.i("val"))
		case "loop":
			lv = append(lv, r.i("val"))
		case "ret":
			rv = append(rv, r.i("val"))
		}
	}
	want := []int64{5, 4, 3, 2, 1}
	if !reflect.DeepEqual(fv, want) || !reflect.DeepEqual(rv, want) || !reflect.DeepEqual(lv, []int64{0x5A, 0x5A, 0x5A, 0x5A, 0x5A}) {
		t.Fatalf("vals f %v loop %v ret %v", fv, lv, rv)
	}
	s := p.Summary()
	if mk := s.Marks[0]; mk.Count != 5 || mk.FirstFrame != 0 || mk.LastFrame != 0 || mk.InISR != 0 {
		t.Fatalf("mark %+v", mk)
	}
	for _, bad := range []string{"x", "x=", "=8000", "x=10000", "x=8000:Q", "x=8000:(", "x=8000:(G)", "x=8000@300", "x=8000:AF"} {
		if _, err := ParseWatch(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
	w, err := ParseWatch("n=$C000@0x14:(4000)")
	if err != nil || w != (Watch{Name: "n", Addr: 0xC000, Page: 20, Capture: Capture{CapMem, 0x4000}}) || w.String() != "n=$C000@20:($4000)" {
		t.Fatalf("%+v %v", w, err)
	}
	if p.AddCall(Watch{Name: "f2", Addr: 0x9000, Page: 3}) == nil || p.AddCall(Watch{Name: "f", Addr: 0x1}) == nil {
		t.Fatal("overlapping or duplicate call accepted")
	}
}

// Calls of varied length over several frames: count/min/max/sum and the
// worst frames of the summary are those of the stream.
func TestCallAggregatesMatchStream(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x0038: {0xF5, 0xF1, 0xFB, 0xC9},
		// IM 1; EI; LD C,0; loop: LD B,C; CALL f; INC C; JR loop
		0x8000: {0xED, 0x56, 0xFB, 0x0E, 0x00, 0x41, 0xCD, 0x00, 0x90, 0x0C, 0x18, 0xF9},
		0x9000: {0x04, 0x10, 0xFE, 0xC9}, // f: INC B; DJNZ $; RET
	})
	addCall(t, p, "f=9000")
	for i := 0; i < 5; i++ {
		m.RunFrame()
	}
	finish(t, m, p)
	var n, sum, mn, mx int64
	var mxIn, mxOut int64
	mn = 1 << 62
	isr := 0
	for _, r := range records(t, buf) {
		if r["status"] != "ret" {
			continue
		}
		v := r.i("t_excl")
		n++
		sum += v
		mn = min(mn, v)
		if v > mx {
			mx, mxIn, mxOut = v, r.i("frame_in"), r.i("frame_out")
		}
		if r.i("t_isr") > 0 {
			isr++
		}
	}
	c := p.Summary().Calls[0]
	if c.Count != n || c.Excl.Sum != sum || c.Excl.Min != mn || c.Excl.Max != mx || int64(c.Excl.MaxFrameIn) != mxIn || int64(c.Excl.MaxFrameOut) != mxOut || isr == 0 || n < 100 {
		t.Fatalf("summary %+v, stream n %d sum %d min %d max %d (%d-%d), %d interrupted", c, n, sum, mn, mx, mxIn, mxOut, isr)
	}
}

// --profile-frames: only records of the window are written; the
// aggregates count all.
func TestEventFrameWindow(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0xCD, 0x00, 0x90, 0x18, 0xFB}, // DI; loop: CALL f; JR loop
		0x9000: {0xC9},
	})
	addCall(t, p, "f=9000")
	p.SetEventFrames(1, 1)
	for i := 0; i < 3; i++ {
		m.RunFrame()
	}
	finish(t, m, p)
	rs := records(t, buf)
	s := p.Summary()
	if int64(len(rs)) != s.RecordsWritten || s.RecordsWritten+s.RecordsFiltered != s.Calls[0].Count+s.Calls[0].Open || s.RecordsFiltered == 0 {
		t.Fatalf("summary %+v, %d records", s, len(rs))
	}
	for _, r := range rs {
		if r.i("frame_out") != 1 {
			t.Fatalf("record %v", r)
		}
	}
}

// A page qualifier tells apart two routines at one address.
func TestCallProfilePage(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		// DI; NEXTREG $56,20; CALL $C000; NEXTREG $56,21; CALL $C000; HALT
		0x8000: {0xF3, 0xED, 0x91, 0x56, 20, 0xCD, 0x00, 0xC0, 0xED, 0x91, 0x56, 21, 0xCD, 0x00, 0xC0, 0x76},
	})
	m.Page(20)[0], m.Page(20)[1] = 0x00, 0xC9 // NOP; RET
	m.Page(21)[0] = 0xC9                      // RET
	addCall(t, p, "a=C000@20")
	addCall(t, p, "b=C000@21")
	m.RunFrame()
	finish(t, m, p)
	rs := records(t, buf)
	if len(rs) != 2 || rs[0]["name"] != "a" || rs[0].i("t_incl") != 14 || rs[1]["name"] != "b" || rs[1].i("t_incl") != 10 {
		t.Fatalf("records %v", rs)
	}
}

// A speed change inside a call: T counts as executed, across the frame
// whose length changes with the speed.
func TestCallProfileSpeedChange(t *testing.T) {
	m, p, buf := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0xCD, 0x00, 0x90, 0x76},
		0x9000: {
			0xED, 0x91, 0x07, 0x03, // NEXTREG $07,3: 28 MHz from the next frame
			0x21, 0x00, 0x60, // LD HL,$6000
			0x2B, 0x7C, 0xB5, 0x20, 0xFB, // 24576 iterations: past frame 1
			0xC9,
		},
	})
	addCall(t, p, "f=9000")
	var tIn, tOut, fOut int
	m.Trace = func(pc uint16) {
		switch {
		case pc == 0x9000:
			tIn = m.CPU.Tstates
		case pc == 0x8004 && fOut == 0:
			tOut, fOut = m.CPU.Tstates, int(m.Frames())
		}
	}
	for i := 0; i < 3 && fOut == 0; i++ {
		m.RunFrame()
	}
	finish(t, m, p)
	rs := records(t, buf)
	if fOut < 1 || len(rs) != 1 {
		t.Fatalf("frame out %d, records %v", fOut, rs)
	}
	before := 70908 + 8*70908*(fOut-1) // frame 0 at 3.5 MHz, then 28 MHz
	if r := rs[0]; r.i("t_incl") != int64(before-tIn+tOut) || r.i("abs_t_out") != int64(before+tOut) || r.i("frame_out") != int64(fOut) {
		t.Fatalf("record %v, want incl %d", r, before-tIn+tOut)
	}
	if m.Speed() != 8 {
		t.Fatalf("speed %d", m.Speed())
	}
}

// The stack cap: a routine that recurses forever stops the call profile
// with an error instead of growing.
func TestCallProfileDepthCap(t *testing.T) {
	m, p, _ := evMachine(t, map[uint16][]byte{
		0x8000: {0xF3, 0x31, 0x00, 0x00, 0xCD, 0x00, 0x90}, // DI; LD SP,0; CALL f
		0x9000: {0xCD, 0x00, 0x90},                         // f: CALL f
	})
	addCall(t, p, "f=9000")
	m.RunFrame()
	if err := p.Err(); err == nil || !strings.Contains(err.Error(), "more than 1024") || p.Summary().MaxDepth != MaxCallDepth {
		t.Fatalf("err %v", err)
	}
}

type countWriter struct{ n, writes int }

func (w *countWriter) Write(b []byte) (int, error) { w.n += len(b); w.writes++; return len(b), nil }

// Records reach the writer while the run goes on (at frame ends at the
// latest), and many calls do not grow memory.
func TestCallProfileStreamsBounded(t *testing.T) {
	m := New()
	m.Load(0x8000, []byte{0xF3, 0xCD, 0x00, 0x90, 0x18, 0xFB}) // DI; loop: CALL f; JR loop
	m.Load(0x9000, []byte{0xC9})
	m.Load(0x8010, []byte{0x00})
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xC000)
	var w countWriter
	p := &Profiler{Events: &w}
	m.SetProfiler(p)
	addCall(t, p, "f=9000")
	addMark(t, p, "m=8001")
	m.RunFrame()
	if w.n == 0 {
		t.Fatal("nothing written after the first frame")
	}
	n0 := w.n
	m.RunFrame()
	if w.n <= n0 {
		t.Fatal("second frame wrote nothing")
	}
	// 70908 / 39 T: about 1800 calls and marks per frame
	allocs := testing.AllocsPerRun(20, m.RunFrame)
	base := New()
	base.Load(0x8000, []byte{0xF3, 0xCD, 0x00, 0x90, 0x18, 0xFB})
	base.Load(0x9000, []byte{0xC9})
	base.CPU.SetPC(0x8000)
	base.CPU.SetSP(0xC000)
	base.SetProfiler(&Profiler{})
	baseAllocs := testing.AllocsPerRun(20, base.RunFrame)
	if allocs > baseAllocs+1 {
		t.Fatalf("%.1f allocations per frame with calls and marks, %.1f without", allocs, baseAllocs)
	}
	var ms0, ms1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&ms0)
	for i := 0; i < 60; i++ { // > 100 000 calls
		m.RunFrame()
	}
	runtime.GC()
	runtime.ReadMemStats(&ms1)
	if c := p.Summary().Calls[0].Count; c < 100000 {
		t.Fatalf("%d calls", c)
	}
	if grow := int64(ms1.HeapAlloc) - int64(ms0.HeapAlloc); grow > 1<<20 {
		t.Fatalf("heap grew %d bytes over 100 000 calls", grow)
	}
}

// Marks only: the per-frame line is that of a profile without them.
func TestPerFrameLineUnchangedByMarks(t *testing.T) {
	a, b := benchMachine(), benchMachine()
	a.SetProfiler(&Profiler{})
	pb := &Profiler{}
	b.SetProfiler(pb)
	addMark(t, pb, "loop=8006")
	for i := 0; i < 3; i++ {
		a.RunFrame()
		b.RunFrame()
		if x, y := string(a.prof.Last.AppendJSON(nil)), string(b.prof.Last.AppendJSON(nil)); x != y {
			t.Fatalf("frame %d:\n%s\n%s", i, x, y)
		}
	}
	if pb.Summary().Marks[0].Count == 0 {
		t.Fatal("mark never hit")
	}
}
