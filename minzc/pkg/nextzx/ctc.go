package nextzx

// The CTC: Z80 CTC counter/timer channels on ports $183B-$1F3B.
//
// Sources: ports.txt ("CTC", "0x183b - 0x1f3b") and the core's ctc.vhd,
// ctc_chan.vhd and zxnext.vhd ("CTC (COUNTER / TIMER CIRCUIT)", port_ctc,
// im2_int_req, the $C5 read-back), commit b047011d.
//
// Channels: the core instantiates ctc_mod with NUM_CTC => 4 (ports.txt:
// "temporarily reduced to four channels from eight"): ports $183B-$1B3B
// are channels 0-3. $1C3B-$1F3B are decoded (port_ctc: A15-11 = 00011,
// low byte $3B) but select no channel: reads return 0, writes do nothing,
// and CTC 4-7 never interrupt (ctc_zc_to(7 downto 4) = "0000").
//
// Clock: i_CLK_28, the 28 MHz system clock, also the video clock: 8 ticks
// per 3.5 MHz raster T-state at every CPU speed (zxnext_top_issue5.vhd
// derives CLK_CPU from CLK_28 / 8, 4, 2, 1 through the BUFGMUX tree), so
// one CPU T-state is 8 >> speed ticks: 8 at 3.5 MHz, 1 at 28 MHz. The
// model keeps CTC time in ticks from the frame start.
//
// Per channel (ctc_chan.vhd):
//   - a write while waiting for a time constant (S_RESET_TC, S_RUN_TC)
//     is the time constant; otherwise bit 0 = 1 is a control word and bit
//     0 = 0 a vector, which the core discards (o_vector_wr => open);
//   - control word: bit 7 interrupt enable, 6 counter mode, 5 prescaler
//     256 (else 16), 4 rising edge (else falling), 3 timer waits for a
//     trigger edge, 2 time constant follows, 1 soft reset (with bit 2 = 0
//     the channel stops in S_RESET; with bit 2 = 1 it waits for a time
//     constant), 0 = 1;
//   - after the time constant (S_TRIGGER) a timer with bit 3 waits for a
//     trigger edge; otherwise the channel runs from the next cycle. While
//     not running (reset_soft) the prescaler p_count is held at 0 and the
//     down counter at the time constant;
//   - timer: p_count counts every tick; the counter decrements when
//     p_count(3:0) = 1111 (prescaler 16) or p_count = 11111111 (256), so
//     ticks base+P-1, base+2P-1, ... where base is the first running tick;
//   - counter: decrements on each trigger edge;
//   - reaching zero (t_count_next = 0 while counting) is ZC/TO: the counter
//     reloads the time constant (0 = 256 steps); o_zc_to is ZC/TO delayed
//     one tick and lasts one tick;
//   - changing bit 4 with a control word counts as a trigger edge
//     (clk_edge_change);
//   - read-back is the down counter t_count.
//
// Chaining: i_clk_trg = ctc_zc_to(2 downto 0) & ctc_zc_to(3): channel n
// is triggered by channel n-1's o_zc_to, channel 0 by channel 3's. The
// edge detector compares with the trigger one tick before (clk_trg_d), so
// a rising edge is seen in the tick o_zc_to rises and a falling edge one
// tick later.
//
// Interrupts: ctc_zc_to is im2_int_req of devices 3-6 (im2.go): every
// ZC/TO sets the interrupt status; with the channel's interrupt enable
// (control word bit 7, also written by NextReg $C5 bits 3-0, read back
// there) it raises a hardware IM2 request, or in pulse mode ($C0 bit 0 = 0)
// the ordinary interrupt pulse (im2_peripheral.vhd o_pulse_en, EXCEPTION =
// 0: in hardware IM2 mode a CTC never pulses).
//
// Resolution: events are processed in time order with the raster events
// (raster.go catchUp) at the T-state of their tick; a port access acts at
// the tick of the end of its I/O cycle in the model, or at the last tick
// already processed if that is later (at most 7 ticks).
// UNVERIFIED: the core's i_reset (hard reset) is not modelled beyond
// New: loading a .nex leaves the CTC as it was.

