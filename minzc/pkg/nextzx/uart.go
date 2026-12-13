package nextzx

import "time"

// The two UARTs: UART 0 (the Wi-Fi module's) and UART 1 (the one on the
// accelerator connector's GPIO 14/15), on the shared ports $133B-$163B.
//
// Sources: ports.txt ("UART", $133B-$163B), nextreg.txt ($A0, $C6, $CA,
// $CE) and the core's serial/uart.vhd, uart_tx.vhd, uart_rx.vhd, fifop.vhd
// and zxnext.vhd ("uarts", port_uart, im2_int_req, the $A0 read-back),
// commit b047011d; read, nothing copied.
//
// Ports (zxnext.vhd port_uart: A15-11 = 00010, A10 xor (A9 and A8) = 1,
// low byte $3B; uart.vhd i_uart_reg = A9-8):
//   - $133B read: status of the selected UART, bit 7 Rx break, 6 framing
//     or parity error, 5 the byte at the head of the Rx FIFO arrived after
//     an error, 4 Tx empty (FIFO empty and the transmitter idle), 3 Rx near
//     full (3/4: 384 of 512), 2 Rx overflow, 1 Tx FIFO full, 0 Rx byte
//     available; reading clears bits 6 and 2 (uart.vhd, on the falling edge
//     of the read). Write: a byte into the 64-byte Tx FIFO (dropped when it
//     is full);
//   - $143B read: the byte at the head of the 512-byte Rx FIFO, removed by
//     the read; 0 when empty. Write: prescaler bits 6-0 (bit 7 = 0) or bits
//     13-7 (bit 7 = 1) of the selected UART;
//   - $153B write: bit 6 selects UART 1 (else 0); with bit 4 set, bits 2-0
//     are prescaler bits 16-14 of the UART selected by bit 6. Read: bits 2-0
//     those bits, bit 6 the selection;
//   - $163B: the frame register of the selected UART: bit 7 holds both
//     FIFOs and both state machines in reset while set, 6 break (the
//     transmitter stops when idle and holds the line low), 5 hardware flow
//     control, 4-3 data bits (5 + n), 2 parity enable, 1 odd parity, 0 two
//     stop bits. Power-on value $18 (8N1).
//
// Baud rate: one bit lasts prescaler cycles of the 28 MHz system clock
// (uart_tx.vhd reloads its timer with the prescaler per bit). The
// power-on prescaler is 243 (115200 baud at 28 MHz). The model counts the
// clock in ticks of 8 per 3.5 MHz T-state, the CTC's clock (ctc.go): 28 MHz
// with the 3.5 MHz timings, 27 MHz with hdmi50. The faster system clocks of
// the VGA 1-6 timings (NextReg $11, which programs use to compute the
// prescaler) are not modelled: a prescaler computed for one of them runs
// slower than intended here by the ratio of the clocks (at most 18%).
// A frame is start bit + data bits + parity bit + 1 or 2 stop bits; a byte
// written to an idle transmitter starts at once and the next follows
// without a gap, so 8N1 at prescaler P moves one byte per 10 P ticks.
//
// Far end (SerialDevice, AttachUART): bytes the Next transmits reach the
// device when their stop bit ends; bytes from the device occupy the
// receive line for one frame each and enter the Rx FIFO when it ends. The
// device is asked for its next byte when the line is free: right after
// the previous byte, at every access to the UART ports and at each frame
// end, so a device that becomes ready while the Next does not touch the
// UART is seen at the next frame end (UNVERIFIED as timing: the real line
// carries the byte as soon as the far end sends it). A device that reports
// a baud rate (SerialBaud) receives nothing and sends garbage (bytes with
// a framing error) when the programmed rate differs from it by more than
// 5%. Without a device the line is idle: nothing is received and
// transmitted bytes are lost.
//
// Rx FIFO full: as in uart.vhd the received byte waits in a one-byte
// holding register until there is room; another byte arriving meanwhile
// is lost and sets the overflow bit, and the next byte stored carries the
// error flag (status bit 5). With hardware flow control the model stops
// taking bytes from the device while the FIFO is almost full (full - 2,
// fifop.vhd o_full_almost: RTR_n high).
//
// Routing: UART 1 reaches the device only while NextReg $A0 has the UART
// enable and the "connect Rx to GPIO 14, Tx to GPIO 15" bits set (the
// wiring a co-processor on the connector uses; zxnext.vhd takes bit 4 as
// the enable and bit 5 as the crossing, nextreg.txt names them the other
// way round; both must be 1 here, so the naming does not matter). Either
// UART is cut off from its device while NextReg $0B redirects it to a
// joystick port (bit 7, bits 5-4 = 1x, bit 0 selects the UART). While cut
// off, transmitted bytes are lost and the device's bytes are dropped at
// the end of their frame.
//
// Interrupts (zxnext.vhd im2_int_req, im2_peripheral.vhd): the Rx source
// of UART n (device 1 + n) is the level "Rx near full, or a byte
// available unless NextReg $C6 bit 1 (UART 1: bit 5) asks for near full
// only"; the Tx source (device 12 + n) is "Tx FIFO empty". A rising edge
// sets the interrupt status ($CA) and, when enabled ($C6 bits 1-0 or 5-4
// for Rx, bit 2 or 6 for Tx), raises a hardware IM2 request or in pulse
// mode the ordinary interrupt pulse (im2.go).
//
// Soft reset (NextReg $02): the selection returns to UART 0, the FIFOs
// empty, both transmitters and receivers go idle; the prescalers and frame
// registers keep their values (uart.vhd resets them only on a hard reset,
// which the core wires to 0: they change at power-on only).
//
// Not modelled: parity and stop-bit errors other than the baud mismatch
// above, the receiver's break detection (status bit 7 stays 0) and the
// noise filter, the far end seeing the break of bit 6 (the transmitter
// just stops), hardware flow control from the device's side (CTS: the
// device is always ready), the joystick-port UART lines themselves, the
// UART error outputs the core leaves open.

