package meduza

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/nanz"
	"github.com/minz/minzc/pkg/pipeline"
	"github.com/minz/minzc/pkg/z80asm"
)

// nanzProgram compiles a Nanz program (imports resolve against stdlib/) to
// a Z80 image at $8000 that sets the stack and calls main; main ends with
// md_exit(). It returns the image and the symbol table.
func nanzProgram(t *testing.T, src string) ([]byte, map[string]int) {
	t.Helper()
	hm, err := nanz.ParseWithOpts(src, "prog.nanz", nanz.ParseOpts{BaseDir: ".", StdlibDir: "../../../stdlib"})
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	st, err := pipeline.CompileHIRSteps(hm, pipeline.DefaultOptions())
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	res, err := z80asm.NewAssembler().AssembleString("ORG 0x8000\n  LD SP, 0xFF00\n  CALL main\n  DI\n  HALT\n" + st.Assembly)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	return res.Binary, res.Symbols
}

type image struct {
	bin []byte
	sym map[string]int
}

var images = map[string]image{} // compiled programs by source (tests run sequentially)

func loadNanz(t *testing.T, m *Machine, srcs ...string) []map[string]int {
	t.Helper()
	var syms []map[string]int
	for i, src := range srcs {
		img, ok := images[src]
		if !ok {
			img.bin, img.sym = nanzProgram(t, src)
			images[src] = img
		}
		bin, sym := img.bin, img.sym
		m.CPUs[i].Load(0x8000, bin)
		m.CPUs[i].Core.Reset(0x8000)
		syms = append(syms, sym)
	}
	return syms
}

