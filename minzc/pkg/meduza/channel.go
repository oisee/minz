package meduza

import "fmt"

// Port map (draft, ADR 0059). Every port is odd: the Spectrum ULA answers
// any even port. By default only the low address byte is decoded and the
// high byte is ignored, so OTIR/INIR (which put the falling B on A8-A15)
// keep the whole block on the object chosen by SELECT. The high-byte
// decoding is a property of the CPU kind (Options.PortHighMask), not of the
// channel contract: an eZ80 keeps $0000-$00FF for its own peripherals.
const (
	PortID     = 0xE1 // read: CPU ID ($FF: no Meduza, or not enabled yet)
	PortCtl    = 0xE1 // write: CtlExit, CtlEnable
	PortSelect = 0xE3 // read/write: channel ($00-$EF), barrier ($F0-$F7), timer ($F8), interrupt control ($FA) or SelSignal
	PortData   = 0xE5 // write: stage a byte; read: next byte of the received element
	PortStatus = 0xE7 // read: status of the selected object for this CPU
	PortCmd    = 0xE9 // write: command on the selected object; read: RX source channel
	PortMask   = 0xEB // read/write: interrupt event mask
	PortPend   = 0xED // read: pending events (unmasked); write: ACK, 1 clears a latched edge
	PortDMA    = 0xEF // reserved for MP6: reads $FF, writes ignored
)

// Control values written to PortCtl.
const (
	CtlExit   = 0x01 // this CPU has finished
	CtlEnable = 0xA5 // CPU 0 in compatibility mode: make Meduza visible
)

// STATUS bits. Bits 0-2 are also event bits (MASK, PENDING).
const (
	StRxReady   = 1 << 0 // channel: a committed element for this CPU
	StTxFree    = 1 << 1 // channel: this CPU may commit an element
	StClosed    = 1 << 2 // channel: the sender closed it
	StDelivered = 1 << 3 // channel, sender: the slot is empty (the last element was taken)
	StBarWait   = 1 << 4 // barrier: this CPU arrived and the generation is not complete
	StMore      = 1 << 5 // channel, receiver: the element was read in part (at least one byte read, at least one left)
	StUnread    = 1 << 6 // channel, receiver: the element has bytes not read yet (tells LEN 0 = 256 from LEN 0 = none left)
	StErr       = 1 << 7 // a protocol error of this CPU on the selected object, sticky until ABORT (see Machine.fail)
)

// CMD values.
const (
	CmdCommit = 1    // channel, sender: publish the staged bytes as one element; signal: send
	CmdClose  = 2    // channel, sender: no more elements
	CmdWait   = 3    // reserved; no effect
	CmdAbort  = 4    // drop the selected object's staged bytes, rewind a partial read, clear its error bit
	CmdTake   = 5    // channel, receiver: release the element in the slot
	CmdArrive = 6    // barrier: arrive in the current generation
	CmdLen    = 7    // channel, receiver: the next DATA read returns the unread length (256 reads as 0)
	CmdArm    = 0x10 // channel: $10|bits arms which levels (EvRx, EvTxFree, EvClosed) it raises on INT
)

// NumBarriers barriers follow SelBarrier.
const (
	NumChannels = 0xF0 // SELECT $00-$EF
	SelBarrier  = 0xF0 // SELECT $F0-$F7: barriers 0-7
	SelSignal   = 0xFF // SELECT $FF: signal (events.go)
	MaxElem     = 256  // bytes in one element
)

// Channel is a single-producer single-consumer link with one element slot.
//
// The slot gives both disciplines with the same hardware: a rendezvous send
// is COMMIT, then wait for TX_FREE (the receiver has taken the element); a
// depth-1 buffered send is wait for TX_FREE, then COMMIT. The receiver reads
// the element's bytes from DATA and releases it with CMD TAKE; reading does
// not release it, so a partial read keeps the sender waiting.
type Channel struct {
	N        int // channel number (SELECT)
	From, To int
	// Width, when not 0, is the element size: a COMMIT of any other number
	// of bytes is an error and drops the staged bytes.
	Width int
	// AutoTake releases the element when its last byte is read, without
	// CMD TAKE (an optimisation flag; TAKE is the default).
	AutoTake bool

	slot    []byte // the committed element (nil when empty)
	rd      int    // bytes of slot already read
	commitT int    // T-state of the COMMIT that filled the slot
	freeT   int    // T-state at which the slot was last emptied
	closed  bool
	closeT  int

	Commits, Taken int // elements committed and taken
}