const (
	uartRxSize   = 512
	uartTxSize   = 64
	uartNearFull = 384 // fifop.vhd o_full_near: 3/4
	// uartWaitPolls status reads in a row with nothing to receive and
	// nothing to send, after bytes went out, count as waiting for a reply
	uartWaitPolls = 8
	uartNever     = int64(1) << 62
)

// SerialDevice is the far end of a UART line. Times are emulated time
// since the machine was created.
type SerialDevice interface {
	// FromNext receives a byte the Next sent; at is when its stop bit ended.
	FromNext(b byte, at time.Duration)
	// ToNext returns the device's next byte if it has one to send at time
	// at (the line is free then); the byte then takes one frame to arrive.
	ToNext(at time.Duration) (byte, bool)
}

// SerialBaud is a SerialDevice with a fixed baud rate (0: any rate).
type SerialBaud interface {
	BaudRate() int
}

// SerialWaiter is a SerialDevice backed by something that runs in wall
// clock time (a host process). WaitReply is called when the Next has sent
// bytes and then polls the status port (8 reads in a row) with nothing
// received and nothing left to send: it may block a bounded time until
// the device has output, so that emulated time does not run ahead of the
// reply.
type SerialWaiter interface {
	WaitReply()
}

type uartChan struct {
	dev      SerialDevice
	lsb      uint16 // prescaler bits 13-0
	msb      byte   // prescaler bits 16-14
	frame    byte
	tx       []byte // Tx FIFO
	txBusy   bool
	txByte   byte
	txEnd    int64
	rx       []uint16 // Rx FIFO: bit 8 = received after an error
	hold     bool     // a received byte waits for room (rx_avail_d)
	holdV    uint16
	rxBusy   bool // a byte from the device is on the line
	rxByte   byte
	rxBad    bool // it arrives with a framing error (baud mismatch)
	rxEnd    int64
	rxFree   int64 // the line is free from this tick
	overflow bool
	framing  bool
	lvlRx    bool // interrupt source levels (edges raise interrupts)
	lvlTx    bool
	replied  bool // bytes were delivered since the last WaitReply
	polls    int  // status reads in a row with nothing to receive or send
}

