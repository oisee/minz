package nextzx

// zxnDMA (ports $xx6B and $xx0B).
//
// Source: the core's device/dma.vhd and its wiring in zxnext.vhd (commit
// b047011d), with wiki.specnext.dev "DMA" for the programming model; the
// core wins where they differ. Read, nothing copied.
//
// Programming. A write with the DMA idle selects WR0-WR6 by bit pattern
// (WR0 0xxxxxAA with AA != 00, WR1 0xxxx100, WR2 0xxxx000, WR3 1xxxxx00,
// WR4 1xxxxx01, WR5 10xxx010, WR6 1xxxxx11); bits of the base byte announce
// follow-up bytes, taken from the lowest bit up:
//   - WR0: bit 2 direction (1 = A to B), bits 3-6 port A low/high and block
//     length low/high;
//   - WR1/WR2: bit 3 I/O, bits 5-4 address mode (00 decrement, 01 increment,
//     1x fixed), bit 6 a timing byte (bits 1-0: cycle length 4/3/2/4 for
//     00/01/10/11) whose bit 5 announces one more byte (WR2: the prescaler;
//     WR1: ignored);
//   - WR3: bit 6 enables the DMA, bits 3/4 announce two ignored bytes;
//   - WR4: bits 6-5 mode (10 burst, anything else continuous), bits 2/3
//     port B low/high. Bit 4 with bits 2-3 clear moves the write sequencer
//     to a state the core never leaves (R4_BYTE_2 falls into "when others =>
//     null"): all later writes are ignored until a hard reset. Modelled as
//     the core does it;
//   - WR5: bit 5 auto restart (bit 4, /CE-/WAIT, has no effect here);
//   - WR6 commands: $C3 reset (idle, status, both timings to 3 cycles,
//     prescaler 0, auto restart off; not the read mask or the WR4 mode),
//     $C7/$CB reset the port A/B timing (not the prescaler, unlike the wiki),
//     $CF load, $D3 continue, $87 enable, $83 disable, $BF read status,
//     $8B reinitialise status, $A7 initialise the read sequence, $BB read
//     mask follows; the rest are ignored.
//
// LOAD copies port A and B into the source and destination counters by the
// direction in effect and clears the byte counter, to 0 for an access through
// $6B and to $FFFF through $0B (CONTINUE clears only the counter). The mode is
// latched on every access to either port. A byte is transferred, the counter
// incremented, and the transfer goes on while counter < length: $6B moves
// length bytes, $0B length+1 (both move one byte for length 0).
//
// Reads walk the read mask (bits 0-6: status, counter low, counter high, port
// A low, high, port B low, high), wrapping to the first set bit; mask 0 reads
// the status. Status is 00E1101T: E = 0 once a block has ended, T = 1 when a
// byte was transferred and the DMA is not idle (the core clears T in IDLE).
// Port A/B reads give the live source/destination counter by direction.
//
// Transfers go through the CPU's memory path (MMU, ROM write protection, the
// port $123B Layer 2 mapping) or the I/O port decoder (DMA ports excepted:
// the core does not let the DMA program itself).
//
// Timing, in CPU clocks (the DMA runs on the CPU clock, so Tstates at every
// speed). From the dma.vhd state machine, one state per clock:
//   - a byte is a read cycle READ_1..READ_4 and a write cycle
//     WRITE_1..WRITE_4 of 4, 3 or 2 states by the timing byte of the port
//     read and the port written: 6 clocks with the reset timing (3 + 3);
//   - at 28 MHz a memory read from the SRAM raises one wait pulse
//     (zxnext.vhd, "wait states on memory read cycles at 28MHz": sram_wait_n
//     goes low for one 28 MHz clock on sram_req_t, or on cpu_bank5_sched for
//     bank 5, with cpu_speed = 11 and cpu_rd_n = 0). The DMA samples it on
//     the falling edge (wait_n_s) and only READ_4 tests it: a 4- or 3-state
//     read has passed the pulse by then, a 2-state read stays one clock
//     longer. So the cycle length decides, not the region, except that a
//     read with no pulse at all costs nothing extra: page 14 (the first half
//     of bank 7, mem_active_bank7 = page $0E only) is block RAM with no
//     sram_req, and so are the pages the decoder leaves inactive ($E0 and
//     up: sram_active = 0). Bank 5 (pages 10-11) is block RAM too but
//     raises the pulse through cpu_bank5_sched. A read through the port
//     $123B Layer 2 mapping goes to the SRAM even for page 14 (sram_bank7 =
//     0 there). Writes never wait. Per byte at 28 MHz with 2-state cycles:
//     5 clocks from the SRAM or bank 5, 4 from page 14; with 3- or 4-state
//     reads the same as at 3.5 MHz. The BUFGMUX that selects the CPU clock
//     (zxnext_top) passes CLK_28 itself at 28 MHz, so the CPU clock and the
//     28 MHz system clock share their edges;
//   - the bus: START_DMA asserts BUSRQ; T80 registers it on the next rising
//     edge and grants it at the end of the next machine cycle (t80n.vhd:
//     BusReq_s, BusAck set at T_Res); the DMA sees BUSAK in WAITING_ACK and
//     starts READ_1 one clock later. After the last byte, FINISH_DMA and
//     IDLE take a clock each, IDLE releases BUSRQ, and the CPU sees it two
//     edges later. So a continuous transfer of N bytes holds the CPU for
//     1 + N*B + 4 clocks after the enabling instruction (B = 6: 6N+5). The
//     bus is taken at the end of the instruction that enabled the DMA.
//     UNVERIFIED: whether the OUT's own last machine cycle already grants it
//     (the model says yes) depends on edge alignment the sources leave open;
//   - prescaler P (WR2, zxnDMA extension): DMA_timer counts 8/4/2/1 per clock
//     at 3.5/7/14/28 MHz, is cleared in READ_1 and its bits 13-5 compared to
//     P: a byte whose WRITE_4 still sees timer < P waits in WAITING_CYCLES
//     until clock 4kP+1 after its READ_1 (k = 1, 2, 4, 8). In continuous mode
//     the next READ_1 follows two clocks later (byte period 4kP+3, i.e.
//     875 kHz / P plus three clocks); in burst mode WAITING_CYCLES releases
//     the bus, the CPU runs from clock B+3, and START_DMA re-requests it at
//     clock 4kP+2: the CPU gives it back at the first instruction end from
//     clock 4kP+5 on, and READ_1 follows one clock after that;
//   - the CPU cannot take an interrupt while the DMA holds the bus; in pulse
//     mode a transfer covering a whole pulse loses that interrupt (nothing
//     latches pulse_int_n; wiki "The DMA and Interrupts"), in hardware IM2
//     mode the request waits (im2.go);
//   - DMA interrupt enables, NextRegs $CC-$CE (nextreg.txt "DMA INT EN 0-2";
//     zxnext.vhd im2_dma_int_en, the same device order as im2_int_en: $CC
//     bit 1 line, bit 0 ULA; $CD bits 7-0 CTC 7-0; $CE bits 1-0 UART0 Rx,
//     bit 2 UART0 Tx, bits 5-4 UART1 Rx, bit 6 UART1 Tx). An enabled device
//     whose im2_device.vhd state is not S_0 drives o_dma_int: from its
//     request until the RETI that ends its handler. Only in hardware IM2 mode
//     (in pulse mode the devices are held in reset, im2_reset_n). The
//     registered im2_dma_delay then holds the DMA's dma_delay_i, and
//     im2_control.vhd o_dma_delay stretches it through the RETI's decode
//     (S_ED_T4 .. S_SRL_T2, "delay dma busak through reti pop"). dma.vhd
//     tests it in two places: WRITE_4 with more bytes to go goes to
//     START_DMA instead of READ_1, and START_DMA does not request the bus
//     while it is set. So the DMA finishes the byte in progress, gives the
//     bus back (the CPU runs from clock B+3 as in burst mode), the CPU takes
//     the interrupt, and the DMA asks for the bus again after the RETI; it
//     also does not start (ENABLE) while the delay is set. Not tested by the
//     core: WRITE_4 into WAITING_CYCLES (prescaler) in continuous mode, which
//     goes straight back to WAITING_ACK, and an auto restart that still holds
//     the bus; neither breaks in. UNVERIFIED: the model sees a request at the
//     start of a byte, the core needs it about two clocks before the byte's
//     WRITE_4 ends (so the model can break in one byte late); and the model
//     gives the bus back to the DMA at the end of the RETI (the core drops
//     the delay two clocks after the RETI's second opcode fetch and BUSRQ
//     then needs the end of a machine cycle, the RETI's last pop or the
//     following instruction's first). Bit 7 of $CC (NMI) is not modelled:
//     the model has no NMI.
//
// Not modelled: the burst-mode bus hand-over inside an instruction (the CPU
// gives the bus back at instruction ends, not machine cycle ends), the I/O
// wait states of slow devices, the alternate ROM, DivMMC and Multiface
// regions in the 28 MHz wait decision, and a DMA on the expansion bus.

