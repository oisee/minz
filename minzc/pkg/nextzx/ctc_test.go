package nextzx

import "testing"

// ctcMachine is a machine at 28 MHz, where one CPU T-state is one 28 MHz
// tick, so CPU times below are CTC ticks.
func ctcMachine() *Machine {
	m := New()
	m.SetNextReg(0x07, 3)
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	return m
}

func (m *Machine) ctcAt(t int) { m.CPU.Tstates = t; m.ctcNow() }

// Timer mode, prescaler 16: the counter starts two ticks after the time
// constant (S_TRIGGER, then S_RUN with p_count = 0), decrements on every
// 16th tick and reloads at ZC/TO, whose o_zc_to (one tick later) sets the
// interrupt status of device 3.
func TestCTCTimer(t *testing.T) {
	m := ctcMachine()
	m.CPU.Tstates = 1000
	m.out(0x183B, 0x05) // timer, prescaler 16, time constant follows
	m.out(0x183B, 10)   // base = 1002: pulses at 1017, 1033, ...
	for _, c := range []struct{ t, want int }{
		{1001, 10}, {1016, 10}, {1017, 9}, {1048, 8}, {1049, 7}, {1160, 1}, {1161, 10}, {1177, 9},
	} {
		m.CPU.Tstates = c.t
		if v := m.in(0x183B); int(v) != c.want {
			t.Errorf("tick %d: count %d, want %d", c.t, v, c.want)
		}
	}
	if m.im2.status&(1<<im2CTC0) == 0 || m.ctc.ch[0].fired != 1 {
		t.Errorf("ZC/TO at 1161 not seen: status %04X fired %d", m.im2.status, m.ctc.ch[0].fired)
	}
	if m.intPending {
		t.Error("a CTC interrupt without its enable raised the pulse")
	}
	if m.ctc.ch[0].zcT != 1002+320-1 {
		t.Errorf("next ZC/TO at %d, want %d", m.ctc.ch[0].zcT, 1002+320-1)
	}
	// prescaler 256, time constant 0 = 256 steps: 65536 ticks per ZC/TO.
	m.CPU.Tstates = 2000
	m.out(0x193B, 0x27)
	m.out(0x193B, 0)
	if c := &m.ctc.ch[1]; c.zcT != 2002+65536-1 {
		t.Errorf("prescaler 256: ZC/TO at %d, want %d", c.zcT, 2002+65536-1)
	}
	m.CPU.Tstates = 2002 + 255
	if v := m.in(0x193B); v != 255 {
		t.Errorf("prescaler 256: count %d after one pulse, want 255", v)
	}
}

// A soft reset stops the channel (the count reads the time constant); a
// control word with bit 2 while running waits for a new time constant that
// takes effect at the next ZC/TO, without stopping the count.
func TestCTCResetAndReload(t *testing.T) {
	m := ctcMachine()
	m.CPU.Tstates = 100
	m.out(0x183B, 0x05)
	m.out(0x183B, 4) // base 102, ZC/TO at 102+64-1 = 165
	m.CPU.Tstates = 140
	m.out(0x183B, 0x05) // running: S_RUN_TC
	m.out(0x183B, 2)
	m.CPU.Tstates = 150
	if v := m.in(0x183B); v != 1 { // pulses at 117, 133, 149
		t.Errorf("count %d at 150, want 1 (counting goes on)", v)
	}
	m.ctcAt(165)
	if c := &m.ctc.ch[0]; c.count != 2 || c.zcT != 165+32 {
		t.Errorf("after reload: count %d next %d, want 2, %d", c.count, c.zcT, 165+32)
	}
	m.CPU.Tstates = 170
	m.out(0x183B, 0x03) // soft reset, no time constant: S_RESET
	m.ctcAt(1000)
	if c := &m.ctc.ch[0]; c.fired != 1 || c.state != ctcReset || m.in(0x183B) != 2 {
		t.Errorf("after soft reset: fired %d state %d count %d", c.fired, c.state, m.in(0x183B))
	}
	if m.ctc.next != ctcNone {
		t.Error("an event is scheduled with no channel running")
	}
	// Channels 4-7 do not exist in this core: reads 0, writes ignored.
	m.out(0x1C3B, 0x05)
	if v := m.in(0x1C3B); v != 0 {
		t.Errorf("port $1C3B reads %02X", v)
	}
}

