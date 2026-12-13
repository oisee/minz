package nextzx

import (
	"strings"
	"testing"
)

// im2Program: vector table at I = $A0 with $C0 = $61 (vector bits 7-5 =
// 011): the line interrupt (device 0) reads $A060 -> $8100, the ULA (device
// 11, vector $76) $A076 -> $8200, and the pulse-mode floating bus ($FF)
// $A0FF -> $8200. Each handler counts in $9000 (line) / $9001 (ULA), then
// EI : RETI. delay inserts a DJNZ loop of about delay*3.3 KT before EI.
func im2Program(m *Machine, delay byte) {
	m.Load(0x8000, []byte{
		0xF3,       // DI
		0x3E, 0xA0, // LD A,$A0
		0xED, 0x47, // LD I,A
		0xED, 0x5E, // IM 2
		0x0E, delay, // LD C,delay
		0x0C,       // INC C
		0x0D,       // loop: DEC C
		0x28, 0x06, //       JR Z,go
		0x06, 0x00, //       LD B,0
		0x10, 0xFE, //       DJNZ $
		0x18, 0xF7, //       JR loop
		0xFB,       // go: EI
		0x18, 0xFE, // JR $
	})
	m.Load(0x8100, []byte{0x21, 0x00, 0x90, 0x34, 0xFB, 0xED, 0x4D}) // LD HL,$9000; INC (HL); EI; RETI
	m.Load(0x8200, []byte{0x21, 0x01, 0x90, 0x34, 0xFB, 0xED, 0x4D}) // LD HL,$9001; ...
	for _, v := range []uint16{0xA060, 0xA076, 0xA0FF} {
		dst := uint16(0x8200)
		if v == 0xA060 {
			dst = 0x8100
		}
		m.Poke(v, byte(dst))
		m.Poke(v+1, byte(dst>>8))
	}
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
}

// In hardware IM2 mode the frame and line interrupts arrive with their own
// vectors: $C0 bits 7-5 : device : 0 (nextreg.txt $C0), line = 0, ULA = 11.
func TestHWIM2Vectors(t *testing.T) {
	m := New()
	im2Program(m, 0)
	m.SetNextReg(0xC0, 0x61)
	m.SetNextReg(0x22, 0x02) // line interrupt on, ULA interrupt on
	m.SetNextReg(0x23, 100)
	var order []uint16
	m.Trace = func(pc uint16) {
		if pc == 0x8100 || pc == 0x8200 {
			order = append(order, pc)
		}
	}
	for i := 0; i < 3; i++ {
		m.RunFrame()
	}
	if line, ula := m.Peek(0x9000), m.Peek(0x9001); line != 3 || ula != 3 {
		t.Fatalf("3 frames: %d line and %d ULA interrupts, want 3 and 3 (order %X)", line, ula, order)
	}
	for i, pc := range order {
		if want := []uint16{0x8200, 0x8100}[i&1]; pc != want {
			t.Fatalf("handler order %X: want ULA, line alternating", order)
		}
	}
	if v, _ := m.im2Read(0xC0); v != 0x61|2<<1 {
		t.Fatalf("$C0 reads %02X, want %02X (IM 2 in bits 2-1)", v, 0x61|2<<1)
	}
}

// A hardware IM2 request is a level held until acknowledged: a frame
// interrupt raised while interrupts are disabled is taken at EI, long after
// the 36-cycle pulse that pulse mode would have missed.
func TestHWIM2RequestWaitsForEI(t *testing.T) {
	for _, hw := range []bool{false, true} {
		m := New()
		im2Program(m, 2) // EI about 6.7 KT into the frame
		if hw {
			m.SetNextReg(0xC0, 0x61)
		}
		m.RunFrame()
		want := byte(0)
		if hw {
			want = 1
		}
		if got := m.Peek(0x9001); got != want {
			t.Errorf("hw IM2 %v: %d frame interrupts in the first frame, want %d", hw, got, want)
		}
	}
}