// Connect makes channel n (0 to NumChannels-1) a link from CPU from to CPU
// to. It panics on a number or CPU id out of range, or a channel connected
// twice.
func (m *Machine) Connect(n, from, to int) *Channel {
	switch {
	case n < 0 || n >= NumChannels:
		panic(fmt.Sprintf("meduza: channel %d out of range 0-%d", n, NumChannels-1))
	case from < 0 || from >= len(m.CPUs) || to < 0 || to >= len(m.CPUs):
		panic(fmt.Sprintf("meduza: channel %d from cpu%d to cpu%d: no such CPU", n, from, to))
	}
	if m.ch[n] != nil {
		panic(fmt.Sprintf("meduza: channel %d connected twice", n))
	}
	ch := &Channel{N: n, From: from, To: to}
	m.ch[n] = ch
	m.used = m.used[:0]
	for _, c := range m.ch {
		if c != nil {
			m.used = append(m.used, c)
		}
	}
	return ch
}

// Channel returns channel n or nil.
func (m *Machine) Channel(n int) *Channel { return m.ch[n] }

// Each view below is the channel as CPU c sees it at T-state now: a change
// stamped later than now is not visible yet.

func (ch *Channel) rxReady(c *CPU, now int) bool {
	return ch.To == c.ID && ch.slot != nil && ch.commitT <= now
}

func (ch *Channel) empty(now int) bool { return ch.slot == nil && ch.freeT <= now }

func (ch *Channel) txFree(c *CPU, now int) bool {
	return ch.From == c.ID && ch.empty(now) && !ch.closed
}

func (ch *Channel) closedAt(now int) bool { return ch.closed && ch.closeT <= now }

func (ch *Channel) status(c *CPU, now int) byte {
	var s byte
	if ch.rxReady(c, now) {
		s |= StRxReady
	}
	if ch.txFree(c, now) {
		s |= StTxFree
	}
	if ch.closedAt(now) && (ch.To == c.ID || ch.From == c.ID) {
		s |= StClosed
	}
	if ch.From == c.ID && ch.empty(now) {
		s |= StDelivered
	}
	if ch.rxReady(c, now) && ch.rd > 0 && ch.rd < len(ch.slot) {
		s |= StMore
	}
	if ch.rxReady(c, now) && ch.rd < len(ch.slot) {
		s |= StUnread
	}
	return s
}

func (ch *Channel) take(now int) {
	ch.slot, ch.rd, ch.freeT = nil, 0, now
	ch.Taken++
}

// fail records a protocol error of CPU c on the selected object. ERR is
// sticky: only ABORT on that object (or Start) clears it, and until then
// the object refuses c's operations (refused). Every new error raises the
// EV_ERR edge on c.
func (m *Machine) fail(c *CPU, now int, format string, a ...any) {
	c.err[c.sel] = true
	m.raise(c, EvErr, now)
	m.Errors = append(m.Errors, fmt.Sprintf("t=%d cpu%d pc=%04X: ", now, c.ID, c.pc)+fmt.Sprintf(format, a...))
}

// refused reports, and counts, an operation of c on an object whose ERR is
// set (fail-stop): it has no effect and logs no new error.
func (m *Machine) refused(c *CPU) bool {
	if !c.err[c.sel] {
		return false
	}
	m.Refused++
	return true
}

// isPort reports whether address a is a Meduza port: the low byte names it
// and the high byte matches portHigh under portHighMask.
func (m *Machine) isPort(a uint16) bool {
	p := byte(a)
	if (byte(a>>8)^m.portHigh)&m.portHighMask != 0 {
		return false
	}
	return p >= 0xE1 && p <= 0xEF && p&1 == 1
}

// arbitrate is the router's wait in permutation mode, in master-clock ticks.
func (m *Machine) arbitrate(c *CPU) {
	if m.rng != nil && m.maxD > 0 {
		c.Core.Stall(m.rng.intn(m.maxD + 1))
	}
}

