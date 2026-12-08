package meduza

import "fmt"

// Event bits (MASK, PENDING, the INT line). Levels follow channel state and
// cannot be acknowledged; edges are latched until ACKed.
const (
	EvRx      = StRxReady // level: some channel has an element for this CPU
	EvTxFree  = StTxFree  // level: some channel of this CPU may take an element
	EvClosed  = StClosed  // level: some channel to this CPU is closed
	EvBarrier = 1 << 4    // edge: a barrier this CPU belongs to completed a generation
	EvSignal  = 1 << 5    // edge: another CPU signalled this one
	EvErr     = 1 << 6    // edge: a new protocol error of this CPU (any object)

	edgeBits = EvTimer | EvBarrier | EvSignal | EvErr
)

// The IM 2 vector is $F0 + 2b for the lowest set bit b of INT: bit 0 (RX)
// has the highest priority. The table entry is at I*256 + vector.
const vectorBase = 0xF0

func intVector(src byte) byte {
	if src == 0 {
		return 0xFF // no Meduza source: the floating bus
	}
	b := byte(0)
	for src != 0 && src&1 == 0 {
		src >>= 1
		b++
	}
	return vectorBase + 2*b
}

// latch holds the stamps of the sets of one edge event not yet ACKed. It
// is a function of time, not of the order in which CPUs are stepped: a set
// that a lagging CPU makes with a stamp before an ACK already processed is
// covered by that ACK, as it would be on hardware.
type latch struct {
	sets  []int
	acked int // stamp of the latest ACK (sets stamped before it are cleared)
}

func (l *latch) set(t int) {
	if t < l.acked {
		return
	}
	l.sets = append(l.sets, t)
}

func (l *latch) visible(now int) bool {
	for _, t := range l.sets {
		if t <= now {
			return true
		}
	}
	return false
}

// ack clears the sets stamped before now. A set stamped at now or later
// survives: when a set and a clear meet, the set wins.
func (l *latch) ack(now int) {
	l.acked = max(l.acked, now)
	k := l.sets[:0]
	for _, t := range l.sets {
		if t >= now {
			k = append(k, t)
		}
	}
	l.sets = k
}

// levels are CPU c's level event bits at time now over its channels; with
// armed set, only the levels each channel is armed for (CmdArm) count.
func (m *Machine) levels(c *CPU, now int, armed bool) byte {
	var e byte
	for _, ch := range m.used {
		in := byte(EvRx | EvTxFree | EvClosed)
		if armed {
			in = c.interest[ch.N]
		}
		if in&EvRx != 0 && ch.rxReady(c, now) {
			e |= EvRx
		}
		if in&EvTxFree != 0 && ch.txFree(c, now) {
			e |= EvTxFree
		}
		if in&EvClosed != 0 && ch.To == c.ID && ch.closedAt(now) {
			e |= EvClosed
		}
	}
	return e
}

func (m *Machine) latched(c *CPU, now int) byte {
	var e byte
	for b := range c.latch {
		if c.latch[b].visible(now) {
			e |= 1 << b
		}
	}
	if m.timerPending(c, now) {
		e |= EvTimer
	}
	return e
}

// events are CPU c's pending event bits at time now (PENDING): every
// channel's live levels, and its visible latched edges.
func (m *Machine) events(c *CPU, now int) byte {
	if !m.enabled {
		return 0
	}
	return m.levels(c, now, false) | m.latched(c, now)
}

// intLine is CPU c's INT input: the eligible pending events & MASK. A
// channel's levels are eligible only for what it is armed for (all by
// default); MASK hides, never loses.
func (m *Machine) intLine(c *CPU, now int) byte {
	if !m.enabled {
		return 0
	}
	return (m.levels(c, now, true) | m.latched(c, now)) & c.mask
}

// ack is a write to PortPend: each 1 bit clears that latched edge.
func (m *Machine) ack(c *CPU, v byte, now int) {
	for b := range c.latch {
		if v&edgeBits&(1<<b) != 0 {
			c.latch[b].ack(now)
		}
	}
}

