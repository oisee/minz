package nextzx

import (
	"fmt"
	"testing"
)

// zxnDMA tests. Expected T-states come from the dma.vhd state machine as
// described in dma.go: a byte is a read cycle plus a write cycle (3 + 3
// clocks with the reset timing); the bus is granted at the end of the
// enabling instruction, WAITING_ACK adds 1 clock before the first READ_1,
// and FINISH_DMA, IDLE and the CPU's registered BUSRQ add 4 after the last
// write. A continuous transfer of N bytes therefore costs 6N + 5 CPU clocks.

// dmaCopyProg is a WR0-WR6 sequence: reset, A -> B with port A, length,
// port A/B modes (WR1/WR2 bytes given), continuous, port B, load, then last.
func dmaCopyProg(a, b, n uint16, wr1, wr2 []byte, last byte) []byte {
	p := []byte{0xC3, 0x7D, byte(a), byte(a >> 8), byte(n), byte(n >> 8)}
	p = append(p, wr1...)
	p = append(p, wr2...)
	return append(p, 0xAD, byte(b), byte(b>>8), 0xCF, last)
}

// dmaRunCost runs "DI; LD HL,prog; LD BC,len<<8|port; OTIR; HALT" at the
// given speed and returns the T-states from the start to the HALT.
func dmaRunCost(t *testing.T, m *Machine, port byte, prog []byte, speed byte) int {
	t.Helper()
	m.SetNextReg(0x07, speed)
	code := assembleNext(t, fmt.Sprintf(" DI\n LD HL,prog\n LD BC,%d\n OTIR\n HALT\nprog:\n%s",
		len(prog)<<8|int(port), db(prog)))
	m.Load(0x8000, code)
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	n, ok := m.RunUntilHalt(4)
	if !ok {
		t.Fatalf("no HALT; PC=%04X", m.CPU.PC())
	}
	return n
}

// dmaCost is the CPU time a DMA program's ENABLE costs: the program run with
// ENABLE ($87) minus the same program ending in DISABLE ($83).
func dmaCost(t *testing.T, setup func(m *Machine), port byte, prog []byte, speed byte) (int, *Machine) {
	t.Helper()
	ctl := New()
	setup(ctl)
	p := append([]byte(nil), prog...)
	p[len(p)-1] = 0x83
	base := dmaRunCost(t, ctl, port, p, speed)
	m := New()
	setup(m)
	return dmaRunCost(t, m, port, prog, speed) - base, m
}

func srcByte(i int) byte { return byte(i*7 + i>>8) }

func screenSrc(m *Machine) {
	for i := 0; i < 6912; i++ {
		m.Page(0)[i] = srcByte(i) // $C000 in slot 6
	}
}

func TestDMAScreenCopy(t *testing.T) {
	inc := []byte{0x14}  // WR1: A memory, increment
	incB := []byte{0x10} // WR2: B memory, increment
	for _, c := range []struct {
		speed      byte
		wr1, wr2   []byte
		want, perB int
	}{
		{0, inc, incB, 6*6912 + 5, 6},
		{3, inc, incB, 6*6912 + 5, 6}, // a 3-clock read has passed the 28 MHz wait by READ_4
		// 2-clock cycles (WR1/WR2 with a timing byte $02): 4 per byte, and at
		// 28 MHz the read wait holds READ_4 one clock: 5
		{0, []byte{0x54, 0x02}, []byte{0x50, 0x02}, 4*6912 + 5, 4},
		{3, []byte{0x54, 0x02}, []byte{0x50, 0x02}, 5*6912 + 5, 5},
	} {
		prog := dmaCopyProg(0xC000, 0x4000, 6912, c.wr1, c.wr2, 0x87)
		cost, m := dmaCost(t, screenSrc, 0x6B, prog, c.speed)
		if cost != c.want {
			t.Errorf("speed %d, %d clocks/byte: cost %d, want %d", c.speed, c.perB, cost, c.want)
		}
		for i := 0; i < 6912; i++ {
			if m.Page(10)[i] != srcByte(i) {
				t.Fatalf("speed %d: screen byte %d = %02X", c.speed, i, m.Page(10)[i])
			}
		}
	}
}