func (m *Machine) in(c *CPU, a uint16) byte {
	p := byte(a)
	if !m.isPort(a) || !m.enabled {
		return 0xFF
	}
	m.arbitrate(c)
	now := c.Time()
	v := byte(0xFF)
	switch p {
	case PortID:
		v = byte(c.ID)
	case PortSelect:
		v = c.sel
	case PortStatus:
		v = m.status(c, now)
	case PortMask:
		v = c.mask
	case PortPend:
		v = m.events(c, now)
	case PortCmd:
		v = m.rxSource(c, now)
	case PortData:
		v = m.readData(c, m.channel(c), now)
	}
	m.event(now, c, c.pc, OpIn, p, v)
	return v
}

func (m *Machine) readData(c *CPU, ch *Channel, now int) byte {
	if m.refused(c) { // sticky ERR: barrier reads too (ADR 0059 §2)
		return 0xFF
	}
	if b := m.barrier(c); b != nil {
		return b.seenGen(now)
	}
	if c.sel == SelIntCtl {
		return m.intCtl
	}
	if c.sel == SelTimer {
		return m.timerRead(c, now)
	}
	if ch == nil || !ch.rxReady(c, now) {
		m.fail(c, now, "DATA read on %02X with no element", c.sel)
		return 0xFF
	}
	if c.lenQ[c.sel] { // CMD LEN: this read is the unread length
		c.lenQ[c.sel] = false
		return byte(len(ch.slot) - ch.rd)
	}
	if ch.rd == len(ch.slot) {
		m.fail(c, now, "DATA read past the element on channel %d", c.sel)
		return 0xFF
	}
	v := ch.slot[ch.rd]
	ch.rd++
	if ch.AutoTake && ch.rd == len(ch.slot) {
		ch.take(now)
	}
	return v
}

// channel is the channel SELECT names, or nil. SELECT and STATUS of an
// unconnected channel are not errors (STATUS reads 0, plus its ERR); DATA
// and commands on it are.
func (m *Machine) channel(c *CPU) *Channel {
	if int(c.sel) < NumChannels {
		return m.ch[c.sel]
	}
	return nil
}

func (m *Machine) status(c *CPU, now int) byte {
	var s byte
	if c.err[c.sel] {
		s |= StErr
	}
	if ch := m.channel(c); ch != nil {
		s |= ch.status(c, now)
	} else if b := m.barrier(c); b != nil {
		s |= b.status(c, now)
	} else if c.sel == SelTimer {
		s |= m.timerStatus(c, now)
	}
	return s
}

// rxSource is read from $E9: the lowest channel raising the highest-priority
// armed level on c's INT (RX, then TX_FREE, then CLOSED: the vector order),
// or $FF. It names the channel behind the vector the CPU took.
func (m *Machine) rxSource(c *CPU, now int) byte {
	for _, level := range []byte{EvRx, EvTxFree, EvClosed} {
		for _, ch := range m.used {
			if c.interest[ch.N]&level == 0 {
				continue
			}
			if level == EvRx && ch.rxReady(c, now) || level == EvTxFree && ch.txFree(c, now) ||
				level == EvClosed && ch.To == c.ID && ch.closedAt(now) {
				return byte(ch.N)
			}
		}
	}
	return 0xFF
}

func (m *Machine) out(c *CPU, a uint16, v byte) {
	p := byte(a)
	if !m.isPort(a) {
		return
	}
	if !m.enabled {
		if p == PortCtl && v == CtlEnable && c.ID == 0 {
			m.enabled = true
			m.event(c.Time(), c, c.pc, OpOut, p, v)
		}
		return
	}
	m.arbitrate(c)
	now := c.Time()
	m.event(now, c, c.pc, OpOut, p, v)
	switch p {
	case PortCtl:
		if v == CtlExit {
			c.exited = true
			m.event(now, c, c.pc, OpDone, 0, 0)
		}
	case PortSelect:
		c.sel = v
	case PortMask:
		c.mask = v
	case PortPend:
		m.ack(c, v, now)
	case PortData:
		m.writeData(c, v, now)
	case PortCmd:
		m.cmd(c, v, now)
	}
}