const (
	ctcChannels = 4
	ctcNone     = 1 << 62

	ctcReset   = 0 // S_RESET
	ctcResetTC = 1 // S_RESET_TC
	ctcTrigger = 2 // S_TRIGGER
	ctcRun     = 3 // S_RUN
	ctcRunTC   = 4 // S_RUN_TC
)

type ctcChan struct {
	ctrl  byte // control_reg: control word bits 7-3 (bits 2-0 read 0)
	tc    byte // time_constant_reg
	state byte
	count byte // t_count (0: 256 steps to ZC/TO)
	base  int  // first running tick: p_count = 0 there
	cntT  int  // count holds for every tick up to cntT
	zcT   int  // timer: tick of the next ZC/TO (ctcNone otherwise)
	edgeT int  // tick of a pending trigger edge (ctcNone: none)
	fired int  // ZC/TO count, for the trace
}

type ctcState struct {
	ch   [ctcChannels]ctcChan
	next int // earliest pending event tick (ctcNone: no channel will act)
	done int // the last tick processed
}

func (s *ctcState) reset() {
	*s = ctcState{}
	for i := range s.ch {
		s.ch[i].zcT, s.ch[i].edgeT = ctcNone, ctcNone
	}
	s.next = ctcNone
}

func (c *ctcChan) running() bool { return c.state == ctcRun || c.state == ctcRunTC }
func (c *ctcChan) timer() bool   { return c.ctrl&0x40 == 0 }

func (c *ctcChan) prescaler() int {
	if c.ctrl&0x20 != 0 {
		return 256
	}
	return 16
}

func ctcSteps(b byte) int {
	if b == 0 {
		return 256
	}
	return int(b)
}

// pulses is the number of prescaler pulses from base up to tick t.
func (c *ctcChan) pulses(t int) int { return (t - c.base + 1) / c.prescaler() }

// advance brings a timer's count to tick t; no ZC/TO lies in between.
func (c *ctcChan) advance(t int) {
	if t <= c.cntT {
		return
	}
	if c.running() && c.timer() {
		c.count = byte(ctcSteps(c.count) - (c.pulses(t) - c.pulses(c.cntT)))
	}
	c.cntT = t
}

// schedule computes a timer's next ZC/TO.
func (c *ctcChan) schedule() {
	c.zcT = ctcNone
	if c.running() && c.timer() {
		c.zcT = c.base + (c.pulses(c.cntT)+ctcSteps(c.count))*c.prescaler() - 1
	}
}

// start runs the channel from tick b.
func (c *ctcChan) start(b int) {
	c.state, c.base, c.count, c.cntT = ctcRun, b, c.tc, b-1
	c.schedule()
}

func (s *ctcState) update() {
	s.next = ctcNone
	for i := range s.ch {
		s.next = min(s.next, s.ch[i].zcT, s.ch[i].edgeT)
	}
}

// ctcRun processes every CTC event up to tick limit, in time order.
func (m *Machine) ctcRun(limit int) {
	s := &m.ctc
	for s.next <= limit {
		t := s.next
		for i := range s.ch {
			c := &s.ch[i]
			if c.zcT == t {
				c.count, c.cntT = c.tc, t
				c.fired++
				c.schedule()
				m.ctcOut(i, t+1)
			}
			if c.edgeT == t {
				c.edgeT = ctcNone
				m.ctcEdge(i, t)
			}
		}
		s.update()
	}
	s.done = max(s.done, limit)
}

// ctcEdge is a trigger edge at tick e.
func (m *Machine) ctcEdge(i, e int) {
	c := &m.ctc.ch[i]
	switch {
	case c.state == ctcTrigger: // a timer waiting for its trigger
		c.start(e + 1)
	case c.running() && !c.timer() && e >= c.base:
		c.cntT = e
		if c.count == 1 {
			c.count = c.tc
			c.fired++
			m.ctcOut(i, e+1)
		} else {
			c.count--
		}
	}
}

