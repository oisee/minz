package meduza

import (
	"bytes"
	"strings"
	"testing"
)

// nmiHandler at $0066 counts NMIs in $9010, records IFF2 (LD A,I sets P/V
// from it) in $9011, and returns with RETN.
var nmiHandler = []byte{
	0xF5,             // push af
	0x3A, 0x10, 0x90, // ld a,($9010)
	0x3C,             // inc a
	0x32, 0x10, 0x90, // ld ($9010),a
	0xED, 0x57, //       ld a,i  (P/V = IFF2)
	0xF5,       // push af
	0xE1,       // pop hl (L = flags)
	0x7D,       // ld a,l
	0xE6, 0x04, //       and 4
	0x32, 0x11, 0x90, // ld ($9011),a
	0xF1,       //       pop af
	0xED, 0x45, //       retn
}

func TestNMIWakesHalt(t *testing.T) {
	for _, tc := range []struct {
		name string
		ei   bool
	}{{"di-halt", false}, {"ei-halt", true}} {
		t.Run(tc.name, func(t *testing.T) {
			pre := "  di\n"
			if tc.ei {
				pre = "  im 1\n  ei\n" // mask 0: no maskable interrupt can come
			}
			m := New(1)
			c := m.CPUs[0]
			load(t, m, "  ld sp,$FF00\n"+pre+"  halt\n  ld a,$77\n  ld ($9012),a\n"+exit)
			c.Load(0x66, nmiHandler)
			if err := m.NMIAt(0, 500); err != nil {
				t.Fatal(err)
			}
			if stop := m.Run(100_000); stop != AllDone {
				t.Fatalf("stopped: %v", stop)
			}
			if n := c.RAM[0x9010]; n != 1 {
				t.Fatalf("%d NMIs handled, want 1", n)
			}
			if c.RAM[0x9012] != 0x77 {
				t.Fatalf("RETN did not return past the HALT")
			}
			wantIFF2 := byte(0)
			if tc.ei {
				wantIFF2 = 4
			}
			if c.RAM[0x9011] != wantIFF2 {
				t.Fatalf("IFF2 in the handler %d, want %d", c.RAM[0x9011], wantIFF2)
			}
			if s := c.Core.State(); s.IFF1 != tc.ei {
				t.Fatalf("IFF1 after RETN %v, want %v", s.IFF1, tc.ei)
			}
			var nmiT int64 = -1
			for _, e := range m.Trace {
				if e.Op == OpNMI {
					nmiT = e.T
				}
			}
			if countOps(m, 0, OpNMI) != 1 || nmiT < 500 || nmiT > 504 {
				t.Fatalf("%d NMIs in the trace, last at %d", countOps(m, 0, OpNMI), nmiT)
			}
		})
	}
}

func TestNMIRefused(t *testing.T) {
	m := New(2)
	load(t, m, exit)
	m.Run(1000)
	if err := m.NMI(0); err == nil || !strings.Contains(err.Error(), "not running") {
		t.Fatalf("NMI to an exited CPU: %v", err)
	}
}

// nmiMidSend: CPU 0 writes 4 bytes one by one and commits; an NMI arrives
// after the second byte. With RETN the element arrives whole; with an
// ABORT in the handler nothing arrives. The receiver never sees a part.
func nmiMidSend(t *testing.T, abort bool) *Machine {
	send := `
  ld sp,$FF00
  xor a
  out (MD_SEL),a
  ld a,$11
  out (MD_DATA),a
  ld a,$22
  out (MD_DATA),a
  nop
  nop
  ld a,$33
  out (MD_DATA),a
  ld a,$44
  out (MD_DATA),a
  ld a,CMD_COMMIT
  out (MD_CMD),a
` + exit
	recv := im1.setup() + "  xor a\n  out (MD_SEL),a\n" + im1.rx("w") + `
  in a,(MD_STAT)
  ld ($9000),a
  ld hl,$9001
  ld bc,4*256+MD_DATA
  inir
  ld a,CMD_TAKE
  out (MD_CMD),a
` + exit
	run := func(nmiAt int) *Machine {
		m := New(2)
		m.TraceInstr = true
		m.Connect(0, 0, 1).Width = 4
		load(t, m, send, recv)
		if abort {
			// handler: ABORT the staged bytes and end the CPU (a debugger kill)
			m.CPUs[0].Load(0x66, []byte{0x3E, CmdAbort, 0xD3, PortCmd, 0x3E, CtlExit, 0xD3, PortCtl})
		} else {
			m.CPUs[0].Load(0x66, []byte{0xED, 0x45}) // retn
		}
		if nmiAt >= 0 {
			if err := m.NMIAt(0, nmiAt); err != nil {
				t.Fatal(err)
			}
		}
		m.Run(100_000)
		return m
	}
	// find the second DATA write in a run without the NMI
	dry := run(-1)
	n, at := 0, -1
	for _, e := range dry.Trace {
		if e.CPU == 0 && e.Op == OpOut && e.Port == PortData {
			if n++; n == 2 {
				at = int(e.T) + 1
			}
		}
	}
	return run(at)
}

func TestNMIMidSend(t *testing.T) {
	m := nmiMidSend(t, false)
	if countOps(m, 0, OpNMI) != 1 {
		t.Fatalf("no NMI")
	}
	if len(m.Errors) != 0 || !m.CPUs[1].Exited() {
		t.Fatalf("errors %v", m.Errors)
	}
	if got := m.CPUs[1].RAM[0x9001:0x9005]; !bytes.Equal(got, []byte{0x11, 0x22, 0x33, 0x44}) {
		t.Fatalf("received % X", got)
	}
	// the receiver saw RX only after the COMMIT
	var commitT int64
	for _, e := range m.Trace {
		if e.CPU == 0 && e.Op == OpOut && e.Port == PortCmd && e.Val == CmdCommit {
			commitT = e.T
		}
	}
	for _, e := range m.Trace {
		if e.CPU == 1 && e.Op == OpIn && e.Port == PortStatus && e.Val&StRxReady != 0 && e.T < commitT {
			t.Fatalf("RX seen at %d, before the COMMIT at %d", e.T, commitT)
		}
	}

	m = nmiMidSend(t, true)
	if stop := m.Run(100_000); stop != Deadlock { // the receiver waits for good
		t.Fatalf("after ABORT: %v, want deadlock", stop)
	}
	if ch := m.Channel(0); ch.Commits != 0 || countOps(m, 1, OpInt) != 0 {
		t.Fatalf("after ABORT: %d commits, %d interrupts", ch.Commits, countOps(m, 1, OpInt))
	}
	if len(m.CPUs[0].tx[0]) != 0 {
		t.Fatalf("staged bytes left: % X", m.CPUs[0].tx[0])
	}
}