type dmaState struct {
	init  bool
	z80   bool // mode of the last port access: $0B (Zilog) or $6B (zxnDMA)
	aToB  bool
	portA uint16
	portB uint16
	blen  uint16
	aIO   bool
	bIO   bool
	aMode byte // 00 decrement, 01 increment, 1x fixed
	bMode byte
	aCyc  byte // timing byte bits 1-0
	bCyc  byte
	pre   byte // prescaler
	burst bool
	auto  bool // auto restart
	mask  byte // read mask
	endN  bool // status E
	one   bool // status T

	wr   int  // write sequencer state
	temp byte // base byte of the register being written
	rd   int  // next read: the read-mask bit index 0-6

	src, dst, count uint16

	active bool // not IDLE
	holds  bool // the DMA owns the bus
	reqT   int  // with !holds: first CPU edge at which the bus can be granted
}

// write sequencer states
const (
	dwIdle  = iota
	dwR0    // + bit index 3-6 of the follow-up byte
	dwR1t   = dwR0 + 7
	dwR1p   = dwR0 + 8
	dwR2t   = dwR0 + 9
	dwR2p   = dwR0 + 10
	dwR3a   = dwR0 + 11
	dwR3b   = dwR0 + 12
	dwR4lo  = dwR0 + 13
	dwR4hi  = dwR0 + 14
	dwMask  = dwR0 + 15
	dwStuck = dwR0 + 16
)

