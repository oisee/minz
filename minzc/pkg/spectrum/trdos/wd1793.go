package trdos

import "fmt"

// WD1793 at register level, as wired on the Beta Disk interface:
//
//	#1F command/status, #3F track, #5F sector, #7F data,
//	#FF system latch (write) / INTRQ bit 7, DRQ bit 6 (read).
//
// Time is in CPU T-states (3.5 MHz): one MFM byte = 32 us = 112 T, one
// revolution = 200 ms = 700000 T, 16 sectors per track.  Seek times follow
// the step rate bits (6/12/20/30 ms per step at the 1 MHz clock).  Data
// bytes arrive one per byte time; a byte not collected before the next one
// arrives sets Lost Data, as on the chip.  CRC is always good; the ID side
// byte is 0 on both sides (as TR-DOS formats).  Read Track / Write Track
// are not modelled.
const (
	ByteT = 112
	RevT  = 700000
	slotT = RevT / SectorsTrack
	msT   = 3500

	idOff   = 16 // byte offset of the ID field (track byte) within a sector slot
	dataOff = 60 // byte offset of the first data byte within a sector slot
)

// status bits
const (
	stBusy       = 0x01
	stDRQ        = 0x02 // type II/III
	stIndex      = 0x02 // type I
	stLost       = 0x04 // type II/III
	stTrack0     = 0x04 // type I
	stCRC        = 0x08
	stRNF        = 0x10 // record not found / seek error
	stHeadLoad   = 0x20 // type I
	stWriteFault = 0x20 // type II/III
	stNotReady   = 0x80
)

type wdPhase int

const (
	phIdle wdPhase = iota
	phType1
	phReadByte
	phWriteFirst
	phWriteByte
	phEnd
	phFail
)

// WD is the controller plus one drive (A) holding Disk.
type WD struct {
	Disk *Disk
	Now  func() int64 // absolute T-state clock
	Log  func(string)

	// Interleave is the physical order of sector numbers (1..16) on a track.
	Interleave [SectorsTrack]byte

	cmd, status, track, sector, data byte
	latch                            byte
	headCyl                          int
	stepIn                           bool
	type1                            bool // status register shows type I bits
	busy, drq, intrq                 bool
	phase                            wdPhase
	tEvent                           int64
	buf                              []byte
	pos                              int
	wlog                             int // logical sector being written
	failBits                         byte

	// Trace logs every command with the register state.
	Trace bool

	// usage counters
	Commands, BytesRead, BytesWritten, LostData int
}

// NewWD returns a controller with the standard TR-DOS format interleave
// (1,9,2,10,...,8,16).
func NewWD(d *Disk, now func() int64) *WD {
	w := &WD{Disk: d, Now: now, latch: 0x3C, type1: true}
	for i := 0; i < 8; i++ {
		w.Interleave[2*i] = byte(i + 1)
		w.Interleave[2*i+1] = byte(i + 9)
	}
	return w
}

func (w *WD) logf(f string, a ...any) {
	if w.Log != nil {
		w.Log(fmt.Sprintf(f, a...))
	}
}

func (w *WD) ready() bool { return w.Disk != nil && w.latch&3 == 0 }
func (w *WD) side() int {
	if w.latch&0x10 != 0 {
		return 0
	}
	return 1
}

// HeadTrack returns the logical track under the head (cylinder*2+side).
func (w *WD) HeadTrack() int { return w.headCyl*2 + w.side() }

// NextEvent returns the time of the next state change, or -1 when idle.
func (w *WD) NextEvent() int64 {
	if !w.busy {
		return -1
	}
	return w.tEvent
}

func (w *WD) advance() {
	now := w.Now()
	for w.busy && now >= w.tEvent {
		w.event()
	}
}

func (w *WD) finish(bits byte) {
	w.status = w.status&^stBusy | bits
	w.busy = false
	w.intrq = true
	w.phase = phIdle
}

