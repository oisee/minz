package meduza

import (
	"encoding/hex"
	"os"
	"strconv"
	"testing"
)

// Golden traces of the ping-pong (format: TraceBytes). Updated when STATUS
// gained bit 6 UNREAD: with that bit masked the traces equal the earlier
// golden ones, so timing did not change. A change here means
// the observable timing of the model changed: say why in the commit.
// Checked on two linux/amd64 machines with the same test binary.
var golden = map[string]string{
	"take/poll": "df0c2f3365163a385817d1e2f607aa9bf91ab9aaa594f3142207cae360c98ddb",
	"take/im1":  "fb5cd5dc8825de0133f6ee5549ab2d65ec809fcf0dee103a1b176e1685a691bc",
	"take/im2":  "bf26d8899c32d28adece814c9393e1c672367afae0563483f37bfbe6a9cc8735",
	"auto/im1":  "7c046fa538b8950c7cd2e0b9326445b6ee05a1ad61a25df3bf0ee9d592859966",
}

func TestGoldenTrace(t *testing.T) {
	for _, k := range []take{byTake, byAuto} {
		for _, w := range []wait{poll, im1, im2} {
			name := k.String() + "/" + w.String()
			want, ok := golden[name]
			if !ok {
				continue
			}
			if got := pingPong(t, w, k, Options{}).TraceHash(); got != want {
				t.Errorf("%s: trace sha256 %s, golden %s", name, got, want)
			}
		}
	}
}

// TestTraceFormat freezes the binary layout of one event.
func TestTraceFormat(t *testing.T) {
	m := New(1)
	m.Trace = []Event{{T: 0x0102030405, CPU: 7, PC: 0xBEEF, Op: OpOut, Port: PortData, Val: 0x5A}}
	want := "0504030201000000" + "07" + "efbe" + "4f" + "e5" + "5a"
	if got := hex.EncodeToString(m.TraceBytes()); got != want {
		t.Fatalf("event bytes %s, want %s", got, want)
	}
}

// seeds is the number of seeds in permutation tests: MEDUZA_SEEDS, default 16.
func seeds() int {
	if n, err := strconv.Atoi(os.Getenv("MEDUZA_SEEDS")); err == nil && n > 0 {
		return n
	}
	return 16
}

// TestPermutedPingPong runs the ping-pong with seeded tie-breaks and router
// delays of 0-7 T. Each seed must still deliver everything in order, and the
// seeds must actually give different interleavings.
func TestPermutedPingPong(t *testing.T) {
	for _, k := range []take{byTake, byAuto} {
		for _, w := range []wait{poll, im1, im2} {
			hashes := map[string]bool{}
			for s := 0; s < seeds(); s++ {
				m := pingPong(t, w, k, Options{Perturb: &Perturb{Seed: uint64(s), MaxDelay: 7}})
				checkPingPong(t, m)
				hashes[m.TraceHash()] = true
			}
			if len(hashes) < 2 {
				t.Fatalf("%v/%v: every seed gave the same trace", k, w)
			}
		}
	}
}

func TestPermutedLostWakeup(t *testing.T) {
	for _, w := range []wait{im1, im2} {
		for s := 0; s < seeds(); s++ {
			for pad := 0; pad < 40; pad++ {
				if ok, stop := lostWakeup(t, w, pad, Options{Perturb: &Perturb{Seed: uint64(s), MaxDelay: 7}}); !ok {
					t.Fatalf("%v seed %d pad %d: lost (%v)", w, s, pad, stop)
				}
			}
		}
	}
}

func TestPermutedDeterministic(t *testing.T) {
	opt := Options{Perturb: &Perturb{Seed: 42, MaxDelay: 7}}
	if a, b := pingPong(t, im1, byTake, opt).TraceHash(), pingPong(t, im1, byTake, opt).TraceHash(); a != b {
		t.Fatalf("same seed, different traces")
	}
}