// The full-screen copy against LDIR and unrolled LDI in the same emulator.
func TestDMAVersusLDIR(t *testing.T) {
	ldir := func(speed byte, unrolled bool) int {
		body := []byte{0xED, 0xB0} // LDIR
		if unrolled {
			body = nil
			for i := 0; i < 6912; i++ {
				body = append(body, 0xED, 0xA0) // LDI
			}
		}
		run := func(body []byte) (int, *Machine) {
			m := New()
			screenSrc(m)
			m.SetNextReg(0x07, speed)
			code := []byte{0xF3, 0x21, 0x00, 0xC0, 0x11, 0x00, 0x40, 0x01, 0x00, 0x1B} // DI; LD HL,$C000; LD DE,$4000; LD BC,6912
			m.Load(0x8000, append(append(code, body...), 0x76))
			m.CPU.SetPC(0x8000)
			n, ok := m.RunUntilHalt(10)
			if !ok {
				t.Fatal("no HALT")
			}
			return n, m
		}
		base, _ := run(nil)
		n, m := run(body)
		if m.Page(10)[6911] != srcByte(6911) {
			t.Fatal("copy incomplete")
		}
		return n - base
	}
	dma := func(speed byte) int {
		n, _ := dmaCost(t, screenSrc, 0x6B, dmaCopyProg(0xC000, 0x4000, 6912, []byte{0x14}, []byte{0x10}, 0x87), speed)
		return n
	}
	l0, i0, l3, i3 := ldir(0, false), ldir(0, true), ldir(3, false), ldir(3, true)
	d0, d3 := dma(0), dma(3)
	if l0 != 21*6911+16 || i0 != 16*6912 {
		t.Errorf("LDIR %d, LDI x6912 %d at 3.5 MHz", l0, i0)
	}
	us := func(n int, speed byte) float64 { return float64(n) / (3.5 * float64(int(1)<<speed)) }
	t.Logf("6912 bytes, CPU clocks (us): 3.5 MHz DMA %d (%.0f), LDIR %d (%.0f), LDI x6912 %d (%.0f); 28 MHz DMA %d (%.0f), LDIR %d (%.0f), LDI x6912 %d (%.0f)",
		d0, us(d0, 0), l0, us(l0, 0), i0, us(i0, 0), d3, us(d3, 3), l3, us(l3, 3), i3, us(i3, 3))
}

func TestDMAFixedFill(t *testing.T) {
	setup := func(m *Machine) { m.Page(0)[0] = 0xAA }
	prog := dmaCopyProg(0xC000, 0x4000, 6144, []byte{0x24}, []byte{0x10}, 0x87) // A fixed
	cost, m := dmaCost(t, setup, 0x6B, prog, 0)
	for i := 0; i < 6144; i++ {
		if m.Page(10)[i] != 0xAA {
			t.Fatalf("byte %d = %02X", i, m.Page(10)[i])
		}
	}
	if m.Page(10)[6144] != 0 || cost != 6*6144+5 {
		t.Fatalf("overrun %02X or cost %d", m.Page(10)[6144], cost)
	}
}

// readDMA programs the read mask and reads status, counter and both ports.
func readDMA(m *Machine, port uint16) (st byte, cnt, a, b uint16) {
	m.out(port, 0xBB)
	m.out(port, 0x7F)
	r := func() uint16 { return uint16(m.in(port)) }
	st = byte(r())
	cnt = r() | r()<<8
	a = r() | r()<<8
	b = r() | r()<<8
	return
}

func TestDMADecrementAndReadBack(t *testing.T) {
	setup := func(m *Machine) {
		for i := 0; i < 256; i++ {
			m.Page(0)[i] = byte(255 - i)
		}
	}
	prog := dmaCopyProg(0xC0FF, 0x40FF, 256, []byte{0x04}, []byte{0x00}, 0x87) // both decrement
	_, m := dmaCost(t, setup, 0x6B, prog, 0)
	for i := 0; i < 256; i++ {
		if m.Page(10)[i] != byte(255-i) {
			t.Fatalf("byte %d = %02X", i, m.Page(10)[i])
		}
	}
	st, cnt, a, b := readDMA(m, 0x6B)
	if st != 0x1A || cnt != 256 || a != 0xBFFF || b != 0x3FFF {
		t.Fatalf("read back status %02X counter %d A %04X B %04X", st, cnt, a, b)
	}
	// wrapping: the next read is the status again
	if m.in(0x6B) != 0x1A {
		t.Fatal("read sequence does not wrap")
	}
}

