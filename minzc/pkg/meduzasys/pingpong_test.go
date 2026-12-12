package meduzasys

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/meduza"
	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/pipeline"
	"github.com/minz/minzc/pkg/z80asm"
)

// The ping-pong of pkg/meduza (nanz_test.go) as one typed program: CPU 0
// sends 16 messages of 4 bytes and reads each reply, CPU 1 answers every
// message with each byte + 1 until EOF.
const pingPong = `import meduza.chan { * }

struct Msg { b: [u8; 4] }

global data: [u8; 64]
global replies: [u8; 64]
global status: u8
global rounds: u8

fun ping(out: send Msg, inp: recv Msg) {
    var i: u8 = 0
    while i < 64 {
        data[i] = i * 37 + 11
        i = i + 1
    }
    var m: Msg
    var r: Msg
    var round: u8 = 0
    while round < 16 {
        let off: u8 = round * 4
        var k: u8 = 0
        while k < 4 {
            m.b[k] = data[off + k]
            k = k + 1
        }
        if out.send(m) != MD_OK { status = 1 }
        if inp.recv(&r) != MD_OK { status = 2 }
        k = 0
        while k < 4 {
            replies[off + k] = r.b[k]
            k = k + 1
        }
        round = round + 1
    }
}

fun pong(inp: recv Msg, out: send Msg) {
    for m in inp {
        var k: u8 = 0
        while k < 4 {
            m.b[k] = m.b[k] + 1
            k = k + 1
        }
        out.send(m)
        rounds = rounds + 1
    }
}

system PingPong {
    chan req: Msg
    chan rep: Msg
    cpu 0: ping(req, rep)
    cpu 1: pong(req, rep)
}
`

// The hand-wired original, in sleep mode like the compiled stub.
const handPing = `import meduza.chan { * }
global data: [u8; 64]
global replies: [u8; 64]
global status: [u8; 2]
fun main() -> void {
    md_sleep_init()
    var i: u8 = 0
    while i < 64 {
        data[i] = i * 37 + 11
        i = i + 1
    }
    var r: u8 = 0
    while r < 16 {
        let off: u8 = r * 4
        if md_send(0, &data[off], 4) != MD_OK { status[0] = 1 }
        if md_recv(1, &replies[off], 4) != MD_OK { status[0] = 2 }
        r = r + 1
    }
    md_close(0)
    md_exit()
}
`

const handPong = `import meduza.chan { * }
global msg: [u8; 4]
global rounds: [u8; 2]
fun main() -> void {
    md_sleep_init()
    while md_recv(0, &msg[0], 4) == MD_OK {
        var k: u8 = 0
        while k < 4 {
            msg[k] = msg[k] + 1
            k = k + 1
        }
        md_send(1, &msg[0], 4)
        rounds[0] = rounds[0] + 1
    }
    md_exit()
}
`

func handImage(t *testing.T, src string) ([]byte, map[string]int) {
	t.Helper()
	hm, err := nanz.ParseWithOpts(src, "prog.nanz", nanz.ParseOpts{BaseDir: ".", StdlibDir: "../../../stdlib"})
	if err != nil {
		t.Fatal(err)
	}
	st, err := pipeline.CompileHIRSteps(hm, pipeline.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n  LD SP, 0xFF00\n  CALL main\n  DI\n  HALT\n" + st.Assembly)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		t.Fatal(err)
	}
	return res.Binary, res.Symbols
}

// roundTrips: per round, T-states from CPU 0's COMMIT on channel 0 to its
// read of the last reply byte.
func roundTrips(m *meduza.Machine) []int64 {
	var commits, lasts []int64
	sel, reads := byte(0), 0
	for _, e := range m.Trace {
		if e.CPU != 0 {
			continue
		}
		switch {
		case e.Op == meduza.OpOut && e.Port == meduza.PortSelect:
			sel = e.Val
		case e.Op == meduza.OpOut && e.Port == meduza.PortCmd && e.Val == meduza.CmdCommit && sel == 0:
			commits = append(commits, e.T)
		case e.Op == meduza.OpIn && e.Port == meduza.PortData:
			if reads++; reads%4 == 0 {
				lasts = append(lasts, e.T)
			}
		}
	}
	var rtt []int64
	for i := range lasts {
		rtt = append(rtt, lasts[i]-commits[i])
	}
	return rtt
}

func stats(v []int64) (lo, avg, hi int64) {
	lo, hi = v[0], v[0]
	var sum int64
	for _, x := range v {
		sum += x
		lo, hi = min(lo, x), max(hi, x)
	}
	return lo, sum / int64(len(v)), hi
}