type uartState struct {
	ch   [2]uartChan
	sel  int   // port $153B bit 6
	base int64 // tick of the current frame's start
	done int64 // tick up to which the lines have been run
}

// uartPowerOn sets both UARTs to their power-on state.
func (s *uartState) powerOn() {
	for i := range s.ch {
		d := s.ch[i].dev
		s.ch[i] = uartChan{dev: d, lsb: 243, frame: 0x18, lvlTx: true}
	}
	s.sel = 0
}

// AttachUART connects dev to UART n (0 or 1) as its far end; nil detaches
// (an idle line).
func (m *Machine) AttachUART(n int, dev SerialDevice) {
	m.uartAdvance(m.uartNow())
	m.uart.ch[n&1].dev = dev
}

// uartNow is the current tick: 8 per 3.5 MHz T-state of the raster.
func (m *Machine) uartNow() int64 {
	return m.uart.base + int64(m.CPU.Tstates)*8/int64(m.frameSpd)
}

// uartDur converts an absolute tick into emulated time.
func (m *Machine) uartDur(t int64) time.Duration {
	return time.Duration(float64(t) * 1e9 / (8 * m.timing.ClockHz))
}

// UARTTime is the emulated time since the machine was created, the clock
// SerialDevice calls are stamped with.
func (m *Machine) UARTTime() time.Duration { return m.uartDur(m.uartNow()) }

func (c *uartChan) prescaler() int64 {
	p := int64(c.msb)<<14 | int64(c.lsb)
	return max(p, 1)
}

// frameTicks is the length of one character on the line.
func (c *uartChan) frameTicks() int64 {
	bits := int64(1 + 5 + c.frame>>3&3 + 1)
	if c.frame&4 != 0 {
		bits++
	}
	if c.frame&1 != 0 {
		bits++
	}
	return bits * c.prescaler()
}

// UARTBaud returns UART n's programmed baud rate.
func (m *Machine) UARTBaud(n int) float64 {
	return 8 * m.timing.ClockHz / float64(m.uart.ch[n&1].prescaler())
}

// uartMismatch reports whether UART n runs at a rate its device does not.
func (m *Machine) uartMismatch(n int) bool {
	c := &m.uart.ch[n]
	b, ok := c.dev.(SerialBaud)
	if !ok || b.BaudRate() <= 0 {
		return false
	}
	want, got := float64(b.BaudRate()), m.UARTBaud(n)
	return got < want*0.95 || got > want*1.05
}

// uartConnected reports whether UART n's lines reach its device.
func (m *Machine) uartConnected(n int) bool {
	if j := m.Regs[0x0B]; j&0x80 != 0 && j&0x20 != 0 && int(j&1) == n {
		return false
	}
	return n == 0 || m.Regs[0xA0]&0x30 == 0x30
}

// uartNext is the tick of the next line event (a frame ending), or
// uartNever.
func (m *Machine) uartNext() int64 {
	t := uartNever
	for i := range m.uart.ch {
		c := &m.uart.ch[i]
		if c.txBusy {
			t = min(t, c.txEnd)
		}
		if c.rxBusy {
			t = min(t, c.rxEnd)
		}
	}
	return t
}

// uartAdvance runs both lines up to tick now.
func (m *Machine) uartAdvance(now int64) {
	if now < m.uart.done {
		return
	}
	for n := range m.uart.ch {
		m.uartRun(n, now)
	}
	m.uart.done = now
}