func (w *WD) event() {
	switch w.phase {
	case phType1:
		w.finish(0)
	case phReadByte:
		if w.drq {
			w.status |= stLost
			w.LostData++
		}
		w.data = w.buf[w.pos]
		w.pos++
		w.drq = true
		if w.pos == len(w.buf) {
			if w.cmd&0xE0 == 0xC0 { // read address: track byte goes to the sector register
				w.sector = w.buf[0]
			}
			if w.cmd&0xF0 == 0x90 { // multiple sectors
				w.sector++
				w.tEvent += 3 * ByteT
				w.startSector(w.tEvent)
				return
			}
			w.phase = phEnd
			w.tEvent += 3 * ByteT // two CRC bytes, then INTRQ
		} else {
			w.tEvent += ByteT
		}
	case phWriteFirst:
		if w.drq { // nothing was loaded into the data register in time
			w.drq = false
			w.LostData++
			w.finish(stLost)
			return
		}
		w.phase = phWriteByte
		fallthrough
	case phWriteByte:
		v := w.data
		if w.drq {
			w.status |= stLost
			w.LostData++
			v = 0
		}
		w.buf[w.pos] = v
		w.pos++
		if w.pos == len(w.buf) {
			w.drq = false
			if s := w.Disk.Sector(w.wlog); s != nil {
				copy(s, w.buf)
				w.Disk.Dirty = true
				if err := w.Disk.commit(); err != nil {
					w.logf("wd: write-back: %v", err)
					w.finish(stWriteFault)
					return
				}
			}
			if w.cmd&0xF0 == 0xB0 {
				w.sector++
				w.tEvent += 3 * ByteT
				w.startSector(w.tEvent)
				return
			}
			w.phase = phEnd
			w.tEvent += 3 * ByteT
		} else {
			w.drq = true
			w.tEvent += ByteT
		}
	case phEnd:
		w.finish(0)
	case phFail:
		w.drq = false
		w.finish(w.failBits)
	}
}

// nextID finds the first sector slot whose ID field starts at or after
// time t.  want = 0 accepts any sector.  It returns the slot start time
// and the sector number, ok = false if the track holds no such sector.
func (w *WD) nextID(t int64, want byte) (start int64, sec byte, ok bool) {
	rev := t / RevT
	for k := 0; k < 3*SectorsTrack; k++ {
		slot := k % SectorsTrack
		s := (rev+int64(k/SectorsTrack))*RevT + int64(slot)*slotT
		if s+idOff*ByteT < t {
			continue
		}
		n := w.Interleave[slot]
		if want == 0 || n == want {
			return s, n, true
		}
	}
	return 0, 0, false
}

func (w *WD) fail(t int64, bits byte) {
	w.phase, w.failBits, w.tEvent = phFail, bits, t
}

// startSector begins the search for the sector in the sector register
// (read or write according to the current command) from time t.
func (w *WD) startSector(t int64) {
	if !w.ready() {
		w.fail(t+ByteT, stNotReady)
		return
	}
	start, sec, ok := w.nextID(t, w.sector)
	if !ok || int(w.track) != w.headCyl || w.sector < 1 || w.sector > SectorsTrack {
		w.fail(t+5*RevT, stRNF) // five index pulses, then Record Not Found
		return
	}
	logical := w.HeadTrack()*SectorsTrack + int(sec) - 1
	if w.cmd&0x20 == 0 { // read
		w.buf = append(w.buf[:0], w.Disk.Sectors(logical, 1)...)
		w.pos = 0
		w.phase = phReadByte
		w.tEvent = start + (dataOff+1)*ByteT
	} else {
		w.buf = append(w.buf[:0], make([]byte, SectorSize)...)
		w.pos = 0
		w.wlog = logical
		w.drq = true // asks for the first byte right after the ID field
		w.phase = phWriteFirst
		w.tEvent = start + dataOff*ByteT
	}
}

var stepRateMs = [4]int64{6, 12, 20, 30}

// WriteReg handles an OUT to port low byte p (#1F/#3F/#5F/#7F/#FF).
func (w *WD) WriteReg(p byte, v byte) {
	w.advance()
	switch p {
	case 0x1F:
		w.command(v)
	case 0x3F:
		w.track = v
	case 0x5F:
		w.sector = v
	case 0x7F:
		w.data = v
		w.drq = false
		w.status &^= stDRQ
		if w.phase == phWriteByte || w.phase == phWriteFirst {
			w.BytesWritten++
		}
	case 0xFF:
		old := w.latch
		w.latch = v
		if old&4 != 0 && v&4 == 0 { // reset line pulled low
			w.busy, w.drq, w.intrq, w.phase = false, false, false, phIdle
			w.status, w.type1 = 0, true
		}
		if old&4 == 0 && v&4 != 0 { // released: the chip performs a Restore
			w.command(0x03)
			w.intrq = false
		}
	}
}