func TestPingPong(t *testing.T) {
	p := build(t, pingPong)
	if p.Plan.Channels[0].N != 0 || p.Plan.Channels[1].N != 1 {
		t.Fatalf("channels %+v", p.Plan.Channels)
	}
	check := func(m *meduza.Machine, what string) {
		if s := peek(t, m, p, 0, "status", 1)[0]; s != 0 {
			t.Fatalf("%s: status %d", what, s)
		}
		got := peek(t, m, p, 0, "replies", 64)
		for i := range got {
			if want := byte(i*37+11) + 1; got[i] != want {
				t.Fatalf("%s: reply byte %d = %02X, want %02X", what, i, got[i], want)
			}
		}
		if n := peek(t, m, p, 1, "rounds", 1)[0]; n != 16 {
			t.Fatalf("%s: pong answered %d rounds", what, n)
		}
		for _, c := range m.CPUs {
			if !c.Exited() || c.FailStop() != nil {
				t.Fatalf("%s: cpu%d exited=%v fail=%+v", what, c.ID, c.Exited(), c.FailStop())
			}
		}
	}
	m := run(t, p, meduza.Options{}, meduza.AllDone)
	check(m, "default")
	lo, avg, hi := stats(roundTrips(m))
	t.Logf("round trip (locals) min %d / avg %d / max %d T", lo, avg, hi)
	for _, img := range p.Images {
		t.Logf("cpu%d %s: %d bytes", img.CPU, img.Stage, len(img.Bin))
	}
	for s := 1; s <= 8; s++ {
		check(run(t, p, meduza.Options{Perturb: &meduza.Perturb{Seed: uint64(s), MaxDelay: 7}}, meduza.AllDone), fmt.Sprintf("seed %d", s))
	}
}

// pingPongGlobals is pingPong with the elements in globals, as the
// hand-wired version has them: the difference that remains is the cost of
// the channel lowering itself.
func pingPongGlobals() string {
	src := strings.Replace(pingPong, `fun pong(inp: recv Msg, out: send Msg) {
    for m in inp {
        var k: u8 = 0
        while k < 4 {
            m.b[k] = m.b[k] + 1
            k = k + 1
        }
        out.send(m)
        rounds = rounds + 1
    }
}`, `global gm: Msg
fun pong(inp: recv Msg, out: send Msg) {
    while inp.recv(&gm) == MD_OK {
        var k: u8 = 0
        while k < 4 {
            gm.b[k] = gm.b[k] + 1
            k = k + 1
        }
        out.send(gm)
        rounds = rounds + 1
    }
}`, 1)
	for _, r := range [][2]string{
		{"global status: u8\n", "global status: u8\nglobal gr: Msg\nglobal gs: Msg\n"},
		{"if out.send(m) != MD_OK", "if out.send(gs) != MD_OK"},
		{"m.b[k] = data[off + k]", "gs.b[k] = data[off + k]"},
		{"inp.recv(&r)", "inp.recv(&gr)"},
		{"replies[off + k] = r.b[k]", "replies[off + k] = gr.b[k]"},
	} {
		src = strings.Replace(src, r[0], r[1], 1)
	}
	return src
}

// TestPingPongCost: the typed program's round trip against the hand-wired
// original (ADR 0060 plan: within a few T). Local struct variables cost
// more today (a stack frame reached through a spilled pointer); that is the
// code generator's, not the channels', and TestPingPong logs it.
func TestPingPongCost(t *testing.T) {
	p := build(t, pingPongGlobals())
	m := run(t, p, meduza.Options{}, meduza.AllDone)
	if s := peek(t, m, p, 0, "status", 1)[0]; s != 0 {
		t.Fatalf("status %d", s)
	}
	_, avg, _ := stats(roundTrips(m))

	hm := meduza.New(2)
	hm.Connect(0, 0, 1).Width = 4
	hm.Connect(1, 1, 0).Width = 4
	for i, src := range []string{handPing, handPong} {
		bin, _ := handImage(t, src)
		hm.CPUs[i].Load(0x8000, bin)
		hm.Start(i, 0x8000)
	}
	if stop := hm.Run(50_000_000); stop != meduza.AllDone {
		t.Fatalf("hand-wired: %v", stop)
	}
	_, havg, _ := stats(roundTrips(hm))
	t.Logf("round trip typed avg %d T, hand-wired avg %d T", avg, havg)
	if d := avg - havg; d > 20 || d < -20 {
		t.Errorf("typed round trip %d T differs from the hand-wired %d T by more than 20 T", avg, havg)
	}
}
