package meduza

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

// TestStartWithdrawsArrival: CPU 0 arrives at barrier 0 and is restarted by
// the host; its new program arrives again, late. The second arrival is not
// an error, and the generation completes only after it, not when CPU 1
// arrives in between.
func TestStartWithdrawsArrival(t *testing.T) {
	m := New(2)
	m.Barrier(0, 0, 1)
	m.TraceInstr = true
	arrive := "  ld a,SEL_BAR0\n  out (MD_SEL),a\n  ld a,CMD_ARRIVE\n  out (MD_CMD),a\n"
	load(t, m, arrive+"spin:\n  jr spin\n", "  ld b,200\nd:\n  djnz d\n"+arrive+"w:\n  in a,(MD_STAT)\n  and ST_BARWAIT\n  jr nz,w\n"+exit)
	m.Run(200) // CPU 0 has arrived and spins
	if m.bar[0].arrived&1 == 0 {
		t.Fatalf("CPU 0 did not arrive before the restart")
	}
	m.CPUs[0].Load(0x9000, assembleAt(t, 0x9000, "  ld b,0\nd:\n  djnz d\n"+arrive+"w:\n  in a,(MD_STAT)\n  and ST_BARWAIT\n  jr nz,w\n"+exit))
	m.Start(0, 0x9000)
	if stop := m.Run(1 << 20); stop != AllDone || len(m.Errors) != 0 {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	var rearrive int64 = -1
	n := 0
	for _, e := range m.Trace {
		if e.CPU == 0 && e.Op == OpOut && e.Port == PortCmd && e.Val == CmdArrive {
			if n++; n == 2 {
				rearrive = e.T
			}
		}
	}
	if b := m.bar[0]; b.Completed != 1 || int64(b.genT) < rearrive {
		t.Fatalf("%d generations, completed at %d, CPU 0 arrived again at %d", b.Completed, b.genT, rearrive)
	}
}

// TestStartRewindsPartialRead: CPU 1 reads 2 of 4 bytes and is restarted;
// its new program reads the element from the first byte.
func TestStartRewindsPartialRead(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1).Width = 4
	send := "  xor a\n  out (MD_SEL),a\n  ld hl,msg\n  ld bc,4*256+MD_DATA\n  otir\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n" + exit + "msg:\n  db $11,$22,$33,$44\n"
	recv1 := "  xor a\n  out (MD_SEL),a\nw:\n  in a,(MD_STAT)\n  and ST_RX\n  jr z,w\n  in a,(MD_DATA)\n  in a,(MD_DATA)\nspin:\n  jr spin\n"
	load(t, m, send, recv1)
	m.Run(2000)
	if ch := m.Channel(0); ch.rd != 2 {
		t.Fatalf("partial read: %d bytes read before the restart", ch.rd)
	}
	recv2 := "  xor a\n  out (MD_SEL),a\n  ld hl,$9100\n  ld bc,4*256+MD_DATA\n  inir\n  ld a,CMD_TAKE\n  out (MD_CMD),a\n" + exit
	m.CPUs[1].Load(0x9000, assembleAt(t, 0x9000, recv2))
	m.Start(1, 0x9000)
	if stop := m.Run(1 << 20); stop != AllDone || len(m.Errors) != 0 {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	if got := m.CPUs[1].RAM[0x9100:0x9104]; !bytes.Equal(got, []byte{0x11, 0x22, 0x33, 0x44}) {
		t.Fatalf("after the restart read % X", got)
	}
}

// assembleAt assembles src at org (assemble uses $8000).
func assembleAt(t *testing.T, org int, src string) []byte {
	t.Helper()
	a := z80asm.NewAssembler()
	res, err := a.AssembleString(header + fmt.Sprintf("  ORG $%04X\n", org) + src)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		t.Fatalf("assemble: %v\n%s", err, src)
	}
	return res.Binary
}