func (d *dmaState) hardReset() {
	*d = dmaState{init: true, aCyc: 1, bCyc: 1, mask: 0x7F, endN: true}
}

func isDMAPort(a uint16) bool { return a&0xFF == 0x6B || a&0xFF == 0x0B }

// dmaCycles is the length of a read or write cycle for timing bits t.
func dmaCycles(t byte) int {
	switch t & 3 {
	case 1:
		return 3
	case 2:
		return 2
	}
	return 4
}

// nextR0 is the next WR0 follow-up after bit b (3-6) of the base byte, or idle.
func (d *dmaState) nextR0(b int) int {
	for ; b <= 6; b++ {
		if d.temp>>b&1 != 0 {
			return dwR0 + b
		}
	}
	return dwIdle
}

// firstRead is the first set read-mask bit at or after i, wrapping; 0 (status)
// when the mask is empty.
func (d *dmaState) firstRead(i int) int {
	for n := 0; n < 7; n++ {
		if b := (i + n) % 7; d.mask>>b&1 != 0 {
			return b
		}
	}
	return 0
}

func (d *dmaState) resetCount() {
	d.count = 0
	if d.z80 {
		d.count = 0xFFFF
	}
}

func (d *dmaState) load() {
	if d.aToB {
		d.src, d.dst = d.portA, d.portB
	} else {
		d.src, d.dst = d.portB, d.portA
	}
	d.resetCount()
}