func (m *Machine) raise(c *CPU, bits byte, now int) {
	for b := range c.latch {
		if bits&(1<<b) != 0 {
			c.latch[b].set(now)
		}
	}
}

// ---- barriers ----

const NumBarriers = 8

// Barrier synchronises a fixed set of CPUs. Each member arrives once per
// generation; when the last one arrives the generation completes, every
// member gets the EvBarrier edge, and the next generation starts.
type Barrier struct {
	members uint16
	arrived uint16
	lastT   int  // latest arrival stamp in the current generation
	gen     byte // generations completed (mod 256)
	genT    int  // T-state of the last completion

	Completed int
}

// Barrier sets up barrier k (0 to NumBarriers-1) with the given member
// CPUs. It panics on a number out of range, no members, or a member that is
// not a CPU of the machine (ids above 15 do not fit the member set).
func (m *Machine) Barrier(k int, members ...int) *Barrier {
	if k < 0 || k >= NumBarriers {
		panic(fmt.Sprintf("meduza: barrier %d out of range 0-%d", k, NumBarriers-1))
	}
	if len(members) == 0 {
		panic(fmt.Sprintf("meduza: barrier %d without members", k))
	}
	b := &Barrier{}
	for _, n := range members {
		if n < 0 || n >= len(m.CPUs) || n > 15 {
			panic(fmt.Sprintf("meduza: barrier %d: member cpu%d is not a CPU of the machine (0-%d, at most 15)", k, n, len(m.CPUs)-1))
		}
		b.members |= 1 << n
	}
	m.bar[k] = b
	return b
}

func (m *Machine) barrier(c *CPU) *Barrier {
	if c.sel >= SelBarrier && c.sel < SelBarrier+NumBarriers {
		return m.bar[c.sel-SelBarrier]
	}
	return nil
}

// waiting: c arrived and has not yet seen the completion of that generation.
func (b *Barrier) waiting(c *CPU, now int) bool {
	bit := uint16(1) << c.ID
	return b.arrived&bit != 0 || b.members&bit != 0 && b.Completed > 0 && b.genT > now
}

func (b *Barrier) status(c *CPU, now int) byte {
	if b.waiting(c, now) {
		return StBarWait
	}
	return 0
}

// seenGen is the generation count as c sees it at now.
func (b *Barrier) seenGen(now int) byte {
	if b.genT > now {
		return b.gen - 1
	}
	return b.gen
}

func (m *Machine) arrive(c *CPU, b *Barrier, now int) {
	bit := uint16(1) << c.ID
	k := c.sel - SelBarrier
	switch {
	case b.members&bit == 0:
		m.fail(c, now, "arrival at barrier %d by a non-member", k)
		return
	case b.waiting(c, now):
		m.fail(c, now, "second arrival at barrier %d in generation %d", k, b.seenGen(now))
		return
	}
	if b.arrived == 0 || now > b.lastT {
		b.lastT = now
	}
	b.arrived |= bit
	if b.arrived != b.members {
		return
	}
	// The generation completes with its latest arrival, which need not be
	// the one the emulator processed last.
	b.arrived = 0
	b.gen++
	b.genT = b.lastT
	b.Completed++
	for _, o := range m.CPUs {
		if b.members&(1<<o.ID) != 0 {
			m.raise(o, EvBarrier, b.genT)
		}
	}
}

// ---- signals ----

// signal sends EvSignal to the CPUs in the staged mask (1 or 2 bytes,
// little endian: bit n = CPU n).
func (m *Machine) signal(c *CPU, now int) {
	staged := c.sig
	c.sig = nil
	switch {
	case len(staged) == 0:
		m.fail(c, now, "empty signal")
		return
	case len(staged) > 2:
		m.fail(c, now, "over-long signal dropped")
		return
	}
	mask := uint16(staged[0])
	if len(staged) > 1 {
		mask |= uint16(staged[1]) << 8
	}
	for _, o := range m.CPUs {
		if mask&(1<<o.ID) != 0 {
			m.raise(o, EvSignal, now)
		}
	}
}

func (b *Barrier) String() string {
	return fmt.Sprintf("barrier members %b arrived %b gen %d", b.members, b.arrived, b.gen)
}