// $0B (Zilog mode) loads the counter with -1 and moves length+1 bytes; $6B
// moves length bytes.
func TestDMAZilogLength(t *testing.T) {
	for _, c := range []struct {
		port byte
		n    int
	}{{0x6B, 10}, {0x0B, 11}} {
		setup := func(m *Machine) {
			for i := 0; i < 16; i++ {
				m.Page(0)[i] = byte(0x40 + i)
			}
		}
		cost, m := dmaCost(t, setup, c.port, dmaCopyProg(0xC000, 0x4000, 10, []byte{0x14}, []byte{0x10}, 0x87), 0)
		got := 0
		for got < 16 && m.Page(10)[got] == byte(0x40+got) {
			got++
		}
		if got != c.n || cost != 6*c.n+5 {
			t.Errorf("port $%02X: %d bytes, cost %d; want %d bytes", c.port, got, cost, c.n)
		}
		if _, cnt, _, _ := readDMA(m, uint16(c.port)); cnt != 10 {
			t.Errorf("port $%02X: counter %d after the block", c.port, cnt)
		}
	}
}

// Source and destination cross MMU slot boundaries; a ROM slot ignores the
// writes and the port $123B Layer 2 write mapping catches them as the CPU's do.
func TestDMAAcrossSlotsAndMapping(t *testing.T) {
	setup := func(m *Machine) {
		m.SetNextReg(0x56, 40)
		m.SetNextReg(0x57, 41)
		for i := 0; i < 256; i++ {
			m.Page(40)[0x1F00+i] = byte(i)
			m.Page(41)[i] = byte(i ^ 0x5A)
		}
	}
	_, m := dmaCost(t, setup, 0x6B, dmaCopyProg(0xDF00, 0x5F00, 512, []byte{0x14}, []byte{0x10}, 0x87), 0)
	for i := 0; i < 256; i++ {
		if m.Page(10)[0x1F00+i] != byte(i) || m.Page(11)[i] != byte(i^0x5A) {
			t.Fatalf("byte %d: %02X %02X", i, m.Page(10)[0x1F00+i], m.Page(11)[i])
		}
	}

	// to $0000: ROM, then Layer 2 write-mapped (bank $12 = 8: page 16)
	for _, l2 := range []bool{false, true} {
		m := New()
		m.LoadROM(make([]byte, 0x4000))
		m.Page(0)[0] = 0x77
		if l2 {
			m.out(0x123B, 0x01)
		}
		for _, b := range dmaCopyProg(0xC000, 0x0000, 1, []byte{0x14}, []byte{0x10}, 0x87) {
			m.out(0x6B, b)
		}
		m.step()
		if m.rom[0] != 0 {
			t.Fatal("DMA wrote to ROM")
		}
		if got := m.Page(16)[0]; (got == 0x77) != l2 {
			t.Fatalf("Layer 2 mapping %v: page 16 byte %02X", l2, got)
		}
	}
}

// Memory to I/O (border via $FE, port B fixed) and I/O to memory ($243B
// reads the NextReg select).
func TestDMAIO(t *testing.T) {
	m := New()
	m.Load(0xC000, []byte{1, 2, 5})
	for _, b := range dmaCopyProg(0xC000, 0x00FE, 3, []byte{0x14}, []byte{0x28}, 0x87) { // B: I/O, fixed
		m.out(0x6B, b)
	}
	for m.dma.active {
		m.step()
	}
	if m.border != 5 {
		t.Fatalf("border %d", m.border)
	}
	m.out(0x243B, 0x42)
	// B -> A: WR0 with bit 2 clear; A = $C100 memory increment, B = $243B I/O fixed
	for _, b := range []byte{0xC3, 0x79, 0x00, 0xC1, 4, 0, 0x14, 0x28, 0xAD, 0x3B, 0x24, 0xCF, 0x87} {
		m.out(0x6B, b)
	}
	for m.dma.active {
		m.step()
	}
	if got := m.Page(0)[0x100:0x105]; got[0] != 0x42 || got[3] != 0x42 || got[4] != 0 {
		t.Fatalf("I/O to memory: % X", got)
	}
}