// The ping-pong of meduza_test.go written with the library: CPU 0 sends 16
// messages of 4 bytes on channel 0 and reads each reply from channel 1,
// then closes channel 0; CPU 1 answers every message with each byte + 1
// until it sees the end of the stream.
const nanzPing = `import meduza.chan { * }
global data: [u8; 64]
global replies: [u8; 64]
global status: [u8; 2]
fun main() -> void {
    SLEEP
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

const nanzPong = `import meduza.chan { * }
global msg: [u8; 4]
global rounds: [u8; 2]
fun main() -> void {
    SLEEP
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

func sleepMode(src string, sleep bool) string {
	repl := ""
	if sleep {
		repl = "md_sleep_init()"
	}
	return string(bytes.Replace([]byte(src), []byte("SLEEP"), []byte(repl), 1))
}

func TestNanzPingPong(t *testing.T) {
	for _, sleep := range []bool{false, true} {
		name := map[bool]string{false: "poll", true: "sleep"}[sleep]
		t.Run(name, func(t *testing.T) {
			run := func(opt Options) (*Machine, []map[string]int) {
				m := NewWith(2, opt)
				m.Connect(0, 0, 1).Width = 4
				m.Connect(1, 1, 0).Width = 4
				syms := loadNanz(t, m, sleepMode(nanzPing, sleep), sleepMode(nanzPong, sleep))
				if stop := m.Run(5_000_000); stop != AllDone {
					t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
				}
				if len(m.Errors) != 0 {
					t.Fatalf("protocol errors: %v", m.Errors)
				}
				return m, syms
			}
			check := func(m *Machine, syms []map[string]int, what string) {
				ping, pong := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
				if s := ping[syms[0]["status"]]; s != 0 {
					t.Fatalf("%s: ping status %d", what, s)
				}
				for i := 0; i < 64; i++ {
					want := byte(i*37+11) + 1
					if got := ping[syms[0]["replies"]+i]; got != want {
						t.Fatalf("%s: reply byte %d = %02X, want %02X", what, i, got, want)
					}
				}
				if n := pong[syms[1]["rounds"]]; n != 16 {
					t.Fatalf("%s: pong answered %d rounds", what, n)
				}
			}
			m, syms := run(Options{})
			check(m, syms, "default")
			lo, avg, hi := rttStats(roundTrips(m))
			t.Logf("%s: Nanz library round trip min %d / avg %d / max %d T; %d interrupts; end T %d",
				name, lo, avg, hi, countOps(m, 0, OpInt)+countOps(m, 1, OpInt), m.CPUs[0].Time())
			if a, b := m.TraceHash(), func() string { m2, _ := run(Options{}); return m2.TraceHash() }(); a != b {
				t.Fatalf("traces differ between runs")
			}
			for s := 1; s <= seeds(); s++ {
				m, syms := run(Options{Perturb: &Perturb{Seed: uint64(s), MaxDelay: 7}})
				check(m, syms, fmt.Sprintf("seed %d", s))
			}
		})
	}
}

// TestNanzStream0053: the Meduza binding of the ADR 0053 contract. CPU 0
// writes chunks of 5, 0 and 200 bytes and finishes output; CPU 1 reads
// until EOF, counts empty progress chunks and copies the bytes.
func TestNanzStream0053(t *testing.T) {
	transport, err := os.ReadFile("../../../stdlib/meduza/stream0053.nanz")
	if err != nil {
		t.Fatal(err)
	}
	common := `global input_chunk:[u8;256]
global chunk_capacity:u16
global input_padding:u8
global input_padding_quantum:u16
`
	producer := string(transport) + common + `
global sizes:[u16;3] = [5, 0, 200]
global fault:[u8;1]
fun main() -> void {
    if create_output() != 0 { fault[0] = 1 }
    var seq:u8 = 0
    var c:u16 = 0
    while c < 3 {
        let n:u16 = sizes[c]
        var k:u16 = 0
        while k < n {
            input_chunk[k] = seq
            seq = seq + 1
            k = k + 1
        }
        if write_chunk(n) != u32(n) { fault[0] = 2 }
        c = c + 1
    }
    if finish(1) != 0 { fault[0] = 3 }
    md_exit()
}
`
	consumer := string(transport) + common + `
global got:[u8;256]
global total:[u16;1]
global empties:[u8;1]
global chunks:[u8;1]
global fault:[u8;1]
fun main() -> void {
    md_input_channel = 1
    if open_input() != 0 { fault[0] = 1 }
    var running:u8 = 1
    while running != 0 {
        let r:u32 = read_chunk()
        let status:u16 = u16(r >> 16)
        let count:u16 = u16(r)
        if status == 1 {
            if count != 0 { fault[0] = 2 }
            running = 0
        } else {
            if status != 0 { fault[0] = 3
                running = 0 }
            chunks[0] = chunks[0] + 1
            if count == 0 { empties[0] = empties[0] + 1 }
            var k:u16 = 0
            while k < count {
                got[total[0]] = input_chunk[k]
                total[0] = total[0] + 1
                k = k + 1
            }
        }
    }
    finish(0)
    md_exit()
}
`
	m := New(2)
	m.Connect(1, 0, 1) // variable width: [count][bytes]
	syms := loadNanz(t, m, producer, consumer)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	p, c := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	if p[syms[0]["fault"]] != 0 || c[syms[1]["fault"]] != 0 || len(m.Errors) != 0 {
		t.Fatalf("faults producer %d consumer %d; errors %v", p[syms[0]["fault"]], c[syms[1]["fault"]], m.Errors)
	}
	total := int(c[syms[1]["total"]]) | int(c[syms[1]["total"]+1])<<8
	if total != 205 || c[syms[1]["chunks"]] != 3 || c[syms[1]["empties"]] != 1 {
		t.Fatalf("total %d, chunks %d, empty %d", total, c[syms[1]["chunks"]], c[syms[1]["empties"]])
	}
	for i := 0; i < total; i++ {
		if c[syms[1]["got"]+i] != byte(i) {
			t.Fatalf("byte %d = %d", i, c[syms[1]["got"]+i])
		}
	}
	if ch := m.Channel(1); ch.Commits != 3 || ch.Taken != 3 || !ch.closed {
		t.Fatalf("channel: %d commits, %d taken, closed %v", ch.Commits, ch.Taken, ch.closed)
	}
}

// TestNanzSendErrors: an error left by an earlier operation (a stray TAKE
// by the sender) is sticky: md_send finds it, sends nothing and returns
// MD_REJECTED until md_clear. An element that was delivered is never
// reported as an error. A send the device rejects (wrong width) returns
// MD_REJECTED and cleans up after itself, so the next send succeeds.
func TestNanzSendErrors(t *testing.T) {
	sender := `import meduza.chan { * }
global data: [u8; 4] = [0x11, 0x22, 0x33, 0x44]
global res: [u8; 8]
fun main() -> void {
    md_select(0)
    md_out(MD_PORT_CMD, MD_CMD_TAKE)
    res[0] = md_send(0, &data[0], 4)
    md_clear(0)
    res[1] = md_send(0, &data[0], 4)
    res[2] = md_send(0, &data[0], 2)
    res[3] = md_status(0)
    res[4] = md_send(0, &data[0], 4)
    md_close(0)
    md_exit()
}
`
	receiver := `import meduza.chan { * }
global got: [u8; 16]
global n: [u8; 1]
fun main() -> void {
    var k: u8 = 0
    while md_recv(0, &got[k], 4) == MD_OK { k = k + 4 }
    n[0] = k
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1).Width = 4
	syms := loadNanz(t, m, sender, receiver)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	s, r := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	res := s[syms[0]["res"] : syms[0]["res"]+5]
	if !bytes.Equal(res, []byte{2, 0, 2, StTxFree | StDelivered, 0}) {
		t.Fatalf("results % X, want 02 00 02 0A 00 (REJECTED, OK, REJECTED, clean status, OK)", res)
	}
	if n := r[syms[1]["n"]]; n != 8 {
		t.Fatalf("receiver got %d bytes, want 8", n)
	}
	for i := 0; i < 8; i++ {
		if g := r[syms[1]["got"]+i]; g != byte(0x11*(i%4+1)) {
			t.Fatalf("byte %d = %02X", i, g)
		}
	}
	if len(m.Errors) != 2 || !strings.Contains(m.Errors[0], "TAKE on channel 0") || !strings.Contains(m.Errors[1], "of width 4") {
		t.Fatalf("errors %q", m.Errors)
	}
}

// TestNanzRecvLength: md_recv with a length that does not match the element
// returns MD_REJECTED in both directions (element shorter or longer than
// len) and leaves the element in the channel, so a receive with the right
// length gets it whole.
func TestNanzRecvLength(t *testing.T) {
	sender := `import meduza.chan { * }
global data: [u8; 4] = [0x11, 0x22, 0x33, 0x44]
global res: [u8; 2]
fun main() -> void {
    res[0] = md_send(0, &data[0], 2)
    res[1] = md_send(0, &data[0], 4)
    md_close(0)
    md_exit()
}
`
	receiver := `import meduza.chan { * }
global buf: [u8; 8]
global res: [u8; 6]
global seen: [u8; 8]
fun main() -> void {
    res[0] = md_recv(0, &buf[0], 4)
    res[1] = md_recv(0, &buf[0], 2)
    seen[0] = buf[0]
    seen[1] = buf[1]
    res[2] = md_recv(0, &buf[0], 2)
    res[3] = md_recv(0, &buf[0], 4)
    seen[2] = buf[0]
    seen[3] = buf[1]
    seen[4] = buf[2]
    seen[5] = buf[3]
    res[4] = md_recv(0, &buf[0], 4)
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1)
	syms := loadNanz(t, m, sender, receiver)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	s, r := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	if got := s[syms[0]["res"] : syms[0]["res"]+2]; !bytes.Equal(got, []byte{MdOK, MdOK}) {
		t.Fatalf("send results % X", got)
	}
	want := []byte{MdRejected, MdOK, MdRejected, MdOK, MdEOF}
	if got := r[syms[1]["res"] : syms[1]["res"]+5]; !bytes.Equal(got, want) {
		t.Fatalf("receive results % X, want % X", got, want)
	}
	if got := r[syms[1]["seen"] : syms[1]["seen"]+6]; !bytes.Equal(got, []byte{0x11, 0x22, 0x11, 0x22, 0x33, 0x44}) {
		t.Fatalf("data % X", got)
	}
	if ch := m.Channel(0); ch.Commits != 2 || ch.Taken != 2 {
		t.Fatalf("%d commits, %d taken", ch.Commits, ch.Taken)
	}
	// the first read past the element is the error; the next is refused
	if errorsContaining(m, "past the element") != 1 || len(m.Errors) != 1 || m.Refused != 1 {
		t.Fatalf("errors %q, %d refused", m.Errors, m.Refused)
	}
}

// Library result codes (stdlib/meduza/chan.nanz).
const (
	MdOK       = 0
	MdEOF      = 1
	MdRejected = 2
	MdEmpty    = 3
)

// TestNanzPostTryStatusID: md_id, md_status (also of an unconnected
// channel), md_post (depth 1: returns once committed) and md_try_recv
// (MD_EMPTY while nothing is there, then the elements, then MD_EOF).
func TestNanzPostTryStatusID(t *testing.T) {
	sender := `import meduza.chan { * }
global data: [u8; 4] = [0x11, 0x22, 0x33, 0x44]
global res: [u8; 6]
fun main() -> void {
    res[0] = md_id()
    res[1] = md_status(0)
    res[2] = md_status(5)
    res[3] = md_post(0, &data[0], 2)
    res[4] = md_post(0, &data[2], 2)
    md_close(0)
    md_exit()
}
`
	receiver := `import meduza.chan { * }
global buf: [u8; 8]
global res: [u8; 8]
fun main() -> void {
    res[0] = md_id()
    res[1] = md_try_recv(1, &buf[0], 2)
    var k: u8 = 2
    while k < 5 {
        var r: u8 = md_try_recv(0, &buf[(k - 2) * 2], 2)
        while r == MD_EMPTY {
            r = md_try_recv(0, &buf[(k - 2) * 2], 2)
        }
        res[k] = r
        k = k + 1
    }
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(1, 0, 1) // never used: md_try_recv finds it empty
	syms := loadNanz(t, m, sender, receiver)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	s, r := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	if got, want := s[syms[0]["res"]:syms[0]["res"]+5], []byte{0, StTxFree | StDelivered, 0, MdOK, MdOK}; !bytes.Equal(got, want) {
		t.Fatalf("sender results % X, want % X (id, status, unconnected status, post, post)", got, want)
	}
	if got, want := r[syms[1]["res"]:syms[1]["res"]+5], []byte{1, MdEmpty, MdOK, MdOK, MdEOF}; !bytes.Equal(got, want) {
		t.Fatalf("receiver results % X, want % X (id, empty, OK, OK, EOF)", got, want)
	}
	if got := r[syms[1]["buf"] : syms[1]["buf"]+4]; !bytes.Equal(got, []byte{0x11, 0x22, 0x33, 0x44}) {
		t.Fatalf("data % X", got)
	}
	if len(m.Errors) != 0 {
		t.Fatalf("errors %v", m.Errors)
	}
	// md_post does not wait for the TAKE: the first post returns before the
	// receiver takes the element (the second one waits for that TAKE).
	var takeT int64 = -1
	for _, e := range m.Trace {
		if e.CPU == 1 && e.Op == OpOut && e.Port == PortCmd && e.Val == CmdTake {
			takeT = e.T
			break
		}
	}
	var commits []int64
	for _, e := range m.Trace {
		if e.CPU == 0 && e.Op == OpOut && e.Port == PortCmd && e.Val == CmdCommit {
			commits = append(commits, e.T)
		}
	}
	if len(commits) != 2 || commits[1] < takeT {
		t.Fatalf("commits at %v, first TAKE at %d", commits, takeT)
	}
}

// TestNanzDiscard: the receiver expects 2-byte elements, gets a 4-byte one
// (MD_REJECTED, element kept), drops it with md_discard and receives the
// next one; md_discard on an empty channel is MD_EMPTY. The sender's
// rendezvous completes for the dropped element too (it was taken).
func TestNanzDiscard(t *testing.T) {
	send := `import meduza.chan { * }
global a: [u8; 4] = [0x11, 0x22, 0x33, 0x44]
global b: [u8; 2] = [0x55, 0x66]
global res: [u8; 2]
fun main() -> void {
    res[0] = md_send(0, &a[0], 4)
    res[1] = md_send(0, &b[0], 2)
    md_exit()
}
`
	recv := `import meduza.chan { * }
global buf: [u8; 2]
global res: [u8; 4]
fun main() -> void {
    res[0] = md_recv(0, &buf[0], 2)
    res[1] = md_discard(0)
    res[2] = md_recv(0, &buf[0], 2)
    res[3] = md_discard(0)
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1) // variable width
	syms := loadNanz(t, m, send, recv)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	s, r := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	got := r[syms[1]["res"] : syms[1]["res"]+4]
	if want := []byte{2, 0, 0, 3}; !bytes.Equal(got, want) { // REJECTED, OK, OK, EMPTY
		t.Fatalf("receiver results % X, want % X", got, want)
	}
	if buf := r[syms[1]["buf"] : syms[1]["buf"]+2]; !bytes.Equal(buf, []byte{0x55, 0x66}) {
		t.Fatalf("second element % X", buf)
	}
	if res := s[syms[0]["res"] : syms[0]["res"]+2]; !bytes.Equal(res, []byte{0, 0}) {
		t.Fatalf("sender results % X", res)
	}
	if ch := m.Channel(0); ch.Commits != 2 || ch.Taken != 2 {
		t.Fatalf("%d commits, %d taken", ch.Commits, ch.Taken)
	}
}

// TestNanzZeroLenTakeLen: a length of 0 is refused before any port access
// (the block helpers would read 0 as 256); md_take with no element issues
// no TAKE; md_len reports 5, 256 and 0.
func TestNanzZeroLenTakeLen(t *testing.T) {
	send := `import meduza.chan { * }
global big: [u8; 256]
global small: [u8; 5] = [1, 2, 3, 4, 5]
global res: [u8; 3]
fun main() -> void {
    res[0] = md_post(0, &small[0], 0)
    res[1] = md_send(0, &small[0], 5)
    big[0] = 0xAB
    res[2] = md_send(0, &big[0], 0)
    md_put_block(&big[0], 0)
    md_out(MD_PORT_CMD, MD_CMD_COMMIT)
    md_exit()
}
`
	recv := `import meduza.chan { * }
global buf: [u8; 8]
global res: [u8; 8]
global lens: [u16; 3]
fun main() -> void {
    md_select(1)
    res[0] = md_take()
    res[1] = md_recv(0, &buf[0], 0)
    while (md_status(0) & MD_ST_RX) == 0 { }
    lens[0] = md_len(0)
    res[2] = md_recv(0, &buf[0], 5)
    while (md_status(0) & MD_ST_RX) == 0 { }
    lens[1] = md_len(0)
    res[3] = md_discard(0)
    lens[2] = md_len(0)
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(1, 0, 1)
	syms := loadNanz(t, m, send, recv)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	if len(m.Errors) != 0 {
		t.Fatalf("errors %v (md_take on an empty channel must not TAKE)", m.Errors)
	}
	s, r := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	if got := s[syms[0]["res"] : syms[0]["res"]+3]; !bytes.Equal(got, []byte{2, 0, 2}) { // REJECTED, OK, REJECTED
		t.Fatalf("sender results % X", got)
	}
	if got := r[syms[1]["res"] : syms[1]["res"]+4]; !bytes.Equal(got, []byte{3, 2, 0, 0}) { // EMPTY, REJECTED, OK, OK
		t.Fatalf("receiver results % X", got)
	}
	l := syms[1]["lens"]
	lens := []int{int(r[l]) | int(r[l+1])<<8, int(r[l+2]) | int(r[l+3])<<8, int(r[l+4]) | int(r[l+5])<<8}
	if lens[0] != 5 || lens[1] != 256 || lens[2] != 0 {
		t.Fatalf("md_len %v, want [5 256 0]", lens)
	}
	if ch := m.Channel(0); ch.Commits != 2 || ch.Taken != 2 {
		t.Fatalf("%d commits, %d taken (a zero length must commit nothing)", ch.Commits, ch.Taken)
	}
}

// TestNanzSleepNMIWindow: the receiver sleeps in md_recv (md_sleep_init)
// and an NMI whose handler is RETN lands right after the wait's EI, before
// its HALT, while the sender's COMMIT sweeps across the IN..EI window. With
// a bare RET as the IM 1 handler, the INT accepted after RETN returns into
// the HALT with interrupts off and the receiver sleeps for good; the
// library's handler skips that HALT. No sweep point may deadlock.
func TestNanzSleepNMIWindow(t *testing.T) {
	send := `import meduza.chan { * }
global b: [u8; 1] = [0x5A]
fun main() -> void {
    md_post(0, &b[0], 1)
    md_exit()
}
`
	recv := `import meduza.chan { * }
global buf: [u8; 1]
global res: [u8; 1]
fun main() -> void {
    md_sleep_init()
    res[0] = md_recv(0, &buf[0], 1)
    md_exit()
}
`
	setup := func(senderDelay int) (*Machine, []map[string]int) {
		m := New(2)
		m.TraceInstr = true
		m.Connect(0, 0, 1)
		syms := loadNanz(t, m, send, recv)
		m.CPUs[1].Load(0x66, []byte{0xED, 0x45}) // retn
		m.CPUs[0].Core.Stall(senderDelay)
		return m, syms
	}
	// the receiver's first EI inside the wait, with the sender far away
	m, _ := setup(1 << 20)
	m.Run(50_000)
	eiT := int64(-1)
	for _, e := range m.Trace {
		if e.CPU == 1 && e.Op == OpInstr && e.Val == 0xFB {
			eiT = e.T
			break
		}
	}
	if eiT < 0 {
		t.Fatalf("the receiver never reached EI")
	}
	// the sender's COMMIT time with no delay
	m, _ = setup(0)
	m.Run(1 << 20)
	var commitT int64
	for _, e := range m.Trace {
		if e.CPU == 0 && e.Op == OpOut && e.Port == PortCmd && e.Val == CmdCommit {
			commitT = e.T
		}
	}
	hit := 0
	for d := int(eiT - commitT - 60); d <= int(eiT-commitT+4); d++ {
		if d < 0 {
			continue
		}
		m, syms := setup(d)
		if err := m.NMIAt(1, int(eiT)+1); err != nil {
			t.Fatal(err)
		}
		stop := m.Run(1 << 20)
		if stop != AllDone || m.CPUs[1].RAM[syms[1]["buf"]] != 0x5A {
			t.Fatalf("sender delay %d: %v, byte %02X", d, stop, m.CPUs[1].RAM[syms[1]["buf"]])
		}
		if countOps(m, 1, OpNMI) == 1 && countOps(m, 1, OpInt) > 0 {
			hit++
		}
	}
	if hit == 0 {
		t.Fatalf("no sweep point took the INT after the NMI: the test proves nothing")
	}
	t.Logf("EI at %d; %d sweep points took the INT right after the NMI's RETN", eiT, hit)
}

// TestNanzSleepIsolation: the ping-pong in sleep mode where each CPU also
// has an unrelated inbound channel that is closed (CLOSED holds for good).
// The library arms only the channel it waits on, so the closed ones cause
// no wakes: the interrupt count equals the plain sleep ping-pong's. CPU 0
// uses the IM 2 path (its $0038 stays untouched, as with a ROM there), and
// the program's own MASK survives the library's waits.
func TestNanzSleepIsolation(t *testing.T) {
	ping := `import meduza.chan { * }
global data: [u8; 64]
global replies: [u8; 64]
global status: [u8; 2]
fun main() -> void {
    md_sleep_init_im2(0x7E)
    md_out(MD_PORT_MASK, 0x20)
    md_close(6)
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
    status[1] = md_in(MD_PORT_MASK)
    md_close(0)
    md_exit()
}
`
	pong := `import meduza.chan { * }
global msg: [u8; 4]
global rounds: [u8; 2]
fun main() -> void {
    md_sleep_init()
    md_close(5)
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
	m := New(2)
	m.Connect(0, 0, 1).Width = 4
	m.Connect(1, 1, 0).Width = 4
	m.Connect(5, 1, 0) // closed by CPU 1 at once: CLOSED at CPU 0 for good
	m.Connect(6, 0, 1) // closed by CPU 0 at once: CLOSED at CPU 1 for good
	syms := loadNanz(t, m, ping, pong)
	for a := 0x38; a < 0x48; a++ {
		m.CPUs[0].RAM[a] = 0xAA // a ROM would ignore writes here
	}
	if stop := m.Run(10_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	p := m.CPUs[0].RAM[:]
	if p[syms[0]["status"]] != 0 || len(m.Errors) != 0 {
		t.Fatalf("status %d; errors %v", p[syms[0]["status"]], m.Errors)
	}
	for i := 0; i < 64; i++ {
		if got, want := p[syms[0]["replies"]+i], byte(i*37+11)+1; got != want {
			t.Fatalf("reply byte %d = %02X, want %02X", i, got, want)
		}
	}
	for a := 0x38; a < 0x48; a++ {
		if p[a] != 0xAA {
			t.Fatalf("CPU 0's $%04X was written: the IM 2 path must not touch $0038", a)
		}
	}
	if got := p[syms[0]["status"]+1]; got != 0x20 {
		t.Fatalf("MASK after the waits %02X, want the program's 20", got)
	}
	ints := countOps(m, 0, OpInt) + countOps(m, 1, OpInt)
	if ints > 70 {
		t.Fatalf("%d interrupts: the closed channels woke the waits (plain sleep ping-pong: 64)", ints)
	}
	t.Logf("%d interrupts for 16 rounds with two closed side channels", ints)
}
