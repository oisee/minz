package nextzx

import (
	"fmt"
	"io"
	"sort"
)

// Accesses the model ignores, counted for diagnosing programs written for
// the real machine (mzx --model next --trace-unmodelled). A NextReg counts
// when no part of the model acts on it (reads then return the last value
// written, or 0); NextRegs the model uses only in part (for example $08 or
// $09) are not counted. A port counts when no decoder in Machine.in / out
// claims it (reads return $FF, writes do nothing).

// modelledNextReg marks the NextRegs some part of the model acts on.
var modelledNextReg = func() (t [256]bool) {
	for _, r := range []byte{
		0x00, 0x01, 0x02, 0x03, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0E, 0x0F, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17,
		0x18, 0x19, 0x1A, 0x1B, 0x1C, 0x1E, 0x1F, 0x20, 0x22, 0x23,
		0x26, 0x27, 0x2F, 0x30, 0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38, 0x39,
		0x40, 0x41, 0x42, 0x43, 0x44, 0x4A, 0x4B, 0x4C,
		0x50, 0x51, 0x52, 0x53, 0x54, 0x55, 0x56, 0x57,
		0x60, 0x61, 0x62, 0x63, 0x64, 0x68, 0x69, 0x6A, 0x6B, 0x6C, 0x6E, 0x6F,
		0x70, 0x71, 0x75, 0x76, 0x77, 0x78, 0x79, 0x7F,
		0x83, 0x8C, 0x8E, 0x8F, 0xB0, 0xB1, 0xB8, 0xB9, 0xBA, 0xBB, 0xC0, 0xC4, 0xC5, 0xC8, 0xC9, 0xCA,
	} {
		t[r] = true
	}
	return
}()

type unmodelled struct {
	nrW, nrR     [256]int
	portW, portR map[uint16]int
	uartEn       int // nonzero writes to $C6 (UART interrupt enables)
	dmaIntEn     int // nonzero writes to $CC-$CE
	firstNR      [256]uint64
	firstPort    map[uint16]uint64
	beepBits     int // port $FE writes that changed bits 3-4
	lores        int // NextReg $15 writes with bit 7 (LoRes) set
	timex        int // port $FF / NextReg $69 writes selecting a Timex screen mode (bits 2-0 not 0)
}

// setPortFF latches Timex port $FF (port writes and NextReg $69 bits 5-0).
// The model uses bit 0 only, as the Radastan LoRes display file; the Timex
// screen modes it selects for the ULA (bits 2-0: second display file,
// hi-colour, hi-res) are not modelled and are counted here.
func (m *Machine) setPortFF(v byte) {
	m.portFF = v
	if m.unm != nil && v&7 != 0 {
		m.unm.timex++
	}
}

// TrackUnmodelled starts (or stops) counting the accesses the model
// ignores; WriteUnmodelled reports them.
func (m *Machine) TrackUnmodelled(on bool) {
	if !on {
		m.unm = nil
		return
	}
	m.unm = &unmodelled{portW: map[uint16]int{}, portR: map[uint16]int{}, firstPort: map[uint16]uint64{}}
}

func (u *unmodelled) nextRegWrite(m *Machine, r, v byte) {
	switch {
	case r == 0xC6 && v != 0:
		u.uartEn++
	case r >= 0xCC && r <= 0xCE && v != 0:
		u.dmaIntEn++
	case r == 0x15 && v&0x80 != 0:
		u.lores++
	}
	if !modelledNextReg[r] {
		if u.nrW[r] == 0 {
			u.firstNR[r] = m.frames
		}
		u.nrW[r]++
	}
}

func (u *unmodelled) port(m *Machine, a uint16, write bool) {
	if _, ok := u.firstPort[a]; !ok {
		u.firstPort[a] = m.frames
	}
	if write {
		u.portW[a]++
	} else {
		u.portR[a]++
	}
}

// WriteUnmodelled writes the counts (nothing when tracking is off), plus
// the use of the features the model covers only in part: hardware IM2
// mode, ULANext, LoRes, the beeper, Timex screen modes and the CTC.
func (m *Machine) WriteUnmodelled(w io.Writer) {
	u := m.unm
	if u == nil {
		return
	}
	fmt.Fprintf(w, "features: hw-im2 %v (vector %02X, last device %d), ulanext %v (format %02X), beeper edges %d (port $FE bit 3-4 changes %d, exclusive speaker %v)\n",
		m.hwIM2(), m.Regs[0xC0]&0xE0, m.im2.lastAck, m.Regs[0x43]&1 != 0, m.Regs[0x42], m.beep.n, u.beepBits,
		m.Regs[0x06]&0x40 != 0 && !m.beep.spkOff)
	if u.lores > 0 {
		fmt.Fprintf(w, "lores: %d writes enabling it, now %v (radastan %v, $6A %02X, scroll %02X/%02X)\n", u.lores, m.Regs[0x15]&0x80 != 0,
			m.Regs[0x6A]&0x20 != 0, m.Regs[0x6A], m.Regs[0x32], m.Regs[0x33])
	}
	if u.timex > 0 {
		fmt.Fprintf(w, "timex screen modes without a model: %d port $FF / NextReg $69 writes with bits 2-0 set (last port $FF value %02X; bit 0 only selects the Radastan display file)\n", u.timex, m.portFF)
	}
	if s := &m.ctc; s.ch[0].state+s.ch[1].state+s.ch[2].state+s.ch[3].state != 0 {
		fmt.Fprintf(w, "ctc: ZC/TO counts %d %d %d %d, control words %02X %02X %02X %02X, interrupt enables $C5 %02X\n",
			s.ch[0].fired, s.ch[1].fired, s.ch[2].fired, s.ch[3].fired,
			s.ch[0].ctrl, s.ch[1].ctrl, s.ch[2].ctrl, s.ch[3].ctrl, m.ctcIntEnRead())
	}
	if u.uartEn+u.dmaIntEn > 0 {
		fmt.Fprintf(w, "interrupt enables without a model: UART $C6 %d, DMA $CC-$CE %d writes\n", u.uartEn, u.dmaIntEn)
	}
	n := 0
	for r := 0; r < 256; r++ {
		if u.nrW[r]+u.nrR[r] > 0 {
			fmt.Fprintf(w, "nextreg $%02X: %d writes, %d reads (first in frame %d), last value %02X\n", r, u.nrW[r], u.nrR[r], u.firstNR[r], m.Regs[r])
			n++
		}
	}
	type pc struct {
		a    uint16
		w, r int
	}
	var ps []pc
	for a := range u.firstPort {
		ps = append(ps, pc{a, u.portW[a], u.portR[a]})
	}
	sort.Slice(ps, func(i, j int) bool {
		if ps[i].w+ps[i].r != ps[j].w+ps[j].r {
			return ps[i].w+ps[i].r > ps[j].w+ps[j].r
		}
		return ps[i].a < ps[j].a
	})
	for i, p := range ps {
		if i == 24 {
			fmt.Fprintf(w, "... %d more ports\n", len(ps)-i)
			break
		}
		fmt.Fprintf(w, "port $%04X: %d writes, %d reads (first in frame %d)\n", p.a, p.w, p.r, u.firstPort[p.a])
	}
	if n == 0 && len(ps) == 0 {
		fmt.Fprintln(w, "no unmodelled NextReg or port accesses")
	}
}
