package nextzx

// Hardware IM2 mode and the interrupt status registers.
//
// Sources: nextreg.txt ($C0, $C4-$C6, $C8-$CA, $20, $22) and the core's
// zxnext.vhd ("im2per_mod", im2_int_req / im2_int_en / im2_status_clear,
// the $C0/$C8-$CA/$20/$22 read-back), peripherals.vhd, im2_peripheral.vhd,
// im2_device.vhd and im2_control.vhd (gitlab.com/SpectrumNext/
// ZX_Spectrum_Next_FPGA, commit b047011d).
//
// The core chains 14 interrupt devices in priority order (peripherals.vhd:
// device I has vector I-1 and takes iei from device I-1): 0 line, 1 UART0
// Rx, 2 UART1 Rx, 3-10 CTC channels 0-7, 11 ULA, 12 UART0 Tx, 13 UART1 Tx.
// With NextReg $C0 bit 0 = 1 (hw IM2 mode) a device whose source fires
// while enabled latches a request (im2_peripheral.vhd im2_int_req, cleared
// only when its handler is serviced) and its im2_device.vhd state machine
// goes S_0 -> S_REQ. A device in S_REQ with iei = 1 holds /INT low while
// the Z80 is in IM 2 (o_int_n: a level, not a pulse, so a request made
// while interrupts are disabled waits for EI). The acknowledge puts the
// vector $C0 bits 7-5 : device(4 bits) : 0 on the bus (zxnext.vhd
// im2_vector) and moves the device to S_ISR, where its ieo = 0 blocks every
// lower-priority device; a device in S_REQ passes iei on only while a RETI
// is being decoded. RETI (ED 4D, im2_control.vhd o_reti_seen) returns the
// highest-priority device in S_ISR (the one that sees iei = 1) to S_0 and
// clears its request; a source that fired again while the device was busy
// is not queued (im2_int_req is already 1 and the service clears it).
// Leaving hw IM2 mode resets every device to S_0 (im2_reset_n).
//
// The ULA is the one EXCEPTION device (zxnext.vhd generic "ula is the only
// exception"): in hw IM2 mode with the Z80 not in IM 2 it still raises the
// ordinary pulse. In pulse mode ($C0 bit 0 = 0) every source raises the
// pulse as before (raster.go).
//
// Status (im2_peripheral.vhd int_status): set by every source event and by
// a NextReg $20 write, cleared by writing 1 to its bit in $C8-$CA; the read
// value is the status OR the pending request, in both modes.
//
// Modelled sources: the ULA frame interrupt, the line interrupt, CTC
// channels 0-3, the UARTs (devices 1, 2, 12, 13; uart.go), and NextReg $20 writes for the line, ULA and CTC 0-3 bits
// (int_unq: an interrupt regardless of the enables).
// The CTC (ctc.go) is the source of devices 3-6 (its ZC/TO).
// A device enabled in $CC-$CE that is not in S_0 makes the DMA give the bus
// back after its current byte and wait until the RETI (dma.go).
// Not modelled: the expansion bus /INT,
// the stackless NMI ($C0 bit 3) and the NMI.
// UNVERIFIED: the acknowledge is taken at an instruction boundary like the
// pulse; the device state machine's clocking inside an instruction is not
// modelled.

const (
	im2Line    = 0
	im2CTC0    = 3
	im2ULA     = 11
	im2Devices = 14

	im2Idle    = 0 // S_0
	im2Request = 1 // S_REQ
	im2Service = 2 // S_ACK / S_ISR: acknowledged, waiting for RETI
)

type im2State struct {
	dev      [im2Devices]byte
	status   uint16 // int_status per device
	lastAck  int    // device of the last hardware IM2 acknowledge (-1: none yet)
	pulses   int    // interrupt pulses raised (profiler)
	pulseDev int    // device of the last pulse
}

// hwIM2 reports NextReg $C0 bit 0: hardware IM2 mode.
func (m *Machine) hwIM2() bool { return m.Regs[0xC0]&1 != 0 }

// intSource is an interrupt event from device dev at raster time t (the
// sources only fire when enabled, zxula_timing.vhd i_inten_ula_n /
// i_inten_line). unq is a NextReg $20 write (int_unq: enables ignored).
func (m *Machine) intSource(dev, t int) {
	m.im2.status |= 1 << dev
	if !m.hwIM2() {
		m.pulseFrom(dev, t)
		return
	}
	if m.im2.dev[dev] == im2Idle {
		m.im2.dev[dev] = im2Request
	}
	if dev == im2ULA && m.CPU.IM != 2 { // the EXCEPTION device: o_pulse_en
		m.pulseFrom(dev, t)
	}
}

// pulseFrom raises the interrupt pulse for device dev and records the
// source for the profiler.
func (m *Machine) pulseFrom(dev, t int) {
	m.im2.pulses++
	m.im2.pulseDev = dev
	m.raiseInt(t)
}

// im2Waiting reports whether a hardware IM2 request could be acknowledged
// now (the highest-priority busy device is requesting, the Z80 is in IM 2).
func (m *Machine) im2Waiting() bool {
	if !m.hwIM2() || m.CPU.IM != 2 {
		return false
	}
	for _, s := range m.im2.dev {
		if s != im2Idle {
			return s == im2Request
		}
	}
	return false
}