// dmaWrite is a CPU write to a DMA port.
func (m *Machine) dmaWrite(a uint16, v byte) {
	d := &m.dma
	if !d.init {
		d.hardReset()
	}
	d.z80 = a&0xFF == 0x0B
	switch st := d.wr; {
	case st == dwIdle:
		m.dmaBase(v)
	case st >= dwR0+3 && st <= dwR0+6:
		switch st - dwR0 {
		case 3:
			d.portA = d.portA&0xFF00 | uint16(v)
		case 4:
			d.portA = d.portA&0x00FF | uint16(v)<<8
		case 5:
			d.blen = d.blen&0xFF00 | uint16(v)
		case 6:
			d.blen = d.blen&0x00FF | uint16(v)<<8
		}
		d.wr = d.nextR0(st - dwR0 + 1)
	case st == dwR1t, st == dwR2t:
		if st == dwR1t {
			d.aCyc = v & 3
		} else {
			d.bCyc = v & 3
		}
		d.wr = dwIdle
		if v&0x20 != 0 {
			d.wr = st + 1 // the prescaler byte
		}
	case st == dwR1p:
		d.wr = dwIdle // port A prescaler: not implemented by the core
	case st == dwR2p:
		d.pre = v
		d.wr = dwIdle
	case st == dwR3a:
		d.wr = dwIdle
		if d.temp&0x10 != 0 {
			d.wr = dwR3b
		}
	case st == dwR3b:
		d.wr = dwIdle
	case st == dwR4lo:
		d.portB = d.portB&0xFF00 | uint16(v)
		d.wr = dwIdle
		if d.temp&0x08 != 0 {
			d.wr = dwR4hi
		}
	case st == dwR4hi:
		d.portB = d.portB&0x00FF | uint16(v)<<8
		d.wr = dwIdle
	case st == dwMask:
		d.mask = v
		d.rd = d.firstRead(0)
		d.wr = dwIdle
	case st == dwStuck:
	}
}

// dmaBase decodes a base register byte (the write sequencer is idle).
func (m *Machine) dmaBase(v byte) {
	d := &m.dma
	d.temp = v
	switch {
	case v&0x80 == 0 && v&3 != 0: // WR0
		d.aToB = v&4 != 0
		d.wr = d.nextR0(3)
	case v&0x87 == 0x04, v&0x87 == 0x00: // WR1, WR2
		io, mode := v&8 != 0, v>>4&3
		if v&4 != 0 {
			d.aIO, d.aMode = io, mode
		} else {
			d.bIO, d.bMode = io, mode
		}
		d.wr = dwIdle
		if v&0x40 != 0 {
			if v&4 != 0 {
				d.wr = dwR1t
			} else {
				d.wr = dwR2t
			}
		}
	case v&0x83 == 0x80: // WR3
		if v&0x40 != 0 {
			m.dmaStart()
		}
		switch {
		case v&0x08 != 0:
			d.wr = dwR3a
		case v&0x10 != 0:
			d.wr = dwR3b
		}
	case v&0x83 == 0x81: // WR4
		d.burst = v>>5&3 == 2
		switch {
		case v&0x04 != 0:
			d.wr = dwR4lo
		case v&0x08 != 0:
			d.wr = dwR4hi
		case v&0x10 != 0:
			d.wr = dwStuck // R4_BYTE_2 has no case in the core
		}
	case v&0xC7 == 0x82: // WR5
		d.auto = v&0x20 != 0
	case v&0x83 == 0x83: // WR6
		m.dmaCommand(v)
	}
}

func (m *Machine) dmaCommand(v byte) {
	d := &m.dma
	switch v {
	case 0xC3: // reset
		m.dmaStop()
		d.endN, d.one = true, false
		d.aCyc, d.bCyc, d.pre, d.auto = 1, 1, 0, false
	case 0xC7:
		d.aCyc = 1
	case 0xCB:
		d.bCyc = 1
	case 0xCF: // load
		d.endN = true
		d.load()
	case 0xD3: // continue
		d.endN = true
		d.resetCount()
	case 0xBF:
		d.rd = 0
	case 0x8B:
		d.endN, d.one = true, false
	case 0xA7:
		d.rd = d.firstRead(0)
	case 0x87:
		m.dmaStart()
	case 0x83:
		m.dmaStop()
	case 0xBB:
		d.wr = dwMask
	}
}