// ctcOut is o_zc_to of channel i at tick t: the interrupt source and the
// next channel's trigger.
func (m *Machine) ctcOut(i, t int) {
	dev := im2CTC0 + i
	if m.ctc.ch[i].ctrl&0x80 != 0 {
		m.intSource(dev, t>>3)
	} else {
		m.im2.status |= 1 << dev // int_status is set regardless of the enable
	}
	n := &m.ctc.ch[(i+1)%ctcChannels]
	if n.ctrl&0x10 != 0 {
		n.edgeT = t
	} else {
		n.edgeT = t + 1
	}
}

// ctcNow processes the CTC up to the current CPU time and returns that
// tick.
func (m *Machine) ctcNow() int {
	t := max(m.CPU.Tstates*8/m.frameSpd, m.ctc.done)
	m.ctcRun(t)
	return t
}

// ctcChannel is the channel of CTC port a (A15-11 = 00011, low byte $3B),
// or -1 for the decoded ports without a channel.
func ctcChannel(a uint16) int {
	if ch := int(a>>8) & 7; ch < ctcChannels {
		return ch
	}
	return -1
}

func (m *Machine) ctcRead(ch int) byte {
	if ch < 0 {
		return 0
	}
	t := m.ctcNow()
	c := &m.ctc.ch[ch]
	if !c.running() {
		return c.tc // reset_soft loads t_count with the time constant
	}
	c.advance(t)
	return c.count
}

func (m *Machine) ctcWrite(ch int, v byte) {
	if ch < 0 {
		return
	}
	w := m.ctcNow()
	c := &m.ctc.ch[ch]
	c.advance(w)
	switch c.state {
	case ctcResetTC:
		c.tc = v
		if c.timer() && c.ctrl&8 != 0 {
			c.state, c.count = ctcTrigger, v
		} else {
			c.start(w + 2) // S_TRIGGER for one tick, then S_RUN
		}
	case ctcRunTC:
		c.tc = v // loaded at the next ZC/TO
		c.state = ctcRun
	default:
		if v&1 == 0 {
			break // interrupt vector: not used by the core
		}
		edge := (v^c.ctrl)&0x10 != 0 // clk_edge_change
		switch {
		case v&2 != 0: // soft reset
			if edge && c.running() {
				m.ctcEdge(ch, w)
			}
			c.state = ctcReset
			if v&4 != 0 {
				c.state = ctcResetTC
			}
			c.count = c.tc
		case v&4 != 0 && c.state != ctcRun:
			c.state = ctcResetTC // from S_RESET or S_TRIGGER
		default:
			if edge {
				m.ctcEdge(ch, w)
			}
			if v&4 != 0 {
				c.state = ctcRunTC
			}
		}
		c.ctrl = v & 0xF8
		if c.state == ctcTrigger && (!c.timer() || c.ctrl&8 == 0) {
			c.start(w + 2) // no longer waiting for a trigger
		}
		c.schedule()
	}
	m.ctc.update()
}

// ctcIntEn handles a NextReg $C5 write: bit n is channel n's interrupt
// enable (zxnext.vhd i_int_en_wr => nr_c5_we, nr_wr_dat(3 downto 0)).
func (m *Machine) ctcIntEn(v byte) {
	for i := range m.ctc.ch {
		c := &m.ctc.ch[i]
		c.ctrl = c.ctrl&^0x80 | (v>>i&1)<<7
	}
}

// ctcIntEnRead is the $C5 read-back (ctc_int_en).
func (m *Machine) ctcIntEnRead() byte {
	var v byte
	for i := range m.ctc.ch {
		v |= m.ctc.ch[i].ctrl >> 7 << i
	}
	return v
}

// ctcRebase moves CTC time back by one frame of ticks.
func (m *Machine) ctcRebase(ticks int) {
	s := &m.ctc
	sub := func(p *int) {
		if *p < ctcNone {
			*p -= ticks
		}
	}
	for i := range s.ch {
		c := &s.ch[i]
		c.base -= ticks
		c.cntT -= ticks
		sub(&c.zcT)
		sub(&c.edgeT)
	}
	sub(&s.next)
	s.done = max(s.done-ticks, 0)
}