// Prescaler: continuous mode keeps the CPU out for 4kP+3 clocks per byte;
// burst mode gives the waiting time to the CPU.
func TestDMAPrescaler(t *testing.T) {
	const n, p = 10, 10
	wr2 := []byte{0x50, 0x21, p} // B memory increment, 3-clock timing, prescaler
	cost, _ := dmaCost(t, screenSrc, 0x6B, dmaCopyProg(0xC000, 0x4000, n, []byte{0x14}, wr2, 0x87), 0)
	// 1 + (n-1)*(4P+3) + (4P+1 + 1 FINISH + 4)
	if want := 1 + (n-1)*(4*p+3) + 4*p + 6; cost != want {
		t.Errorf("continuous with prescaler: %d, want %d", cost, want)
	}
	cost, _ = dmaCost(t, screenSrc, 0x6B, dmaCopyProg(0xC000, 0x4000, n, []byte{0x14}, wr2, 0x87), 3)
	if want := 1 + (n-1)*(32*p+3) + 32*p + 6; cost != want {
		t.Errorf("continuous with prescaler at 28 MHz: %d, want %d", cost, want)
	}

	// burst: the CPU runs "JR $" while the DMA waits
	m := New()
	screenSrc(m)
	prog := dmaCopyProg(0xC000, 0x4000, n, []byte{0x14}, wr2, 0x87)
	prog[len(prog)-5] = 0xCD // WR4: burst, port B follows
	for _, b := range prog[:len(prog)-1] {
		m.out(0x6B, b)
	}
	m.Load(0x8000, []byte{0xF3, 0x3E, 0x87, 0xD3, 0x6B, 0x18, 0xFE}) // DI; LD A,$87; OUT ($6B),A; JR $
	m.CPU.SetPC(0x8000)
	var grants []int
	var cpuT int
	stRead := false
	for len(grants) < n || m.dma.active {
		t0 := m.CPU.Tstates
		if m.dmaBusy() {
			if !m.dma.holds {
				grants = append(grants, t0)
			}
		} else if m.CPU.PC() == 0x8005 {
			cpuT++
			if len(grants) == 3 && !stRead { // status while the CPU runs: 00E1101T
				stRead = true
				if st := m.in(0x6B); st != 0x3B {
					t.Errorf("status %02X during a burst transfer, want $3B", st)
				}
			}
		}
		m.step()
		if t0 > 10000 {
			t.Fatal("burst transfer does not finish")
		}
	}
	// grant g, READ_1 at g+1, the CPU runs from g+1+6+3 = g+10; the DMA
	// re-requests in time for g+1+4P+5 = g+46, which "JR $" (12 T) reaches
	// exactly after three instructions
	for i := 1; i < len(grants); i++ {
		if d := grants[i] - grants[i-1]; d != 4*p+6 {
			t.Fatalf("burst grant period %d, want %d (%v)", d, 4*p+6, grants)
		}
	}
	if cpuT < 3*(n-1) {
		t.Fatalf("the CPU ran %d instructions during the burst transfer", cpuT)
	}
	for i := 0; i < n; i++ {
		if m.Page(10)[i] != srcByte(i) {
			t.Fatalf("burst byte %d", i)
		}
	}
}

