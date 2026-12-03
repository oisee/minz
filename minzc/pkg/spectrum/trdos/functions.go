package trdos

// diskTime estimates how long the drive needs to transfer count sectors
// from logical on, starting now: 6 ms per cylinder step plus 15 ms settle,
// rotation to each sector header, then the data field.  It moves the head.
func (h *HLE) diskTime(logical, count int) int64 {
	w := h.WD
	t0 := h.M.Now()
	t := t0
	for i := 0; i < count; i++ {
		l := logical + i
		cyl := l / (2 * SectorsTrack)
		if cyl != w.headCyl {
			d := cyl - w.headCyl
			if d < 0 {
				d = -d
			}
			t += int64(d)*6*msT + 15*msT
			w.headCyl = cyl
			w.track = byte(cyl)
		}
		start, _, ok := w.nextID(t, byte(l%SectorsTrack+1))
		if !ok {
			break
		}
		t = start + (dataOff+SectorSize+2)*ByteT
	}
	return t - t0
}

// finishIO ends a #3D13 disk function: time passes (honest or token) and
// the caller gets control back with interrupts enabled, whatever their state
// was on entry (established from how callers behave after a transfer).
func (h *HLE) finishIO(logical, count int, done func()) {
	end := func() {
		if done != nil {
			done()
		}
		h.M.SetIFF(true)
		h.exit()
	}
	if h.Honest && count > 0 {
		h.wait(h.diskTime(logical, count), end)
		return
	}
	h.M.AddT(h.InstantT)
	end()
}

// errDisk is the code left in #5D0F when the image cannot be written.
const errDisk = 7

func (h *HLE) commitOrError() {
	if err := h.Disk.commit(); err != nil {
		h.M.Poke(svError, errDisk)
		h.logf("write-back: %v", err)
	}
}

// exit is the common way out of a #3D13 function.  The caller gets back
// BC = error code (B = 0, C = the byte at #5D0F), DE = #5CC2 and HL = the
// BASIC error stack pointer (ERR_SP); neither the buffer pointer nor the disk
// position comes back in registers (the position is in #5CF4/#5CF5).  A is
// left as the function had it.
func (h *HLE) exit() {
	h.M.SetBC(uint16(h.M.Peek(svError)))
	h.M.SetDE(svRetOpcode)
	h.M.SetHL(h.word(bERR_SP))
	h.leave()
	h.ret()
}