// TestLateAccessGap documents the known gap of the instruction-stepped
// core (ADR 0059): CPU 1 commits at T 11, CPU 0 reads STATUS at T 12 inside
// an instruction that started at T 0. On hardware the read sees RX_READY
// (the reference below, worked out cycle by cycle); the model runs CPU 0's
// whole instruction first and misses it. Expected to fail until a
// bus-cycle core exists; an unexpected pass means the gap is closed and the
// ADR must be updated.
func TestLateAccessGap(t *testing.T) {
	m := New(2)
	m.Connect(0, 1, 0)
	// CPU 0: LD BC,$00E7 is set by the host; IN A,(C) = 12 T, port read at T 12.
	c0 := m.CPUs[0]
	c0.Load(0x8000, []byte{0xED, 0x78, 0x32, 0x00, 0x90}) // in a,(c); ld ($9000),a
	c0.Load(0x8005, []byte{0x3E, CtlExit, 0xD3, PortCtl})
	c0.Core.Reset(0x8000)
	// CPU 1: one byte staged on channel 0; OUT (n),A = 11 T, port write at T 11.
	c1 := m.CPUs[1]
	c1.Load(0x8000, []byte{0xD3, PortCmd, 0x3E, CtlExit, 0xD3, PortCtl})
	c1.Core.Reset(0x8000)
	c1.sel, c1.tx[0] = 0, []byte{0x5A}
	setBC(t, c0, 0x00E7)
	setA(t, c1, CmdCommit)
	if stop := m.Run(1000); stop != AllDone {
		t.Fatalf("stopped: %v %v", stop, m.Errors)
	}
	const reference = StRxReady // hardware: commit at 11 < read at 12
	if got := c0.RAM[0x9000]; got&StRxReady == reference {
		t.Fatalf("CPU 0 saw RX_READY: the late-access gap is closed; update ADR 0059 and remove this marker")
	}
	t.Skip("known gap: a read late in an instruction misses a change stamped earlier by a CPU that is behind (<= one instruction)")
}

// setBC and setA set registers through a few injected instructions run
// before the program (the Core interface has no register writes).
func setBC(t *testing.T, c *CPU, v uint16) { preload(t, c, []byte{0x01, byte(v), byte(v >> 8)}) }
func setA(t *testing.T, c *CPU, v byte)    { preload(t, c, []byte{0x3E, v}) }

// preload runs code at $7000 that jumps to the current PC, at time cost the
// test accounts for by compensating the core's clock.
func preload(t *testing.T, c *CPU, code []byte) {
	t.Helper()
	pc := c.Core.State().PC
	at := uint16(0x7000)
	c.Load(at, append(code, 0xC3, byte(pc), byte(pc>>8)))
	t0 := c.Time()
	c.Core.Reset(at)
	for c.Core.State().PC != pc {
		if _, err := c.Core.Step(); err != nil {
			t.Fatal(err)
		}
	}
	// undo the time spent so the scenario starts at T 0
	if r, ok := c.Core.(*remogattoCore); ok {
		r.z.Tstates = t0
	}
}

// TestTicks: with 4 master-clock ticks per T-state every time scales by 4
// and nothing else changes (the core's time unit is the machine's, not Z80
// T-states).
func TestTicks(t *testing.T) {
	a := pingPong(t, im1, byTake, Options{})
	b := pingPong(t, im1, byTake, Options{Core: CoreOptions{TicksPerT: 4}})
	if len(a.Trace) != len(b.Trace) {
		t.Fatalf("%d vs %d events", len(a.Trace), len(b.Trace))
	}
	for i := range a.Trace {
		e := a.Trace[i]
		e.T *= 4
		if e != b.Trace[i] {
			t.Fatalf("event %d: %v, scaled %v", i, b.Trace[i], e)
		}
	}
}

// TestPortHighDecode: by default the high byte is ignored; with a full
// decode (mask $FF, high $00) OUT (C) with B != 0 misses the port.
func TestPortHighDecode(t *testing.T) {
	// OUT (n),A puts A on A8-A15, so under a full decode the exit goes
	// through OUT (C),A with B = 0.
	prog := "  ld bc,$12E1\n  in a,(c)\n  ld ($9000),a\n  ld bc,$00E1\n  in a,(c)\n  ld ($9001),a\n  ld a,CTL_EXIT\n  out (c),a\n"
	for _, tc := range []struct {
		mask       byte
		want0, wnt byte
	}{{0, 0, 0}, {0xFF, 0xFF, 0}} {
		m := NewWith(1, Options{PortHighMask: tc.mask})
		load(t, m, prog)
		if stop := m.Run(10_000); stop != AllDone {
			t.Fatalf("mask %02X: %v", tc.mask, stop)
		}
		if r := m.CPUs[0].RAM; r[0x9000] != tc.want0 || r[0x9001] != tc.wnt {
			t.Fatalf("mask %02X: ID read %02X with B=$12, %02X with B=0", tc.mask, r[0x9000], r[0x9001])
		}
	}
}