// The daisy chain: a higher-priority device interrupts a lower one's
// handler; a lower-priority request waits until the RETI of the handler
// above it. Priority: line (0) > CTC 0 (3) > ULA (11).
func TestHWIM2DaisyChain(t *testing.T) {
	m := New()
	idle(m)
	c := m.CPU
	m.SetNextReg(0xC0, 0x01)
	c.IM, c.I = 2, 0xA0
	c.SetSP(0xBFF0)
	ei := func() { c.IFF1, c.IFF2 = 1, 1 }
	taken := func() int {
		if !m.takeInterrupt() {
			return -1
		}
		return m.im2.lastAck
	}
	reti := func() { // execute an ED 4D
		m.Load(0x8800, []byte{0xED, 0x4D})
		c.SetPC(0x8800)
		m.step()
	}
	ei()
	m.intSource(im2ULA, 0)
	if d := taken(); d != im2ULA {
		t.Fatalf("ULA request: acknowledged %d", d)
	}
	ei() // the ULA handler re-enables interrupts
	m.SetNextReg(0x20, 0x80)
	if d := taken(); d != im2Line {
		t.Fatalf("line request inside the ULA handler: acknowledged %d, want nesting", d)
	}
	ei()
	m.SetNextReg(0x20, 0x01) // CTC 0, below the line
	if d := taken(); d != -1 {
		t.Fatalf("CTC 0 acknowledged %d while the line handler runs", d)
	}
	reti() // the line handler returns
	ei()
	if d := taken(); d != im2CTC0 {
		t.Fatalf("after the line RETI: acknowledged %d, want CTC 0 (above the ULA in service)", d)
	}
	if lo := m.read(0xA000 | 3<<1); c.PC() != uint16(m.read(0xA007))<<8|uint16(lo) {
		t.Fatalf("CTC 0 vector: PC %04X", c.PC())
	}
	ei()
	m.intSource(im2ULA, 0) // ULA busy (in service): not queued again
	reti()                 // CTC 0
	reti()                 // ULA
	ei()
	if d := taken(); d != -1 {
		t.Fatalf("a ULA event during its own service was queued: acknowledged %d", d)
	}
	for d, s := range m.im2.dev {
		if s != im2Idle {
			t.Fatalf("device %d left in state %d", d, s)
		}
	}
}

// Status registers $C8-$CA and $20: set by every event, cleared by writing
// 1; in hw IM2 mode a pending request keeps the bit set until serviced.
func TestInterruptStatus(t *testing.T) {
	m := New()
	idle(m)
	read := func(r byte) byte {
		m.out(0x243B, r)
		return m.in(0x253B)
	}
	m.RunFrame() // pulse mode: the frame interrupt sets the ULA status
	if v := read(0xC8); v != 0x01 {
		t.Fatalf("$C8 after a frame: %02X, want 01", v)
	}
	if v := read(0x20); v != 0x40 {
		t.Fatalf("$20 after a frame: %02X, want 40", v)
	}
	m.SetNextReg(0xC8, 0x01)
	if v := read(0xC8); v != 0 {
		t.Fatalf("$C8 after clearing: %02X", v)
	}
	m.SetNextReg(0x20, 0x82) // line + CTC 1
	if v1, v2 := read(0xC8), read(0xC9); v1 != 0x02 || v2 != 0x02 {
		t.Fatalf("after $20 = $82: $C8 %02X $C9 %02X, want 02 02", v1, v2)
	}
	m.SetNextReg(0xC8, 0x02)
	m.SetNextReg(0xC9, 0xFF)
	// hw IM2, interrupts disabled: the request stays pending, the status
	// bit reads 1 even after a clear.
	m.SetNextReg(0xC0, 0x01)
	m.CPU.IM = 2
	m.intSource(im2ULA, 0)
	m.SetNextReg(0xC8, 0x01)
	if v := read(0xC8); v != 0x01 {
		t.Fatalf("pending ULA request: $C8 %02X after a clear, want 01", v)
	}
	m.SetNextReg(0xC0, 0x00) // leaving hw IM2 mode drops the request
	if v := read(0xC8); v != 0 {
		t.Fatalf("after leaving hw IM2 mode: $C8 %02X", v)
	}
	if v := read(0xCA); v != 0 {
		t.Fatalf("$CA %02X: UARTs are not modelled", v)
	}
}