// A transfer that holds the bus across the frame interrupt: the pulse is lost
// if the transfer covers it, and taken at the end of the transfer if that
// falls inside it.
func TestDMAAcrossFrameInterrupt(t *testing.T) {
	for _, c := range []struct {
		n       int
		before  int // T-states from the start of LD A to the frame end
		isrAt   int // -1: not checked
		isrFrom uint64
	}{
		// ends at frame time 20, inside the 36 T pulse: taken right after,
		// IM 1 response 13 T (7 + two 3 T stack writes)
		{100, 18 + 6*100 + 5 - 20, 20 + 13, 1},
		// starts 100 T before the frame end and holds the bus for 1205 T:
		// the pulse is lost, the next frame's is taken
		{200, 100, -1, 2},
	} {
		// pulse mode: the DMA interrupt enables $CC-$CE change nothing (the
		// im2 devices are held in reset outside hardware IM2 mode)
		for _, cc := range []byte{0, 0x83} {
			m := New()
			m.SetNextReg(0xCC, cc)
			m.SetNextReg(0x50, 20)
			m.Load(0x0038, []byte{0xC9}) // RET (interrupts stay off)
			for _, b := range dmaCopyProg(0xC000, 0x4000, uint16(c.n), []byte{0x14}, []byte{0x10}, 0x87)[:12] {
				m.out(0x6B, b)
			}
			m.Load(0x8000, []byte{0x3E, 0x87, 0xD3, 0x6B, 0x18, 0xFE}) // LD A,$87; OUT ($6B),A (18 T); JR $
			m.CPU.SetPC(0x8000)
			m.CPU.SetSP(0xBFF0)
			m.CPU.IM, m.CPU.IFF1, m.CPU.IFF2 = 1, 1, 1
			m.CPU.Tstates = FrameT35 - c.before
			isrFrame, isrT := uint64(99), 0
			m.Trace = func(pc uint16) {
				if pc == 0x38 && isrFrame == 99 {
					isrFrame, isrT = m.frames, m.CPU.Tstates
				}
			}
			for i := 0; i < 3; i++ {
				m.RunFrame()
			}
			if isrFrame != c.isrFrom {
				t.Errorf("n=%d $CC=%02X: interrupt taken in frame %d, want %d", c.n, cc, isrFrame, c.isrFrom)
			}
			if c.isrAt >= 0 && isrT != c.isrAt {
				t.Errorf("n=%d $CC=%02X: interrupt entered at %d, want %d", c.n, cc, isrT, c.isrAt)
			}
		}
	}
}

// Write sequencer details from the core: follow-up bytes in bit order, WR4
// with only bit 4 locks the sequencer, $C3 resets timing and prescaler.
func TestDMAProgramming(t *testing.T) {
	m := New()
	m.out(0x6B, 0x31) // WR0 B->A, A high and length low follow (bits 4, 5)
	m.out(0x6B, 0x12) // A high
	m.out(0x6B, 0x34) // length low
	m.out(0x6B, 0x50) // WR2 timing follows
	m.out(0x6B, 0x22) // 2 clocks, prescaler follows
	m.out(0x6B, 0x99) // prescaler
	d := &m.dma
	if d.portA != 0x1200 || d.blen != 0x34 || d.aToB || d.bCyc != 2 || d.pre != 0x99 {
		t.Fatalf("registers %+v", *d)
	}
	m.out(0x6B, 0xC3)
	if d.bCyc != 1 || d.pre != 0 || d.mask != 0x7F {
		t.Fatalf("after reset %+v", *d)
	}
	m.out(0x6B, 0x91) // WR4 with only bit 4: locks the sequencer
	m.out(0x6B, 0xBB)
	m.out(0x6B, 0x01)
	if d.mask != 0x7F || d.wr != dwStuck {
		t.Fatal("WR4 bit 4 did not lock the write sequencer")
	}
}