// Counter mode on channel 1 counts channel 0's ZC/TO (rising edge: the
// tick o_zc_to rises); a timer with bit 3 on channel 2 waits for channel
// 1's ZC/TO (falling edge: one tick later) and starts on the tick after.
// Changing bit 4 counts as an edge.
func TestCTCChain(t *testing.T) {
	m := ctcMachine()
	m.CPU.Tstates = 0
	m.out(0x183B, 0x05) // ch0: timer /16
	m.out(0x183B, 1)    // ZC/TO every 16 ticks: 17, 33, 49, ...
	m.out(0x193B, 0x55) // ch1: counter, rising edge
	m.out(0x193B, 3)    // counting from 2
	m.out(0x1A3B, 0x0D) // ch2: timer /16, waits for a falling trigger edge
	m.out(0x1A3B, 2)
	m.ctcAt(48)
	if c := &m.ctc.ch[1]; c.count != 1 { // edges at 18 and 34
		t.Fatalf("ch1 count %d at 48, want 1", c.count)
	}
	if c := &m.ctc.ch[2]; c.state != ctcTrigger {
		t.Fatalf("ch2 state %d, want waiting", c.state)
	}
	// ch0 ZC/TO at 49, o_zc_to at 50 = ch1's edge: ch1 ZC/TO at 50, its
	// o_zc_to at 51, falling edge at 52: ch2 runs from 53.
	m.ctcAt(60)
	if c := &m.ctc.ch[1]; c.fired != 1 || c.count != 3 {
		t.Errorf("ch1 fired %d count %d, want 1, 3", c.fired, c.count)
	}
	if c := &m.ctc.ch[2]; c.state != ctcRun || c.base != 53 || c.zcT != 53+32-1 {
		t.Errorf("ch2 state %d base %d next %d, want run from 53, ZC/TO at %d", c.state, c.base, c.zcT, 53+32-1)
	}
	// ch3 in counter mode: a control word that flips bit 4 is an edge.
	m.CPU.Tstates = 100
	m.out(0x1B3B, 0x45)
	m.out(0x1B3B, 2)
	m.CPU.Tstates = 110
	m.out(0x1B3B, 0x51)
	m.out(0x1B3B, 0x41)
	if c := &m.ctc.ch[3]; c.fired != 1 {
		t.Errorf("ch3: two edge flips gave %d ZC/TO, want 1", c.fired)
	}
}

// ctcIntProgram: IM 2 with I = $A0, EI, HALT loop; the handler at $8300
// counts in $9002 and returns with EI : RETI. Vector table entries for the
// CTC 0 vector ($C0 = $61: $66) and for the floating bus ($FF).
func ctcIntProgram(m *Machine) {
	m.Load(0x8000, []byte{
		0xF3,       // DI
		0x3E, 0xA0, // LD A,$A0
		0xED, 0x47, // LD I,A
		0xED, 0x5E, // IM 2
		0xFB,       // loop: EI
		0x76,       // HALT
		0x18, 0xFC, // JR loop
	})
	m.Load(0x8300, []byte{0x21, 0x02, 0x90, 0x34, 0xFB, 0xED, 0x4D})
	for _, v := range []uint16{0xA066, 0xA0FF} {
		m.Poke(v, 0x00)
		m.Poke(v+1, 0x83)
	}
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
}

// CTC 0 at prescaler 256, time constant 0 interrupts every 65536 ticks at
// any CPU speed: 8192 T at 3.5 MHz. With the frame interrupt off the
// handler runs once per ZC/TO, in hardware IM2 mode (vector $66, enabled
// through $C5) and in pulse mode (enabled through the control word), and
// is entered 1 tick (rounded down to a T-state) after ZC/TO plus at most
// the HALT step and the 19 T acknowledge.
func TestCTCInterrupts(t *testing.T) {
	for _, mode := range []string{"hw-im2", "pulse"} {
		m := New()
		ctcIntProgram(m)
		m.SetNextReg(0x22, 0x04) // frame interrupt off
		ctrl := byte(0x27)
		if mode == "pulse" {
			ctrl |= 0x80
		}
		var entries []int
		m.Trace = func(pc uint16) {
			if pc == 0x8300 {
				entries = append(entries, m.CPU.Tstates)
			}
		}
		m.CPU.Tstates = 0
		m.out(0x183B, ctrl)
		m.out(0x183B, 0)      // at tick 0: base 2, ZC/TO at 2+65536k-1, o_zc_to one later
		if mode == "hw-im2" { // after the control word, which writes bit 7 too
			m.SetNextReg(0xC0, 0x61)
			m.SetNextReg(0xC5, 0x01)
		}
		if v := m.ctcIntEnRead(); v != 1 {
			t.Errorf("%s: $C5 reads %02X", mode, v)
		}
		const frames = 10
		for i := 0; i < frames; i++ {
			m.RunFrame()
		}
		total := frames * m.FrameT()
		want := (total*8 - 2) / 65536
		if n := int(m.Peek(0x9002)); n != want || len(entries) != want {
			t.Errorf("%s: %d interrupts (%d entries), want %d", mode, n, len(entries), want)
		}
		if len(entries) > 0 {
			// the first entry, in frame 0: ZC/TO o_zc_to at tick 65538 = T 8192
			if d := entries[0] - 8192; d < 19 || d > 19+4 {
				t.Errorf("%s: first handler entry at T %d, want 8192 + 19..23", mode, entries[0])
			}
		}
	}
}

// The ZC/TO is placed by the 28 MHz clock, not the CPU clock: at 14 MHz
// the same setting interrupts every 32768 CPU T-states (2 ticks per T).
func TestCTCSpeed(t *testing.T) {
	m := New()
	ctcIntProgram(m)
	m.SetNextReg(0x22, 0x04)
	m.SetNextReg(0x07, 2)
	m.frameT, m.frameSpd = m.FrameT(), m.Speed()
	var entries []int
	m.Trace = func(pc uint16) {
		if pc == 0x8300 {
			entries = append(entries, m.CPU.Tstates)
		}
	}
	m.CPU.Tstates = 0
	m.out(0x183B, 0xA7)
	m.out(0x183B, 0)
	m.RunFrame()
	m.RunFrame()
	if len(entries) < 3 {
		t.Fatalf("%d interrupts", len(entries))
	}
	for i := 1; i < len(entries); i++ {
		d := entries[i] - entries[i-1]
		if entries[i] < entries[i-1] {
			continue // the frame rebases T-states
		}
		if d < 32768-8 || d > 32768+8 {
			t.Errorf("interval %d CPU T at 14 MHz, want 32768", d)
		}
	}
}
