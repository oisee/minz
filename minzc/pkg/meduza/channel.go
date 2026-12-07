package meduza

import "fmt"

// Port map (draft, docs/meduza/HANDOFF.md 3.1). Only the low address byte is
// decoded and every port is odd: the Spectrum ULA answers any even port.
// The high byte is ignored, so OTIR/INIR (which put the falling B on A8-A15)
// keep the whole block on the channel chosen by SELECT.
const (
	PortID     = 0xE1 // read: CPU ID
	PortSelect = 0xE3 // read/write: channel number for DATA, STATUS, CMD
	PortData   = 0xE5 // write: stage a byte; read: next byte of the received element
	PortStatus = 0xE7 // read: status of the selected channel for this CPU
	PortCmd    = 0xE9 // write: command on the selected channel
	PortMask   = 0xEB // read/write: interrupt event mask
	PortPend   = 0xED // read: pending events (unmasked); write: ACK (reserved)
	PortDMA    = 0xEF // reserved for MP6: reads $FF, writes ignored
)

// STATUS bits, and the event bits of MASK and PENDING.
const (
	StRxReady = 1 << 0 // the selected channel has a committed element for this CPU
	StTxFree  = 1 << 1 // this CPU may commit an element on the selected channel
	StClosed  = 1 << 2 // the sender closed the channel
	StErr     = 1 << 7 // sticky protocol error of this CPU (cleared by CMD ABORT)
)

// CMD values.
const (
	CmdCommit = 1 // publish the staged bytes as one element
	CmdClose  = 2 // sender: no more elements
	CmdWait   = 3 // reserved (MP3); no effect
	CmdAbort  = 4 // drop the staged bytes and clear the error bit
)

const (
	NumChannels = 256
	MaxElem     = 256 // bytes in one element
	vectorBase  = 0xF0
)

// intVector is the IM 2 vector the device puts on the bus for the lowest
// pending event bit b: $F0 + 2b (draft; the table entry is at I*256 + vector).
func intVector(src byte) byte {
	b := byte(0)
	for src != 0 && src&1 == 0 {
		src >>= 1
		b++
	}
	return vectorBase + 2*b
}

// Channel is a single-producer single-consumer link with one element slot.
//
// The slot gives both disciplines with the same hardware: a rendezvous send
// is COMMIT, then wait for TX_FREE (the receiver has taken the element); a
// depth-1 buffered send is wait for TX_FREE, then COMMIT. The receiver
// takes an element by reading all of its bytes from DATA.
type Channel struct {
	From, To int

	slot    []byte // the committed element (nil when empty)
	rd      int    // bytes of slot already read
	commitT int    // T-state of the COMMIT that filled the slot
	freeT   int    // T-state at which the slot was last emptied
	closed  bool
	closeT  int

	Commits, Taken int // elements committed and taken
}