// ReadReg handles an IN from port low byte p.
func (w *WD) ReadReg(p byte) byte {
	w.advance()
	switch p {
	case 0x1F:
		w.intrq = false
		s := w.status &^ stBusy
		if w.busy {
			s |= stBusy
		}
		if !w.ready() {
			s |= stNotReady
		}
		if w.type1 {
			s &^= stIndex | stTrack0
			if w.headCyl == 0 {
				s |= stTrack0
			}
			if w.ready() && w.Now()%RevT < 4*msT {
				s |= stIndex
			}
			s |= stHeadLoad
		} else {
			s &^= stDRQ
			if w.drq {
				s |= stDRQ
			}
		}
		return s
	case 0x3F:
		return w.track
	case 0x5F:
		return w.sector
	case 0x7F:
		if w.drq && w.phase != phWriteByte && w.phase != phWriteFirst {
			w.BytesRead++
		}
		w.drq = false
		return w.data
	case 0xFF:
		v := byte(0x3F)
		if w.intrq {
			v |= 0x80
		}
		if w.drq {
			v |= 0x40
		}
		return v
	}
	return 0xFF
}

func (w *WD) command(c byte) {
	now := w.Now()
	w.Commands++
	if w.Trace {
		w.logf("wd: command %02x track=%d sector=%d data=%d head cyl=%d side=%d", c, w.track, w.sector, w.data, w.headCyl, w.side())
	}
	if c&0xF0 == 0xD0 { // force interrupt
		if w.busy {
			w.busy, w.phase, w.drq = false, phIdle, false
			w.status &^= stBusy
		} else {
			w.type1 = true
			w.status = 0
		}
		w.intrq = c&0x08 != 0
		w.cmd = c
		return
	}
	if w.busy {
		w.logf("wd: command %02x while busy ignored", c)
		return
	}
	w.cmd = c
	w.intrq, w.drq = false, false
	w.busy = true
	w.status = stBusy
	switch {
	case c&0x80 == 0: // type I
		w.type1 = true
		steps := 0
		switch {
		case c&0xF0 == 0x00: // restore
			steps = w.headCyl
			w.headCyl, w.track, w.stepIn = 0, 0, false
		case c&0xF0 == 0x10: // seek to the data register
			d := int(w.data) - int(w.track)
			w.stepIn = d > 0
			if d < 0 {
				steps = -d
			} else {
				steps = d
			}
			w.headCyl += d
			w.track = w.data
		default: // step, step in, step out
			if c&0x40 != 0 {
				w.stepIn = c&0x20 == 0
			}
			d := -1
			if w.stepIn {
				d = 1
			}
			steps = 1
			w.headCyl += d
			if c&0x10 != 0 {
				w.track = byte(int(w.track) + d)
			}
		}
		if w.headCyl < 0 {
			w.headCyl = 0
		}
		if w.headCyl > 85 {
			w.headCyl = 85
		}
		t := int64(steps) * stepRateMs[c&3] * msT
		if c&0x04 != 0 { // verify: 15 ms settle
			t += 15 * msT
			if w.ready() && int(w.track) != w.headCyl {
				w.status |= stRNF
			}
		}
		if t == 0 {
			t = 2 * ByteT
		}
		w.phase, w.tEvent = phType1, now+t
	case c&0xC0 == 0x80: // read / write sector
		w.type1 = false
		t := now
		if c&0x04 != 0 {
			t += 15 * msT
		}
		w.startSector(t)
	case c&0xF0 == 0xC0: // read address
		w.type1 = false
		if !w.ready() {
			w.fail(now+ByteT, stNotReady)
			return
		}
		start, sec, _ := w.nextID(now, 0)
		w.buf = append(w.buf[:0], byte(w.headCyl), 0, sec, 1, 0, 0)
		w.pos = 0
		w.phase = phReadByte
		w.tEvent = start + (idOff+1)*ByteT
	default: // read track / write track
		w.type1 = false
		w.logf("wd: command %02x (read/write track) is not modelled", c)
		w.fail(now+RevT, stRNF)
	}
}

// State is a one-line description for logs.
func (w *WD) State() string {
	return fmt.Sprintf("cmd=%02x st=%02x trk=%d sec=%d cyl=%d side=%d busy=%v drq=%v intrq=%v",
		w.cmd, w.status, w.track, w.sector, w.headCyl, w.side(), w.busy, w.drq, w.intrq)
}