// function implements the #3D13 table (function number in C).
func (h *HLE) function() {
	m := h.M
	c := byte(m.BC())
	b := int(m.BC() >> 8)
	a := h.a()
	de, hl := m.DE(), m.HL()
	h.logf("3D13 C=%02X A=%02x B=%02x DE=%04x HL=%04x ret=%04x", c, a, b, de, hl, h.word(m.SP()))
	m.Poke(svError, 0)
	simple := func() { m.AddT(200); h.exit() }
	switch c {
	case 0x00: // reset the interface, head to track 0
		h.WD.headCyl, h.WD.track = 0, 0
		simple()
	case 0x01: // select drive A
		m.Poke(svTmpDrive, a&3)
		m.Poke(svLatch, m.Peek(svLatch)&0xFC|a&3)
		simple()
	case 0x02: // seek track A
		h.WD.headCyl, h.WD.track = int(a)/2, a/2
		simple()
	case 0x03: // set sector
		m.Poke(svRWSector, a)
		simple()
	case 0x04: // set buffer
		h.setWord(svBuffer, hl)
		simple()
	case 0x05, 0x06: // read / write B sectors, D = track, E = sector, HL = buffer
		logical := int(de>>8)*SectorsTrack + int(de&0xFF)
		n := b * SectorSize
		if c == 0x05 {
			data := h.Disk.Sectors(logical, b)
			for i := 0; i < n; i++ {
				if addr := int(hl) + i; addr >= 0x4000 && addr <= 0xFFFF {
					m.Poke(uint16(addr), data[i])
				}
			}
			h.SectorsRd += b
		} else {
			data := make([]byte, n)
			for i := range data {
				data[i] = m.Peek(hl + uint16(i))
			}
			err := h.Disk.WriteSectors(logical, data)
			if err == nil {
				err = h.Disk.commit()
			}
			if err != nil {
				m.Poke(svError, errDisk)
				h.logf("write sectors: %v", err)
			}
			h.SectorsWr += b
		}
		// B = 0 transfers nothing; the position still goes to #5CF4/#5CF5
		next := logical + b
		h.finishIO(logical, b, func() { h.setCurrent(next) })
	case 0x07: // print the catalogue to stream A: nothing is printed here
		h.logf("3D13 C=07: catalogue listing to stream %d not rendered", a)
		simple()
	case 0x08: // catalogue entry A -> #5CDD
		h.setDescriptor(h.Disk.EntryAt(int(a) & 127))
		h.finishIO(0, 1, nil)
	case 0x09: // #5CDD -> catalogue entry A
		h.Disk.PutEntry(int(a)&127, h.descriptor())
		h.commitOrError()
		h.finishIO(0, 1, nil)
	case 0x0A: // find file named at #5CDD; C = number or #FF
		n := int(m.Peek(svCmpLen))
		d := h.descriptor()
		e, ok := h.Disk.Find(d.Name, d.Type, n)
		res := byte(0xFF)
		if ok {
			res = byte(e.Index)
			m.Poke(svFoundNo, res)
		}
		h.logf("  find %q<%c> -> %d", d.NameString(), d.Type, int8(res))
		// the result is the "error code": it comes back in C through #5D0F
		h.finishIO(0, 8, func() { m.Poke(svError, res) })
	case 0x0B, 0x0C: // save CODE (HL addr, DE length) / save BASIC
		d := h.descriptor()
		start, length := hl, de
		if c == 0x0C {
			d.Type = 'B'
			prog := h.word(bPROG)
			start = h.word(bE_LINE) - 1 - prog // program + variables
			length = h.word(bVARS) - prog
			hl, de = prog, start
		}
		data := make([]byte, de)
		for i := range data {
			data[i] = m.Peek(hl + uint16(i))
		}
		if c == 0x0C {
			data = append(data, 0x80, 0xAA, 0, 0x80) // no autostart line
		}
		e, err := h.Disk.AddFile(d.NameString(), d.Type, start, length, data)
		if err == nil {
			err = h.Disk.commit()
		}
		if err != nil {
			m.Poke(svError, 1)
			h.logf("  save: %v", err)
			simple()
			return
		}
		h.setDescriptor(e)
		h.SectorsWr += int(e.Sectors)
		h.logf("  saved %q<%c> %d bytes, %d sectors at log %d", e.NameString(), e.Type, len(data), e.Sectors, e.Logical())
		h.finishIO(e.Logical(), int(e.Sectors), func() { h.setCurrent(e.Logical() + int(e.Sectors)) })
	case 0x0E: // load (or verify) the file named at #5CDD
		d := h.descriptor()
		e, ok := h.Disk.Find(d.Name, d.Type, int(m.Peek(svCmpLen)))
		if !ok {
			m.Poke(svError, 1) // no such file
			h.logf("  load: no file %q<%c>", d.NameString(), d.Type)
			simple()
			return
		}
		addr, length := e.Start, int(e.Length)
		switch a {
		case 0:
		case 3:
			addr, length = hl, int(de)
		default:
			addr = hl
		}
		nsec := (length + 255) / 256
		data := h.Disk.Sectors(e.Logical(), nsec)
		verify := m.Peek(svVerify) == 0xFF
		bad := false
		for i := 0; i < length; i++ {
			p := int(addr) + i
			if p < 0x4000 || p > 0xFFFF {
				continue
			}
			if verify {
				bad = bad || m.Peek(uint16(p)) != data[i]
			} else {
				m.Poke(uint16(p), data[i])
			}
		}
		if bad {
			m.Poke(svError, 0x0D) // verify error
		}
		h.setDescriptor(e)
		h.SectorsRd += nsec
		h.logf("  load %q<%c> %d bytes to %04x (verify=%v)", e.NameString(), e.Type, length, addr, verify)
		h.finishIO(e.Logical(), nsec, func() { h.setCurrent(e.Logical() + nsec) })
	case 0x12: // delete the file named at #5CDD
		d := h.descriptor()
		if e, ok := h.Disk.Find(d.Name, d.Type, int(m.Peek(svCmpLen))); ok {
			h.Disk.Delete(e.Index)
			h.commitOrError()
		} else {
			m.Poke(svError, 1)
		}
		h.finishIO(0, 9, nil)
	case 0x13: // 16 bytes (HL) -> #5CDD
		for i := uint16(0); i < 16; i++ {
			m.Poke(svName+i, m.Peek(hl+i))
		}
		simple()
	case 0x14: // 16 bytes #5CDD -> (HL)
		for i := uint16(0); i < 16; i++ {
			m.Poke(hl+i, m.Peek(svName+i))
		}
		simple()
	case 0x15: // test track D: the image has no bad sectors
		h.finishIO(int(de>>8)*SectorsTrack, 16, nil)
	case 0x16, 0x17: // select side
		simple()
	case 0x18: // read the system sector / reconfigure
		h.finishIO(sysSector, 1, nil)
	default:
		h.stop("uncovered #3D13 function C=#%02X", c)
	}
}