func (m *Machine) uartRun(n int, now int64) {
	c := &m.uart.ch[n]
	ask := c.dev != nil && c.frame&0x80 == 0
	from := m.uart.done // the device may have had its byte since the last run
	for {
		tT, rT := uartNever, uartNever
		if c.txBusy {
			tT = c.txEnd
		}
		if c.rxBusy {
			rT = c.rxEnd
		} else if ask && !(c.frame&0x20 != 0 && len(c.rx) >= uartRxSize-2) {
			rT = max(c.rxFree, from)
		}
		t := min(tT, rT)
		if t > now {
			return
		}
		switch {
		case tT <= rT:
			c.txBusy = false
			if c.dev != nil && m.uartConnected(n) && !m.uartMismatch(n) {
				c.dev.FromNext(c.txByte, m.uartDur(tT))
				c.replied = true
				if !c.rxBusy && c.frame&0x80 == 0 { // it may answer from now on
					ask, from = true, max(from, tT)
				}
			}
			m.uartTxStart(n, tT)
			m.uartLevels(n, tT)
		case c.rxBusy:
			c.rxBusy, c.rxFree = false, rT
			if m.uartConnected(n) && c.frame&0x80 == 0 {
				m.uartReceive(n, c.rxByte, c.rxBad)
				m.uartLevels(n, rT)
			}
		default:
			b, ok := c.dev.ToNext(m.uartDur(rT))
			if !ok {
				ask = false
				continue
			}
			c.rxBusy, c.rxByte, c.rxEnd = true, b, rT+c.frameTicks()
			c.rxBad = m.uartMismatch(n)
			if c.rxBad {
				c.rxByte = 0xFF ^ b>>1 // UNVERIFIED: what a receiver at the wrong rate assembles
			}
		}
	}
}

// uartReceive stores a received byte (uart.vhd rx_avail_d and the FIFO).
func (m *Machine) uartReceive(n int, b byte, bad bool) {
	c := &m.uart.ch[n]
	if bad {
		c.framing = true
	}
	if c.hold {
		c.overflow = true
		return
	}
	v := uint16(b)
	if c.overflow || c.framing {
		v |= 0x100
	}
	if len(c.rx) < uartRxSize {
		c.rx = append(c.rx, v)
	} else {
		c.hold, c.holdV = true, v
	}
}

// uartTxStart starts the next byte from the Tx FIFO at tick t if the
// transmitter is idle.
func (m *Machine) uartTxStart(n int, t int64) {
	c := &m.uart.ch[n]
	if c.txBusy || len(c.tx) == 0 || c.frame&0xC0 != 0 {
		return
	}
	c.txBusy, c.txByte, c.txEnd = true, c.tx[0], t+c.frameTicks()
	c.tx = c.tx[1:]
}

// uartLevels updates the interrupt sources of UART n at tick t.
func (m *Machine) uartLevels(n int, t int64) {
	c := &m.uart.ch[n]
	en := m.Regs[0xC6] >> (4 * n) & 7
	rx := len(c.rx) >= uartNearFull || len(c.rx) > 0 && en&2 == 0
	tx := len(c.tx) == 0
	if rx && !c.lvlRx {
		m.uartInt(1+n, en&3 != 0, t)
	}
	if tx && !c.lvlTx {
		m.uartInt(12+n, en&4 != 0, t)
	}
	c.lvlRx, c.lvlTx = rx, tx
}

// uartInt is a rising edge of interrupt source dev at tick t.
func (m *Machine) uartInt(dev int, enabled bool, t int64) {
	if !enabled {
		m.im2.status |= 1 << dev
		return
	}
	ft := int((t - m.uart.base) / 8)
	m.intSource(dev, max(0, min(ft, m.frameBaseT()-1)))
}

// uartReset is the soft reset (and power-on with hard).
func (m *Machine) uartReset(hard bool) {
	if hard {
		m.uart.powerOn()
		return
	}
	m.uart.sel = 0
	for n := range m.uart.ch {
		m.uartFlush(n)
	}
}

// uartFlush empties UART n's FIFOs and idles its state machines (frame
// bit 7, soft reset). A byte being received is lost but keeps the line.
func (m *Machine) uartFlush(n int) {
	c := &m.uart.ch[n]
	c.tx, c.rx = nil, nil
	c.txBusy, c.hold, c.overflow, c.framing = false, false, false, false
	if c.rxBusy {
		c.rxBusy, c.rxFree = false, c.rxEnd
	}
	c.lvlRx, c.lvlTx = false, true
}