// Connect makes channel n a link from CPU from to CPU to.
func (m *Machine) Connect(n, from, to int) *Channel {
	if m.ch[n] != nil {
		panic(fmt.Sprintf("meduza: channel %d connected twice", n))
	}
	ch := &Channel{From: from, To: to}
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

func (ch *Channel) txFree(c *CPU, now int) bool {
	return ch.From == c.ID && ch.slot == nil && ch.freeT <= now && !ch.closed
}

func (ch *Channel) closedAt(now int) bool { return ch.closed && ch.closeT <= now }

func (m *Machine) status(c *CPU, ch *Channel, now int) byte {
	var s byte
	if c.err {
		s |= StErr
	}
	if ch == nil {
		return s
	}
	if ch.rxReady(c, now) {
		s |= StRxReady
	}
	if ch.txFree(c, now) {
		s |= StTxFree
	}
	if ch.closedAt(now) && (ch.To == c.ID || ch.From == c.ID) {
		s |= StClosed
	}
	return s
}

// events are the event bits of CPU c over all its channels at time now.
func (m *Machine) events(c *CPU, now int) byte {
	var e byte
	for _, ch := range m.used {
		if ch.rxReady(c, now) {
			e |= StRxReady
		}
		if ch.txFree(c, now) {
			e |= StTxFree
		}
		if ch.To == c.ID && ch.closedAt(now) {
			e |= StClosed
		}
	}
	return e
}

// intLine is CPU c's INT input: a level, held while a masked event holds.
func (m *Machine) intLine(c *CPU, now int) byte { return m.events(c, now) & c.mask }

func (m *Machine) fail(c *CPU, now int, format string, a ...any) {
	c.err = true
	m.Errors = append(m.Errors, fmt.Sprintf("t=%d cpu%d pc=%04X: ", now, c.ID, c.pc)+fmt.Sprintf(format, a...))
}

func (m *Machine) in(c *CPU, a uint16) byte {
	now := c.Time()
	p := byte(a)
	v := byte(0xFF)
	ch := m.ch[c.sel]
	switch p {
	case PortID:
		v = byte(c.ID)
	case PortSelect:
		v = c.sel
	case PortStatus:
		v = m.status(c, ch, now)
	case PortMask:
		v = c.mask
	case PortPend:
		v = m.events(c, now)
	case PortData:
		if ch == nil || !ch.rxReady(c, now) {
			m.fail(c, now, "DATA read on channel %d with no element", c.sel)
			break
		}
		v = ch.slot[ch.rd]
		ch.rd++
		if ch.rd == len(ch.slot) {
			ch.slot, ch.rd, ch.freeT = nil, 0, now
			ch.Taken++
		}
	default:
		return 0xFF // not a Meduza port: not traced
	}
	m.event(now, c, c.pc, OpIn, p, v)
	return v
}

func (m *Machine) out(c *CPU, a uint16, v byte) {
	now := c.Time()
	p := byte(a)
	switch p {
	case PortSelect, PortData, PortCmd, PortMask, PortPend, PortDMA, PortID, PortStatus:
	default:
		return
	}
	m.event(now, c, c.pc, OpOut, p, v)
	ch := m.ch[c.sel]
	switch p {
	case PortSelect:
		c.sel = v
	case PortMask:
		c.mask = v
	case PortData:
		if ch == nil || ch.From != c.ID {
			m.fail(c, now, "DATA write on channel %d, not its sender", c.sel)
			return
		}
		if len(c.tx[c.sel]) >= MaxElem {
			m.fail(c, now, "element on channel %d longer than %d bytes", c.sel, MaxElem)
			return
		}
		c.tx[c.sel] = append(c.tx[c.sel], v)
	case PortCmd:
		m.cmd(c, ch, v, now)
	}
}

func (m *Machine) cmd(c *CPU, ch *Channel, v byte, now int) {
	n := c.sel
	switch v {
	case CmdCommit:
		switch {
		case ch == nil || ch.From != c.ID:
			m.fail(c, now, "COMMIT on channel %d, not its sender", n)
		case ch.closed:
			m.fail(c, now, "COMMIT on closed channel %d", n)
		case !ch.txFree(c, now):
			m.fail(c, now, "COMMIT on channel %d while its slot is full", n)
		case len(c.tx[n]) == 0:
			m.fail(c, now, "empty COMMIT on channel %d", n)
		default:
			ch.slot, ch.rd, ch.commitT = c.tx[n], 0, now
			c.tx[n] = nil
			ch.Commits++
		}
	case CmdClose:
		if ch == nil || ch.From != c.ID {
			m.fail(c, now, "CLOSE on channel %d, not its sender", n)
			return
		}
		if !ch.closed {
			ch.closed, ch.closeT = true, now
		}
	case CmdAbort:
		c.tx[n] = nil
		c.err = false
	case CmdWait:
	default:
		m.fail(c, now, "unknown command %d", v)
	}
}