// Clocks per byte by cycle length, source region and speed (dma.vhd READ_1 /
// WRITE_1 decode of the timing bits; zxnext.vhd sram_wait_n at 28 MHz). The
// 28 MHz read wait only lengthens a 2-clock read, and only from memory that
// raises it: not from page 14 (block RAM, mem_active_bank7) or an inactive
// page ($E0 and up).
func TestDMAReadWaitByRegion(t *testing.T) {
	type region struct {
		name  string
		src   uint16
		dst   uint16
		setup func(m *Machine)
		waits bool
	}
	slot6 := func(p byte) func(m *Machine) {
		return func(m *Machine) { m.SetNextReg(0x56, p) }
	}
	regions := []region{
		{"page 0 (SRAM)", 0xC000, 0x4000, slot6(0), true},
		{"page 32 (SRAM)", 0xC000, 0x4000, slot6(32), true},
		{"page 15 (bank 7, upper half: SRAM)", 0xC000, 0x4000, slot6(15), true},
		{"page 14 (bank 7, block RAM)", 0xC000, 0x4000, slot6(14), false},
		{"page 10 (bank 5, block RAM via cpu_bank5_sched)", 0xC000, 0xA000, slot6(10), true},
		{"page $E0 (inactive)", 0xC000, 0x4000, slot6(0xE0), false},
		{"page 14 through the Layer 2 read mapping (SRAM)", 0x0000, 0x4000, func(m *Machine) {
			m.SetNextReg(0x12, 7) // bank 7: pages 14-15
			m.out(0x123B, 0x04)   // map reads at $0000-$3FFF
		}, true},
	}
	const n = 64
	for _, cyc := range []struct {
		bits  byte
		clock int
	}{{2, 2}, {1, 3}, {0, 4}} {
		wr1 := []byte{0x54, cyc.bits} // A memory increment, timing byte follows
		wr2 := []byte{0x50, cyc.bits} // B memory increment, timing byte follows
		for _, r := range regions {
			for _, speed := range []byte{0, 3} {
				per := 2 * cyc.clock
				if speed == 3 && cyc.clock == 2 && r.waits {
					per++
				}
				prog := dmaCopyProg(r.src, r.dst, n, wr1, wr2, 0x87)
				cost, _ := dmaCost(t, r.setup, 0x6B, prog, speed)
				if want := per*n + 5; cost != want {
					t.Errorf("%s, cycle length %d, speed %d: cost %d (%.2f/byte), want %d (%d/byte)",
						r.name, cyc.clock, speed, cost, float64(cost-5)/n, want, per)
				}
			}
		}
	}
}

// dmaISRMachine: hardware IM2 mode ($C0 = $61, I = $A0), the ULA handler at
// $8200 (vector $A076), a DMA from $C000 to $4000 of n bytes programmed up
// to ENABLE (wr4 is the WR4 byte), and "LD A,$87; OUT ($6B),A; JR $" at
// $8000 with interrupts on.
func dmaISRMachine(n uint16, wr2 []byte, wr4 byte, cc byte, isr []byte) *Machine {
	m := New()
	screenSrc(m)
	m.SetNextReg(0xC0, 0x61)
	m.SetNextReg(0xCC, cc)
	prog := dmaCopyProg(0xC000, 0x4000, n, []byte{0x14}, wr2, 0x87)
	prog[len(prog)-5] = wr4
	for _, b := range prog[:len(prog)-1] {
		m.out(0x6B, b)
	}
	m.Load(0x8000, []byte{0x3E, 0x87, 0xD3, 0x6B, 0x18, 0xFE})
	m.Load(0x8200, isr)
	m.Poke(0xA076, 0x00)
	m.Poke(0xA077, 0x82)
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	m.CPU.I = 0xA0
	m.CPU.IM, m.CPU.IFF1, m.CPU.IFF2 = 2, 1, 1
	return m
}