// takeIM2 acknowledges the highest-priority request if the CPU accepts
// interrupts now; it reports whether it did.
func (m *Machine) takeIM2() bool {
	c := m.CPU
	if !m.im2Waiting() || c.IFF1 == 0 || m.afterEI || m.dmaBusy() {
		return false
	}
	d := 0
	for m.im2.dev[d] == im2Idle {
		d++
	}
	m.im2.dev[d] = im2Service
	m.im2.lastAck = d
	m.ackIM2(m.Regs[0xC0]&0xE0 | byte(d)<<1)
	return true
}

// ackIM2 is the Z80's IM 2 response with vector v on the bus: 19 T (7 for
// the acknowledge cycle, two stack writes and two table reads), as
// remogatto's Interrupt does with the floating-bus vector $FF.
func (m *Machine) ackIM2(v byte) {
	c := m.CPU
	if c.Halted {
		c.SetPC(c.PC() + 1)
		c.Halted = false
	}
	c.Tstates += 7
	c.R = (c.R + 1) & 0x7F
	c.IFF1, c.IFF2 = 0, 0
	x := &mem{m}
	pc, sp := c.PC(), c.SP()
	sp--
	x.WriteByte(sp, byte(pc>>8))
	sp--
	x.WriteByte(sp, byte(pc))
	c.SetSP(sp)
	a := uint16(c.I)<<8 | uint16(v)
	lo := x.ReadByte(a)
	hi := x.ReadByte(a + 1)
	c.SetPC(uint16(hi)<<8 | uint16(lo))
}

// im2RETI is the RETI decode: the highest-priority device in service
// returns to S_0 (im2_device.vhd S_ISR -> S_0 needs iei, the Z80 in IM 2
// and reti_seen; a requesting device above it passes iei on during the
// decode).
func (m *Machine) im2RETI() {
	if !m.hwIM2() || m.CPU.IM != 2 {
		return
	}
	for d, s := range m.im2.dev {
		if s == im2Service {
			m.im2.dev[d] = im2Idle
			return
		}
	}
}

// im2Mode handles a $C0 write: leaving hw IM2 mode resets the devices.
func (m *Machine) im2Mode(v byte) {
	if v&1 == 0 {
		m.im2.dev = [im2Devices]byte{}
	}
}

// im2Unq is a NextReg $20 write: bit 7 line, bit 6 ULA, bits 3-0 CTC 3-0
// generate an interrupt ignoring the enables (zxnext.vhd im2_int_unq).
func (m *Machine) im2Unq(v byte) {
	now := m.rasterNow()
	if v&0x80 != 0 {
		m.intSource(im2Line, now)
	}
	for i := 0; i < 4; i++ {
		if v>>i&1 != 0 {
			m.intSource(im2CTC0+i, now)
		}
	}
	if v&0x40 != 0 {
		m.intSource(im2ULA, now)
	}
}

// im2ClearStatus handles writes to $C8-$CA (zxnext.vhd im2_status_clear).
func (m *Machine) im2ClearStatus(r, v byte) {
	var clr uint16
	switch r {
	case 0xC8:
		clr = uint16(v>>1&1)<<im2Line | uint16(v&1)<<im2ULA
	case 0xC9:
		clr = uint16(v) << im2CTC0
	case 0xCA:
		b := func(n uint) uint16 { return uint16(v >> n & 1) }
		clr = b(6)<<13 | b(2)<<12 | (b(5)|b(4))<<2 | (b(1)|b(0))<<1
	}
	m.im2.status &^= clr
}

// im2Status is the status read-back: int_status OR the pending request.
func (m *Machine) im2Status() uint16 {
	s := m.im2.status
	for d, st := range m.im2.dev {
		if st != im2Idle {
			s |= 1 << d
		}
	}
	return s
}

// im2Read returns the read value of NextReg r for the interrupt registers,
// or ok false for any other register.
func (m *Machine) im2Read(r byte) (byte, bool) {
	s := m.im2Status()
	bit := func(d int) byte { return byte(s >> d & 1) }
	switch r {
	case 0x20:
		return bit(im2Line)<<7 | bit(im2ULA)<<6 | byte(s>>im2CTC0)&0x0F, true
	case 0x22:
		v := m.Regs[0x22] & 7
		if m.CPU.Tstates < m.intEnd { // bit 7: the pulse is active (not pulse_int_n)
			v |= 0x80
		}
		return v, true
	case 0xC0:
		return m.Regs[0xC0]&0xE9 | (m.CPU.IM&3)<<1, true // bits 2-1: z80_im_mode
	case 0xC4:
		return m.Regs[0xC4] & 0x83, true
	case 0xC6:
		return m.Regs[0xC6] & 0x77, true
	case 0xCC: // zxnext.vhd: bit 7 and bits 1-0
		return m.Regs[0xCC] & 0x83, true
	case 0xCE:
		return m.Regs[0xCE] & 0x77, true
	case 0xC8:
		return bit(im2Line)<<1 | bit(im2ULA), true
	case 0xC9:
		return byte(s >> im2CTC0), true
	case 0xCA:
		return bit(13)<<6 | bit(2)<<5 | bit(2)<<4 | bit(12)<<2 | bit(1)<<1 | bit(1), true
	}
	return 0, false
}
