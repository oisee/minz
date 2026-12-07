package meduza

import (
	"bytes"
	"strings"
	"testing"
)

// put places an element in channel ch's slot as if its sender had
// committed it at T 0 (white box: the sender is not the subject here).
func put(ch *Channel, data []byte) {
	ch.slot, ch.rd, ch.commitT = data, 0, 0
	ch.Commits++
}

// runRecv runs one receiver program on CPU 1 of a 2-CPU machine with
// channel 0 from CPU 0 and returns the machine; results are stored by the
// program from $9000.
func runRecv(t *testing.T, src string, setup func(m *Machine)) *Machine {
	t.Helper()
	m := New(2)
	m.Connect(0, 0, 1)
	m.Connect(1, 0, 1)
	setup(m)
	load(t, m, exit, src)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v %v", stop, m.Errors)
	}
	return m
}

const cmdLen = "  ld a,7\n  out (MD_CMD),a\n"

func TestLen(t *testing.T) {
	m := runRecv(t, "  xor a\n  out (MD_SEL),a\n"+
		cmdLen+"  in a,(MD_DATA)\n  ld ($9000),a\n"+ // 5
		"  in a,(MD_DATA)\n  in a,(MD_DATA)\n"+
		cmdLen+"  in a,(MD_DATA)\n  ld ($9001),a\n"+ // 3
		"  in a,(MD_STAT)\n  ld ($9002),a\n"+ // RX | MORE | UNREAD
		"  ld hl,$9010\n  ld bc,3*256+MD_DATA\n  inir\n"+
		cmdLen+"  in a,(MD_DATA)\n  ld ($9003),a\n"+ // 0, exhausted
		"  in a,(MD_STAT)\n  ld ($9004),a\n"+ // RX only
		"  ld a,CMD_TAKE\n  out (MD_CMD),a\n"+exit,
		func(m *Machine) { put(m.Channel(0), []byte{1, 2, 3, 4, 5}) })
	r := m.CPUs[1].RAM[:]
	want := []byte{5, 3, StRxReady | StMore | StUnread, 0, StRxReady}
	if got := r[0x9000:0x9005]; !bytes.Equal(got, want) || len(m.Errors) != 0 {
		t.Fatalf("got % X, want % X; errors %v", got, want, m.Errors)
	}
	if got := r[0x9010:0x9013]; !bytes.Equal(got, []byte{3, 4, 5}) {
		t.Fatalf("payload after LEN % X: a LEN read consumed a byte", got)
	}
}

// TestLen256: a 256-byte element reads LEN 0 with UNREAD set, which is how
// it differs from an exhausted element (LEN 0 without UNREAD).
func TestLen256(t *testing.T) {
	m := runRecv(t, "  xor a\n  out (MD_SEL),a\n"+cmdLen+"  in a,(MD_DATA)\n  ld ($9000),a\n  in a,(MD_STAT)\n  ld ($9001),a\n"+exit,
		func(m *Machine) { put(m.Channel(0), make([]byte, 256)) })
	if r := m.CPUs[1].RAM[:]; r[0x9000] != 0 || r[0x9001] != StRxReady|StUnread {
		t.Fatalf("LEN %d, STATUS %02X", r[0x9000], r[0x9001])
	}
}

// TestLenSurvivesSelect: LEN is armed per (CPU, channel), so a handler
// that selects another channel and back does not steal or cancel it.
func TestLenSurvivesSelect(t *testing.T) {
	m := runRecv(t, "  xor a\n  out (MD_SEL),a\n"+cmdLen+
		"  ld a,1\n  out (MD_SEL),a\n  in a,(MD_DATA)\n  ld ($9001),a\n"+ // other channel: payload
		"  xor a\n  out (MD_SEL),a\n  in a,(MD_DATA)\n  ld ($9000),a\n"+exit, // back: the length
		func(m *Machine) {
			put(m.Channel(0), []byte{9, 9, 9})
			put(m.Channel(1), []byte{0x77, 0x78})
		})
	if r := m.CPUs[1].RAM[:]; r[0x9000] != 3 || r[0x9001] != 0x77 {
		t.Fatalf("length %d, other channel byte %02X", r[0x9000], r[0x9001])
	}
}

// TestLenKeepsErr: a LEN after an over-read does not clear the error.
func TestLenKeepsErr(t *testing.T) {
	m := runRecv(t, "  xor a\n  out (MD_SEL),a\n  in a,(MD_DATA)\n  in a,(MD_DATA)\n"+ // past the 1-byte element
		cmdLen+"  in a,(MD_DATA)\n  in a,(MD_STAT)\n  ld ($9000),a\n"+exit,
		func(m *Machine) { put(m.Channel(0), []byte{1}) })
	if s := m.CPUs[1].RAM[0x9000]; s&StErr == 0 {
		t.Fatalf("STATUS %02X: LEN erased the over-read error", s)
	}
}

// TestLenRejected: LEN with no element is an error that leaves no armed
// query. ERR is sticky: the read that follows is refused ($FF, nothing
// consumed); after ABORT the first DATA read is payload, not a length.
func TestLenRejected(t *testing.T) {
	m := New(2)
	m.Connect(0, 0, 1)
	load(t, m, "  ld b,100\nd:\n  djnz d\n  xor a\n  out (MD_SEL),a\n  ld a,$42\n  out (MD_DATA),a\n  ld a,CMD_COMMIT\n  out (MD_CMD),a\n"+exit,
		"  xor a\n  out (MD_SEL),a\n"+cmdLen+
			"w:\n  in a,(MD_STAT)\n  and ST_RX\n  jr z,w\n  in a,(MD_DATA)\n  ld ($9000),a\n"+
			"  ld a,CMD_ABORT\n  out (MD_CMD),a\n  in a,(MD_DATA)\n  ld ($9001),a\n  ld a,CMD_TAKE\n  out (MD_CMD),a\n"+exit)
	if stop := m.Run(100_000); stop != AllDone {
		t.Fatalf("stopped: %v", stop)
	}
	r := m.CPUs[1].RAM[:]
	if len(m.Errors) != 1 || !strings.Contains(m.Errors[0], "LEN on channel 0") || r[0x9000] != 0xFF || r[0x9001] != 0x42 || m.Refused != 1 {
		t.Fatalf("bytes %02X %02X; %d refused; errors %v", r[0x9000], r[0x9001], m.Refused, m.Errors)
	}
}

// TestLenNoAutoTake: on an AutoTake channel LEN does not release the element.
func TestLenNoAutoTake(t *testing.T) {
	m := runRecv(t, "  xor a\n  out (MD_SEL),a\n"+cmdLen+"  in a,(MD_DATA)\n  in a,(MD_STAT)\n  ld ($9000),a\n  in a,(MD_DATA)\n  ld ($9001),a\n"+exit,
		func(m *Machine) {
			m.Channel(0).AutoTake = true
			put(m.Channel(0), []byte{0x31})
		})
	r := m.CPUs[1].RAM[:]
	if r[0x9000] != StRxReady|StUnread || r[0x9001] != 0x31 || m.Channel(0).Taken != 1 {
		t.Fatalf("STATUS %02X, byte %02X, taken %d", r[0x9000], r[0x9001], m.Channel(0).Taken)
	}
}