// writeData stages a byte. A byte past the limit is an error; the first one
// is kept as a mark that poisons the staged element, so the COMMIT that
// follows drops it instead of publishing a truncated element.
func (m *Machine) writeData(c *CPU, v byte, now int) {
	if m.refused(c) {
		return
	}
	if c.sel == SelIntCtl {
		if c.ID != 0 {
			m.fail(c, now, "interrupt control written by cpu%d (CPU 0 only)", c.ID)
			return
		}
		m.intCtl = v
		return
	}
	if c.sel == SelTimer {
		m.timerWrite(c, v, now)
		return
	}
	if c.sel == SelSignal {
		if len(c.sig) >= 2 {
			m.fail(c, now, "signal element longer than 2 bytes")
			if len(c.sig) == 2 {
				c.sig = append(c.sig, v)
			}
			return
		}
		c.sig = append(c.sig, v)
		return
	}
	ch := m.channel(c)
	if ch == nil || ch.From != c.ID {
		m.fail(c, now, "DATA write on %02X, not a channel this CPU sends on", c.sel)
		return
	}
	if len(c.tx[c.sel]) >= MaxElem {
		m.fail(c, now, "element on channel %d longer than %d bytes", c.sel, MaxElem)
		if len(c.tx[c.sel]) == MaxElem {
			c.tx[c.sel] = append(c.tx[c.sel], v)
		}
		return
	}
	c.tx[c.sel] = append(c.tx[c.sel], v)
}

func (m *Machine) cmd(c *CPU, v byte, now int) {
	switch v {
	case CmdAbort:
		if int(c.sel) < NumChannels {
			c.tx[c.sel] = nil
			// the receiver gives up a partial read: the element stays and
			// is read again from its first byte
			if ch := m.ch[c.sel]; ch != nil && ch.rxReady(c, now) {
				ch.rd = 0
			}
		}
		if c.sel == SelSignal {
			c.sig = nil
		}
		if c.sel == SelTimer {
			c.tmr.stage = nil
		}
		c.err[c.sel] = false
		if int(c.sel) < NumChannels {
			c.lenQ[c.sel] = false
		}
		return
	case CmdWait:
		return
	}
	if m.refused(c) {
		return
	}
	if c.sel == SelTimer {
		m.timerCmd(c, v, now)
		return
	}
	if b := m.barrier(c); b != nil {
		if v != CmdArrive {
			m.fail(c, now, "command %d on barrier %d", v, c.sel-SelBarrier)
			return
		}
		m.arrive(c, b, now)
		return
	}
	if c.sel == SelSignal {
		if v != CmdCommit {
			m.fail(c, now, "command %d on the signal", v)
			return
		}
		m.signal(c, now)
		return
	}
	n := c.sel
	if v&^7 == CmdArm && int(n) < NumChannels {
		// interest is the CPU's own setting per channel number, so it may
		// be set before the channel is connected (or for all numbers)
		c.interest[n] = v & 7
		return
	}
	ch := m.channel(c)
	if ch == nil {
		m.fail(c, now, "command %d on unconnected %02X", v, n)
		return
	}
	switch v {
	case CmdCommit:
		staged := c.tx[n]
		c.tx[n] = nil
		switch {
		case ch.From != c.ID:
			m.fail(c, now, "COMMIT on channel %d, not its sender", n)
		case ch.closed:
			m.fail(c, now, "COMMIT on closed channel %d", n)
		case !ch.txFree(c, now):
			m.fail(c, now, "COMMIT on channel %d while its slot is full", n)
		case len(staged) == 0:
			m.fail(c, now, "empty COMMIT on channel %d", n)
		case len(staged) > MaxElem:
			m.fail(c, now, "COMMIT of an over-long element on channel %d", n)
		case ch.Width != 0 && len(staged) != ch.Width:
			m.fail(c, now, "COMMIT of %d bytes on channel %d of width %d", len(staged), n, ch.Width)
		default:
			ch.slot, ch.rd, ch.commitT = staged, 0, now
			ch.Commits++
		}
	case CmdLen:
		if ch.To != c.ID || !ch.rxReady(c, now) {
			m.fail(c, now, "LEN on channel %d with no element for this CPU", n)
			return
		}
		c.lenQ[n] = true
	case CmdTake:
		c.lenQ[n] = false
		if !ch.rxReady(c, now) {
			m.fail(c, now, "TAKE on channel %d with no element", n)
			return
		}
		ch.take(now)
	case CmdClose:
		if ch.From != c.ID {
			m.fail(c, now, "CLOSE on channel %d, not its sender", n)
			return
		}
		if !ch.closed {
			ch.closed, ch.closeT = true, now
		}
		c.tx[n] = nil // staged bytes could never be published
	default:
		m.fail(c, now, "command %d on channel %d", v, n)
	}
}