// dmaRead is a CPU read of a DMA port.
func (m *Machine) dmaRead(a uint16) byte {
	d := &m.dma
	if !d.init {
		d.hardReset()
	}
	d.z80 = a&0xFF == 0x0B
	pa, pb := d.src, d.dst
	if !d.aToB {
		pa, pb = d.dst, d.src
	}
	var v byte
	switch d.rd {
	case 0:
		v = 0x1A
		if d.endN {
			v |= 0x20
		}
		if d.one && d.active {
			v |= 1
		}
	case 1:
		v = byte(d.count)
	case 2:
		v = byte(d.count >> 8)
	case 3:
		v = byte(pa)
	case 4:
		v = byte(pa >> 8)
	case 5:
		v = byte(pb)
	case 6:
		v = byte(pb >> 8)
	}
	d.rd = d.firstRead(d.rd + 1)
	return v
}

// dmaStart is ENABLE: request the bus. It is granted at the end of the
// current instruction.
func (m *Machine) dmaStart() {
	d := &m.dma
	d.active, d.holds, d.reqT = true, false, m.CPU.Tstates
}

func (m *Machine) dmaStop() {
	d := &m.dma
	d.active, d.holds, d.one = false, false, false
}

// dmaBusy reports whether the DMA owns the bus at the current instruction
// boundary (the CPU can neither run nor take an interrupt). A DMA that does
// not hold the bus is in START_DMA, which does not request it while
// dma_delay_i is set.
func (m *Machine) dmaBusy() bool {
	d := &m.dma
	return d.active && (d.holds || m.CPU.Tstates >= d.reqT && !m.dmaDelay())
}

// DMABusy reports whether the DMA owns the bus at this instruction boundary:
// the next step moves a DMA byte and executes no instruction (a
// per-instruction hook can skip such steps).
func (m *Machine) DMABusy() bool { return m.dmaBusy() }

// dmaDuring charges dt clocks of firmware time (an esxDOS transfer trap,
// esxdos.go) and lets an active DMA run inside them as on the machine,
// where the DMA keeps taking the bus while the firmware's code reads the
// card: every byte that falls due inside the call is transferred at its
// clock, and the clocks the DMA holds the bus move the end of the call on by
// as much. With the DMA idle it is exactly Tstates += dt.
func (m *Machine) dmaDuring(dt int) {
	d, c := &m.dma, m.CPU
	end := c.Tstates + dt
	for d.active && (d.holds || d.reqT < end) {
		if !d.holds && d.reqT > c.Tstates {
			c.Tstates = d.reqT
		}
		t0 := c.Tstates
		if !m.dmaStep() { // e.g. waiting for an interrupt ($CC-$CE)
			break
		}
		end += c.Tstates - t0
	}
	c.Tstates = end
}

// dmaIntEn reports whether NextRegs $CC-$CE let interrupt device dev (im2.go
// numbering) interrupt the DMA (zxnext.vhd im2_dma_int_en).
func (m *Machine) dmaIntEn(dev int) bool {
	cc, cd, ce := m.Regs[0xCC], m.Regs[0xCD], m.Regs[0xCE]
	switch {
	case dev == im2Line:
		return cc&2 != 0
	case dev == 1: // UART0 Rx
		return ce&3 != 0
	case dev == 2: // UART1 Rx
		return ce&0x30 != 0
	case dev >= im2CTC0 && dev < im2CTC0+8:
		return cd>>(dev-im2CTC0)&1 != 0
	case dev == im2ULA:
		return cc&1 != 0
	case dev == 12: // UART0 Tx
		return ce&4 != 0
	case dev == 13: // UART1 Tx
		return ce&0x40 != 0
	}
	return false
}

// dmaDelay is the DMA's dma_delay_i (zxnext.vhd im2_dma_delay): a device
// enabled in $CC-$CE has requested an interrupt or is in its handler. The
// devices only leave S_0 in hardware IM2 mode (im2.go).
func (m *Machine) dmaDelay() bool {
	for d, s := range m.im2.dev {
		if s != im2Idle && m.dmaIntEn(d) {
			return true
		}
	}
	return false
}

