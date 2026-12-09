package nextzx

// NextReg write log (mzx --model next --nrlog FILE): one text line per
// NextReg write, streamed through a buffered writer (nothing is kept in
// memory), for following palette, scroll and copper changes frame by frame.
//
//	# frame line t reg val pc src
//	12 87 19876 40 10 8123 port
//
// frame: frames run before this one (from 0); line: the video line NextRegs
// $1E/$1F read at that moment (copper line count, $64 offset included);
// t: frame time in 3.5 MHz T-states from the frame interrupt (CPU T-states
// divided by the speed multiplier, the clock the copper and the raster use;
// the model performs a port write at its I/O cycle and a NEXTREG at the
// start of the instruction, so that is the time logged);
// reg, val: hex; pc: hex, the address of the CPU instruction that made the
// write (for src copper the index 0-1023 of the copper MOVE; for src dma the
// PC of the instruction the stalled CPU executes next); src: port (port
// $253B after $243B), nextreg (the Z80N NEXTREG instructions), copper, dma
// (a zxnDMA transfer to port $253B). Writes made by a loader before the log
// is attached are not logged. With the log off the cost is one nil test per
// write and per instruction.

import (
	"bufio"
	"io"
)

const (
	nrSrcPort byte = iota
	nrSrcInstr
	nrSrcCopper
	nrSrcDMA
)

var nrSrcName = [...]string{"port", "nextreg", "copper", "dma"}

type nrLog struct {
	w        *bufio.Writer
	from, to uint64
	err      error
	buf      []byte
}

// LogNextRegs streams every NextReg write made in frames from..to
// (inclusive) to w, one line each (format above); a nil w stops logging.
// FlushNextRegLog writes out what is buffered.
func (m *Machine) LogNextRegs(w io.Writer, from, to uint64) {
	if w == nil {
		m.nrl = nil
		return
	}
	m.nrl = &nrLog{w: bufio.NewWriterSize(w, 1<<16), from: from, to: to}
	m.nrl.write([]byte("# frame line t reg val pc src\n"))
}

// FlushNextRegLog flushes the log and returns its first write error.
func (m *Machine) FlushNextRegLog() error {
	l := m.nrl
	if l == nil {
		return nil
	}
	if err := l.w.Flush(); l.err == nil {
		l.err = err
	}
	return l.err
}

func (l *nrLog) write(b []byte) {
	if l.err == nil {
		_, l.err = l.w.Write(b)
	}
}

// nextRegFrom is a NextReg write from src at frame time t (3.5 MHz T; -1:
// the CPU's current time) by the instruction at pc.
func (m *Machine) nextRegFrom(src, r, v byte, t int, pc uint16) {
	if l := m.nrl; l != nil && m.frames >= l.from && m.frames <= l.to {
		if t < 0 {
			t = m.CPU.Tstates / m.frameSpd
		}
		b := l.buf[:0]
		b = appendUint(b, m.frames)
		b = append(b, ' ')
		b = appendUint(b, uint64(m.cuLine(t)))
		b = append(b, ' ')
		b = appendUint(b, uint64(t))
		b = append(b, ' ')
		b = appendHex(b, uint16(r), 2)
		b = append(b, ' ')
		b = appendHex(b, uint16(v), 2)
		b = append(b, ' ')
		b = appendHex(b, pc, 4)
		b = append(b, ' ')
		b = append(b, nrSrcName[src]...)
		b = append(b, '\n')
		l.write(b)
		l.buf = b
	}
	m.SetNextReg(r, v)
}

func appendUint(b []byte, v uint64) []byte {
	var d [20]byte
	i := len(d)
	for {
		i--
		d[i] = byte('0' + v%10)
		v /= 10
		if v == 0 {
			break
		}
	}
	return append(b, d[i:]...)
}

func appendHex(b []byte, v uint16, n int) []byte {
	const hex = "0123456789ABCDEF"
	for s := 4 * (n - 1); s >= 0; s -= 4 {
		b = append(b, hex[v>>uint(s)&15])
	}
	return b
}