// uartIn reads UART port a.
func (m *Machine) uartIn(a uint16) byte {
	m.uartAdvance(m.uartNow())
	n := m.uart.sel
	c := &m.uart.ch[n]
	switch a >> 8 & 3 {
	case 0: // $143B Rx
		if len(c.rx) == 0 {
			return 0
		}
		v := c.rx[0]
		c.rx = c.rx[1:]
		if c.hold {
			c.rx = append(c.rx, c.holdV)
			c.hold = false
		}
		m.uartLevels(n, m.uart.done)
		return byte(v)
	case 1: // $153B select
		return byte(n)<<6 | c.msb
	case 2: // $163B frame
		return c.frame
	}
	// $133B status
	if len(c.rx) == 0 && !c.rxBusy && !c.txBusy && len(c.tx) == 0 && c.replied {
		// a program polling for an answer (not one status read before
		// sending): let a wall-clock device catch up
		if c.polls++; c.polls >= uartWaitPolls {
			c.replied, c.polls = false, 0
			if w, ok := c.dev.(SerialWaiter); ok {
				w.WaitReply()
				m.uartRun(n, m.uart.done) // ask the device again now
			}
		}
	}
	var v byte
	if c.framing {
		v |= 0x40
	}
	if len(c.rx) > 0 && c.rx[0]&0x100 != 0 {
		v |= 0x20
	}
	if len(c.tx) == 0 && !c.txBusy && c.frame&0xC0 == 0 {
		v |= 0x10
	}
	if len(c.rx) >= uartNearFull {
		v |= 0x08
	}
	if c.overflow {
		v |= 0x04
	}
	if len(c.tx) >= uartTxSize {
		v |= 0x02
	}
	if len(c.rx) > 0 {
		v |= 0x01
	}
	c.framing, c.overflow = false, false
	return v
}

// uartOut writes UART port a.
func (m *Machine) uartOut(a uint16, v byte) {
	now := m.uartNow()
	m.uartAdvance(now)
	now = m.uart.done
	n := m.uart.sel
	c := &m.uart.ch[n]
	switch a >> 8 & 3 {
	case 0: // $143B prescaler bits 13-0
		if v&0x80 == 0 {
			c.lsb = c.lsb&^0x7F | uint16(v&0x7F)
		} else {
			c.lsb = c.lsb&0x7F | uint16(v&0x7F)<<7
		}
	case 1: // $153B select, prescaler bits 16-14
		m.uart.sel = int(v >> 6 & 1)
		if v&0x10 != 0 {
			m.uart.ch[m.uart.sel].msb = v & 7
		}
	case 2: // $163B frame
		c.frame = v
		if v&0x80 != 0 {
			m.uartFlush(n)
		}
		m.uartTxStart(n, now)
		m.uartLevels(n, now)
	default: // $133B Tx
		if c.frame&0x80 != 0 || len(c.tx) >= uartTxSize {
			return
		}
		c.tx = append(c.tx, v)
		c.polls = 0
		m.uartLevels(n, now) // the FIFO is not empty for a moment: a Tx empty edge follows
		m.uartTxStart(n, now)
		m.uartLevels(n, now)
	}
}

// uartFrameEnd runs the lines to the end of the frame and moves the frame
// base on by one frame (finishFrame).
func (m *Machine) uartFrameEnd() {
	end := m.uart.base + int64(m.frameT/m.frameSpd)*8
	m.uartAdvance(end)
	m.uart.base = end
}

// isUARTPort reports whether a is one of the UART ports $133B-$163B
// (zxnext.vhd port_uart).
func isUARTPort(a uint16) bool {
	if a&0xFF != 0x3B || a>>11 != 2 {
		return false
	}
	a10, a9, a8 := a>>10&1, a>>9&1, a>>8&1
	return a10^(a9&a8) == 1
}

// UARTStats returns the bytes UART n's Rx and Tx FIFOs hold.
func (m *Machine) UARTStats(n int) (rx, tx int) {
	c := &m.uart.ch[n&1]
	return len(c.rx), len(c.tx)
}