// The ULA is the exception device: in hw IM2 mode with the Z80 in IM 1 the
// frame interrupt is still the ordinary pulse to $0038; the line interrupt
// is held and never taken (o_int_n needs IM 2).
func TestHWIM2ULAExceptionIM1(t *testing.T) {
	m := New()
	m.SetNextReg(0x50, 20)                                     // RAM in slot 0 for the IM 1 handler
	m.Load(0x0038, []byte{0x21, 0x00, 0x90, 0x34, 0xFB, 0xC9}) // LD HL,$9000; INC (HL); EI; RET
	m.Load(0x8000, []byte{0xED, 0x56, 0xFB, 0x18, 0xFE})       // IM 1; EI; JR $
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.SetNextReg(0xC0, 0x01)
	m.SetNextReg(0x22, 0x02)
	m.SetNextReg(0x23, 50)
	for i := 0; i < 4; i++ {
		m.RunFrame()
	}
	if n := m.Peek(0x9000); n < 3 || n > 4 {
		t.Fatalf("IM 1 in hw IM2 mode: %d interrupts in 4 frames, want the frame interrupt only", n)
	}
	if m.im2.dev[im2Line] != im2Request {
		t.Fatalf("line device state %d, want a held request", m.im2.dev[im2Line])
	}
}

// Line interrupt status read through $22 bit 7 tracks the pulse.
func TestReg22PulseBit(t *testing.T) {
	m := New()
	idle(m)
	m.raiseInt(m.CPU.Tstates / m.frameSpd)
	if v, _ := m.im2Read(0x22); v&0x80 == 0 {
		t.Fatalf("$22 during the pulse: %02X", v)
	}
	m.CPU.Tstates += 100
	if v, _ := m.im2Read(0x22); v&0x80 != 0 {
		t.Fatalf("$22 after the pulse: %02X", v)
	}
}

// TrackUnmodelled counts NextRegs and ports the model ignores and reports
// the feature use; modelled accesses are not listed.
func TestTrackUnmodelled(t *testing.T) {
	m := New()
	m.TrackUnmodelled(true)
	m.SetNextReg(0x05, 0x10) // peripheral 1: not modelled
	m.SetNextReg(0x14, 0x00) // global transparency: modelled
	m.SetNextReg(0xC5, 0x01) // CTC 0 interrupt enable: modelled
	m.SetNextReg(0xC6, 0x01) // UART interrupt enable: modelled (uart.go)
	m.SetNextReg(0xC0, 0x01)
	m.out(0x183B, 0x85) // CTC channel 0: modelled
	m.out(0x143B, 0x01) // UART 0 prescaler: modelled, reported as a UART line
	m.out(0x00FE, 0x10) // beeper: modelled
	m.in(0xFADF)        // Kempston mouse buttons: modelled
	m.in(0x001F)        // Kempston joystick: not modelled
	var b strings.Builder
	m.WriteUnmodelled(&b)
	out := b.String()
	for _, want := range []string{
		"hw-im2 true", "beeper edges 1", "uart 0: 217054 baud (prescaler 129)", "ctc: ZC/TO counts 0 0 0 0, control words 80 00 00 00",
		"nextreg $05: 1 writes", "port $001F: 0 writes, 1 reads",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	for _, bad := range []string{"nextreg $14", "port $00FE", "port $183B", "nextreg $C5", "CTC $C5", "port $FADF", "port $143B", "nextreg $C6"} {
		if strings.Contains(out, bad) {
			t.Errorf("modelled access %q listed:\n%s", bad, out)
		}
	}
}

// The profiler counts a hardware IM2 acknowledge as handler time and the
// ULA's vector as the frame interrupt (int_late). The program: IM 2 with
// I = $A0, EI, HALT, JR back; the ULA handler ($8200 via $A076) is
// LD HL,$9001; INC (HL); EI; RETI = 10 + 11 + 4 + 14 T.
func TestProfileHWIM2(t *testing.T) {
	m := New()
	im2Program(m, 0)
	m.Load(0x8013, []byte{0xFB, 0x76, 0x18, 0xFD}) // go: EI; HALT; JR $-1
	m.SetNextReg(0xC0, 0x61)
	m.SetProfiler(&Profiler{})
	// Frame 0 starts in IM 0, so the ULA (the core's exception device) also
	// pulses; the pulse ends before IM 2 and EI and counts as lost, while
	// the held hardware request is taken after EI.
	for i := 0; i < 3; i++ {
		m.RunFrame()
		p := m.prof.Last
		if p.TISR != 19+10+11+4+14 || p.IntLate < 0 || p.IntLost != map[bool]int{true: 1}[i == 0] {
			t.Fatalf("frame %d: %+v, want t_isr %d with int_late set", i, p, 19+10+11+4+14)
		}
	}
	if n := m.Peek(0x9001); n != 3 {
		t.Fatalf("%d frame interrupts, want 3", n)
	}
}