// A hardware IM2 request during a continuous transfer: with the device's
// DMA interrupt enable ($CC bit 0, ULA) the DMA finishes the byte in
// progress, gives the bus back, the CPU takes the interrupt and the DMA
// waits until the RETI; without it the request waits for the end of the
// transfer (o_int_n is a level).
func TestDMAInterruptBreakInContinuous(t *testing.T) {
	isr := []byte{0x21, 0x01, 0x90, 0x34, 0xFB, 0xED, 0x4D} // LD HL,$9001; INC (HL); EI; RETI (39 T)
	for _, c := range []struct {
		cc                 byte
		isrAt, cntAt, done int
	}{
		// the request is pending when byte 10 starts (READ_1 at 19 + 60):
		// the byte ends at 85, START_DMA drops BUSRQ, the CPU runs at 88
		// and the IM2 response takes 19 T. After the RETI (107 + 39 = 146)
		// WAITING_ACK, READ_1 at 147, 89 bytes, FINISH at 681, CPU at 685.
		{0x01, 107, 11, 685},
		// no enable: 100 bytes end at 619, the CPU runs at 623 and takes
		// the held request
		{0x00, 642, 100, 623},
	} {
		m := dmaISRMachine(100, []byte{0x10}, 0xAD, c.cc, isr)
		fired, isrAt, cntAt, retiCnt, done := false, -1, -1, -1, -1
		for i := 0; i < 1000 && (isrAt < 0 || retiCnt < 0 || done < 0); i++ {
			if !fired && m.dma.count == 10 {
				fired = true
				m.intSource(im2ULA, 0)
			}
			if done < 0 && !m.dma.active && fired {
				done = m.CPU.Tstates
			}
			m.takeInterrupt()
			pc := m.CPU.PC()
			if pc == 0x8200 && isrAt < 0 {
				isrAt, cntAt = m.CPU.Tstates, int(m.dma.count)
			}
			if pc == 0x8205 && retiCnt < 0 { // RETI
				retiCnt = int(m.dma.count)
			}
			m.step()
		}
		if isrAt != c.isrAt || cntAt != c.cntAt || retiCnt != c.cntAt || done != c.done {
			t.Errorf("$CC=%02X: handler at %d with %d bytes done (%d at RETI), transfer done at %d; want %d, %d, %d",
				c.cc, isrAt, cntAt, retiCnt, done, c.isrAt, c.cntAt, c.done)
		}
		for i := 0; i < 100; i++ {
			if m.Page(10)[i] != srcByte(i) {
				t.Fatalf("$CC=%02X: byte %d not copied", c.cc, i)
			}
		}
	}
}

// Burst mode with the prescaler: the CPU runs between bytes anyway; with the
// enable set the DMA does not take the bus back while the handler runs
// (START_DMA waits for dma_delay_i), without it the transfer goes on under
// the handler.
func TestDMAInterruptBreakInBurst(t *testing.T) {
	// LD B,40; DJNZ $ (about 530 T, more than ten 46 T prescaler periods); EI; RETI
	isr := []byte{0x06, 40, 0x10, 0xFE, 0xFB, 0xED, 0x4D}
	wr2 := []byte{0x50, 0x21, 10} // 3-clock timing, prescaler 10
	for _, cc := range []byte{0x01, 0x00} {
		m := dmaISRMachine(20, wr2, 0xCD, cc, isr)
		fired, isrCnt, retiCnt := false, -1, -1
		for i := 0; i < 5000 && (m.dma.active || !fired); i++ {
			if !fired && m.dma.count == 3 && !m.dmaBusy() {
				fired = true
				m.intSource(im2ULA, 0)
			}
			m.takeInterrupt()
			if pc := m.CPU.PC(); pc == 0x8200 && isrCnt < 0 {
				isrCnt = int(m.dma.count)
			} else if pc == 0x8205 && retiCnt < 0 {
				retiCnt = int(m.dma.count)
			}
			m.step()
		}
		if isrCnt < 0 || retiCnt < 0 {
			t.Fatalf("$CC=%02X: handler not run (%d, %d)", cc, isrCnt, retiCnt)
		}
		if held := retiCnt == isrCnt; held != (cc != 0) {
			t.Errorf("$CC=%02X: %d bytes done at handler entry, %d at its RETI", cc, isrCnt, retiCnt)
		}
		for i := 0; i < 20; i++ {
			if m.Page(10)[i] != srcByte(i) {
				t.Fatalf("$CC=%02X: byte %d not copied", cc, i)
			}
		}
	}
}

// The core's read-back of $CC (bits 7, 1-0) and $CE (bits 6-4, 2-0).
func TestDMAIntEnableReadBack(t *testing.T) {
	m := New()
	m.SetNextReg(0xCC, 0xFF)
	m.SetNextReg(0xCD, 0xA5)
	m.SetNextReg(0xCE, 0xFF)
	for r, want := range map[byte]byte{0xCC: 0x83, 0xCD: 0xA5, 0xCE: 0x77} {
		m.out(0x243B, r)
		if v := m.in(0x253B); v != want {
			t.Errorf("$%02X reads %02X, want %02X", r, v, want)
		}
	}
}
