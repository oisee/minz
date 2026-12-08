package meduza

import (
	"bytes"
	"testing"
)

// TestNanzLenUnderErr: md_len on a channel with ERR set reports
// MD_LEN_REJECTED ($FFFF) from the same STATUS read, not the $FF a refused
// DATA read returns (255 bytes). md_discard then clears the error,
// acknowledges EV_ERR and drops the element.
func TestNanzLenUnderErr(t *testing.T) {
	send := `import meduza.chan { * }
global a: [u8; 4] = [1, 2, 3, 4]
fun main() -> void {
    md_post(0, &a[0], 4)
    md_exit()
}
`
	recv := `import meduza.chan { * }
global lens: [u16; 3]
global res: [u8; 2]
fun main() -> void {
    while (md_status(0) & MD_ST_RX) == 0 { }
    lens[0] = md_len(0)
    md_out(MD_PORT_CMD, MD_CMD_CLOSE)
    lens[1] = md_len(0)
    res[0] = md_discard(0)
    res[1] = md_in(MD_PORT_PEND) & MD_EV_ERR
    lens[2] = md_len(0)
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1)
	syms := loadNanz(t, m, send, recv)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	r := m.CPUs[1].RAM[:]
	l := syms[1]["lens"]
	lens := []int{int(r[l]) | int(r[l+1])<<8, int(r[l+2]) | int(r[l+3])<<8, int(r[l+4]) | int(r[l+5])<<8}
	if lens[0] != 4 || lens[1] != 0xFFFF || lens[2] != 0 {
		t.Fatalf("md_len %v, want [4 65535 0]", lens)
	}
	if got := r[syms[1]["res"] : syms[1]["res"]+2]; !bytes.Equal(got, []byte{0, 0}) {
		t.Fatalf("md_discard %d, EV_ERR after it %02X (want OK and acknowledged)", got[0], got[1])
	}
}

// TestNanzStaleEvErrNoSpin: an error on another channel leaves EV_ERR
// latched (one bit per CPU). A sleeping md_send that waits for its receiver
// must not keep waking on it: one interrupt (TX_FREE after the TAKE), not
// one per HALT.
func TestNanzStaleEvErrNoSpin(t *testing.T) {
	send := `import meduza.chan { * }
global a: [u8; 2] = [7, 8]
global res: [u8; 2]
fun main() -> void {
    md_sleep_init()
    md_select(5)
    md_out(MD_PORT_CMD, MD_CMD_CLOSE)
    res[0] = md_in(MD_PORT_PEND) & MD_EV_ERR
    res[1] = md_send(0, &a[0], 2)
    md_exit()
}
`
	recv := `import meduza.chan { * }
global buf: [u8; 2]
global res: [u8; 1]
fun main() -> void {
    var i: u16 = 0
    while i < 2000 { i = i + 1 }
    res[0] = md_recv(0, &buf[0], 2)
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(5, 1, 0)
	syms := loadNanz(t, m, send, recv)
	if stop := m.Run(20_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	s := m.CPUs[0].RAM[:]
	if got := s[syms[0]["res"] : syms[0]["res"]+2]; !bytes.Equal(got, []byte{0x40, 0}) {
		t.Fatalf("EV_ERR latched %02X, md_send %d", got[0], got[1])
	}
	if n := countOps(m, 0, OpInt); n != 1 {
		t.Fatalf("%d interrupts on the sender, want 1 (a stale EV_ERR must not wake the wait)", n)
	}
	if r := m.CPUs[1].RAM[syms[1]["res"]]; r != 0 {
		t.Fatalf("md_recv %d", r)
	}
}


// TestNanzCloseAfterErr: CLOSE is refused while ERR is set, so md_close
// reports MD_REJECTED instead of leaving the receiver waiting for ever;
// after md_clear it closes and the receiver sees MD_EOF. A CLOSE from the
// wrong end is rejected and cleaned up by the call.
func TestNanzCloseAfterErr(t *testing.T) {
	send := `import meduza.chan { * }
global a: [u8; 1] = [9]
global res: [u8; 4]
fun main() -> void {
    md_select(0)
    md_out(MD_PORT_CMD, MD_CMD_TAKE)
    res[0] = md_send(0, &a[0], 1)
    res[1] = md_close(0)
    md_clear(0)
    res[2] = md_close(0)
    res[3] = md_close(1)
    md_exit()
}
`
	recv := `import meduza.chan { * }
global buf: [u8; 1]
global res: [u8; 2]
fun main() -> void {
    res[0] = md_recv(0, &buf[0], 1)
    res[1] = md_status(1) & MD_ST_ERR
    md_exit()
}
`
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(1, 1, 0)
	syms := loadNanz(t, m, send, recv)
	if stop := m.Run(5_000_000); stop != AllDone {
		t.Fatalf("stopped: %v; errors %v", stop, m.Errors)
	}
	s, r := m.CPUs[0].RAM[:], m.CPUs[1].RAM[:]
	if got := s[syms[0]["res"] : syms[0]["res"]+4]; !bytes.Equal(got, []byte{2, 2, 0, 2}) { // REJECTED x2, OK, REJECTED
		t.Fatalf("sender results % X", got)
	}
	if got := r[syms[1]["res"] : syms[1]["res"]+1]; got[0] != 1 { // EOF
		t.Fatalf("md_recv %d, want MD_EOF", got[0])
	}
	if m.CPUs[0].err[0] || m.CPUs[0].err[1] {
		t.Fatal("ERR left set on the sender")
	}
}