// dmaReadWaits reports whether a DMA memory read of address a raises
// the 28 MHz wait pulse: everything but block RAM page 14 and the inactive
// pages $E0 and up (see the timing notes above).
func (m *Machine) dmaReadWaits(a uint16) bool {
	if m.l2Port&4 != 0 {
		if p, ok := m.l2Map(a, false); ok {
			return p < NumPages
		}
	}
	s := a >> 13
	switch p := m.slot[s]; {
	case p == ROMPage:
		return s < 2 // the ROM is in the SRAM; $FF in MMU2-7 is inactive
	case p == divRAMPage && s == 1 && m.dot != nil && m.dot.on:
		return true // DivMMC RAM, in the SRAM
	case p == 14:
		return false // mem_active_bank7
	default:
		return int(p) < NumPages
	}
}

// dmaStep runs the DMA for one byte if it owns the bus at this instruction
// boundary, advancing Tstates to the clock at which the next byte starts or
// the CPU runs again. It returns false when the CPU should run.
func (m *Machine) dmaStep() bool {
	if !m.dmaBusy() {
		return false
	}
	d, c := &m.dma, m.CPU
	if !d.holds {
		d.holds = true
		c.Tstates++ // WAITING_ACK sees BUSAK; READ_1 is the next clock
	}
	s := c.Tstates // READ_1
	speed := int(m.Regs[0x07] & 3)

	srcIO, srcMode, srcCyc, dstIO, dstMode, dstCyc := d.aIO, d.aMode, d.aCyc, d.bIO, d.bMode, d.bCyc
	if !d.aToB {
		srcIO, srcMode, srcCyc, dstIO, dstMode, dstCyc = d.bIO, d.bMode, d.bCyc, d.aIO, d.aMode, d.aCyc
	}
	readWait := speed == 3 && !srcIO && m.dmaReadWaits(d.src)
	var v byte
	if srcIO {
		v = 0xFF
		if !isDMAPort(d.src) {
			v = m.in(d.src)
		}
	} else {
		v = m.read(d.src)
	}
	if dstIO {
		if !isDMAPort(d.dst) {
			m.dmaIO = true
			m.out(d.dst, v)
			m.dmaIO = false
		}
	} else {
		m.write(d.dst, v)
	}
	rd := dmaCycles(srcCyc)
	b := rd + dmaCycles(dstCyc)
	if readWait && rd == 2 {
		b++ // the 28 MHz read wait lands in READ_4
	}
	d.count++
	d.src = dmaStepAddr(d.src, srcMode)
	d.dst = dmaStepAddr(d.dst, dstMode)
	d.one = true
	more := d.count < d.blen

	k := 1 << speed
	inc := 8 >> speed
	if d.pre != 0 && int(d.pre) > (b-2)*inc>>5 { // WRITE_4 sees timer < P
		j := 4*k*int(d.pre) + 1 // the clock that leaves WAITING_CYCLES
		if d.burst {
			d.holds = false
			c.Tstates = s + b + 3 // the CPU runs again
			if more {
				d.reqT = s + j + 4 // START_DMA at j+1
			} else {
				m.dmaEnd(s+j+1, false)
			}
			return true
		}
		if more {
			c.Tstates = s + j + 2 // WAITING_ACK at j+1
		} else {
			m.dmaEnd(s+j+1, true)
		}
		return true
	}
	if more && m.dmaDelay() {
		// WRITE_4 goes to START_DMA, which drops BUSRQ while dma_delay_i
		// is set: the CPU runs again and can take the interrupt
		d.holds = false
		c.Tstates = s + b + 3
		d.reqT = s + b + 3
		return true
	}
	if more {
		c.Tstates = s + b
	} else {
		m.dmaEnd(s+b, true)
	}
	return true
}

// dmaEnd is FINISH_DMA at clock f; held says whether the DMA still holds the
// bus.
func (m *Machine) dmaEnd(f int, held bool) {
	d, c := &m.dma, m.CPU
	d.endN = false
	if d.auto {
		d.load()
		if held {
			c.Tstates = f + 2 // WAITING_ACK at f+1, READ_1 at f+2
		} else {
			d.reqT = f + 4 // START_DMA at f+1
		}
		return
	}
	d.active, d.one = false, false
	if held {
		d.holds = false
		c.Tstates = f + 4 // IDLE at f+1 drops BUSRQ; the CPU sees it at f+4
	}
}

func dmaStepAddr(a uint16, mode byte) uint16 {
	switch mode {
	case 0:
		return a - 1
	case 1:
		return a + 1
	}
	return a
}
