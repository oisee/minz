package trdos

import (
	"fmt"
	"math"
)

// BASIC tokens
const (
	tkCODE   = 0xAF
	tkVAL    = 0xB0
	tkREM    = 0xEA
	tkLOAD   = 0xEF
	tkRUN    = 0xF7
	tkSAVE   = 0xF8
	tkVERIFY = 0xD6
	tkERASE  = 0xD2
)

// Command is a parsed TR-DOS command from a BASIC line.
type Command struct {
	Verb    byte // token
	Name    string
	Drive   int // -1: default
	Code    bool
	Args    []int // numbers after CODE
	Unknown string
}

func (c Command) String() string {
	verb := map[byte]string{tkLOAD: "LOAD", tkRUN: "RUN", tkSAVE: "SAVE", tkVERIFY: "VERIFY", tkERASE: "ERASE"}[c.Verb]
	if verb == "" {
		verb = fmt.Sprintf("token#%02X", c.Verb)
	}
	s := fmt.Sprintf("%s %q", verb, c.Name)
	if c.Code {
		s += " CODE"
		for i, a := range c.Args {
			if i > 0 {
				s += ","
			}
			s += fmt.Sprintf(" %d", a)
		}
	}
	return s + c.Unknown
}

// zxNumber decodes the 5-byte number that follows #0E in a BASIC line.
func zxNumber(b []byte) int {
	if b[0] == 0 {
		v := int(b[2]) | int(b[3])<<8
		if b[1] == 0xFF {
			v -= 65536
		}
		return v
	}
	m := uint32(b[1]|0x80)<<24 | uint32(b[2])<<16 | uint32(b[3])<<8 | uint32(b[4])
	f := float64(m) / 4294967296.0 * math.Pow(2, float64(int(b[0])-128))
	if b[1]&0x80 != 0 {
		f = -f
	}
	return int(math.Floor(f + 0.5))
}

// ParseCommand reads the TR-DOS command that follows "REM :" in the bytes
// of a BASIC line (text may start anywhere before the REM).
func ParseCommand(text []byte) (Command, error) {
	c := Command{Drive: -1}
	p := 0
	for p < len(text) && text[p] != tkREM && text[p] != 0x0D {
		if text[p] == 0x0E {
			p += 5
		}
		p++
	}
	if p >= len(text) || text[p] != tkREM {
		return c, fmt.Errorf("no REM before the end of the line")
	}
	p++
	skip := func() {
		for p < len(text) && (text[p] == ' ' || text[p] == ':') {
			p++
		}
	}
	skip()
	if p >= len(text) {
		return c, fmt.Errorf("empty command")
	}
	c.Verb = text[p]
	p++
	skip()
	if p >= len(text) || text[p] != '"' {
		return c, fmt.Errorf("command token #%02X without a quoted name", c.Verb)
	}
	p++
	q := p
	for q < len(text) && text[q] != '"' && text[q] != 0x0D {
		q++
	}
	name := string(text[p:q])
	if len(name) >= 2 && name[1] == ':' {
		c.Drive = int(name[0]|0x20) - 'a'
		name = name[2:]
	}
	if len(name) > 8 {
		name = name[:8]
	}
	c.Name = name
	p = q + 1
	skip()
	if p < len(text) && text[p] == tkCODE {
		c.Code = true
		p++
		for p < len(text) && text[p] != 0x0D && text[p] != ':' {
			switch {
			case text[p] == 0x0E && p+5 < len(text):
				c.Args = append(c.Args, zxNumber(text[p+1:p+6]))
				p += 6
			case text[p] == tkVAL: // VAL "digits"
				p++
				for p < len(text) && text[p] != '"' {
					p++
				}
				p++
				v := 0
				for p < len(text) && text[p] >= '0' && text[p] <= '9' {
					v = v*10 + int(text[p]-'0')
					p++
				}
				p++
				c.Args = append(c.Args, v)
			case text[p] >= '0' && text[p] <= '9':
				// the ASCII form; the binary form after #0E follows and wins
				v, start := 0, p
				for p < len(text) && text[p] >= '0' && text[p] <= '9' {
					v = v*10 + int(text[p]-'0')
					p++
				}
				if p < len(text) && text[p] != 0x0E {
					c.Args = append(c.Args, v)
				}
				_ = start
			case text[p] == ',' || text[p] == ' ':
				p++
			default:
				c.Unknown = fmt.Sprintf(" [unparsed #%02X]", text[p])
				p = len(text)
			}
		}
	} else if p < len(text) && text[p] != 0x0D && text[p] != ':' {
		c.Unknown = fmt.Sprintf(" [unparsed #%02X]", text[p])
	}
	return c, nil
}

// basicCommand is the #3D03 entry: run the TR-DOS command written after
// "REM :" in the BASIC line being interpreted (CH_ADD points into it).
func (h *HLE) basicCommand() {
	m := h.M
	ch := h.word(bCH_ADD)
	text := make([]byte, 0, 96)
	for i := uint16(0); i < 255; i++ {
		v := m.Peek(ch + i)
		text = append(text, v)
		if v == 0x0E { // 5-byte number follows
			for k := uint16(1); k <= 5; k++ {
				text = append(text, m.Peek(ch+i+k))
			}
			i += 5
			continue
		}
		if v == 0x0D {
			break
		}
	}
	c, err := ParseCommand(text)
	if err != nil {
		h.stop("#3D03: %v (CH_ADD=%04x)", err, ch)
		return
	}
	h.logf("3D03 command at %04x: %s", ch, c)
	if c.Unknown != "" || (c.Drive > 0) {
		h.stop("#3D03: command not covered: %s", c)
		return
	}
	m.Poke(svError, 0)
	typ := byte('B')
	if c.Code {
		typ = 'C'
	}
	switch c.Verb {
	case tkRUN, tkLOAD:
		e, ok := h.Disk.FindName(c.Name, typ)
		if !ok {
			h.stop("#3D03: %s: no such file (the DOS error report is not covered)", c)
			return
		}
		if !c.Code {
			line := h.LoadBasic(e)
			if c.Verb == tkRUN || line >= 0 {
				h.finishCommand(e, int(h.M.Peek(svCurTrack))*16+int(h.M.Peek(svCurSector))-e.Logical(),
					func() { h.RunBasic(line) })
			} else {
				h.finishCommand(e, 1, func() { h.returnToBasic() })
			}
			return
		}
		addr, length := e.Start, int(e.Length)
		if len(c.Args) > 0 {
			addr = uint16(c.Args[0])
		}
		if len(c.Args) > 1 {
			length = c.Args[1]
		}
		nsec := (length + 255) / 256
		data := h.Disk.Sectors(e.Logical(), nsec)
		for i := 0; i < length; i++ {
			if p := int(addr) + i; p >= 0x4000 && p <= 0xFFFF {
				m.Poke(uint16(p), data[i])
			}
		}
		h.setDescriptor(e)
		h.SectorsRd += nsec
		h.logf("  loaded %q<C> %d bytes to %04x", e.NameString(), length, addr)
		h.finishCommand(e, nsec, func() {
			h.setCurrent(e.Logical() + nsec)
			if c.Verb == tkRUN {
				// RUN "x" CODE: start it; a RET lands in the BASIC report
				m.SetSP(h.word(bERR_SP))
				m.SetBC(addr)
				m.SetPC(addr)
				m.SetIFF(true)
				h.leave()
				return
			}
			h.returnToBasic()
		})
	default:
		h.stop("#3D03: command not covered: %s", c)
	}
}

func (h *HLE) finishCommand(e Entry, nsec int, done func()) {
	if h.Honest {
		h.wait(h.diskTime(0, 9)+h.diskTime(e.Logical(), nsec), done)
		return
	}
	h.M.AddT(h.InstantT)
	done()
}

// returnToBasic returns from the USR 15619 call: the rest of the line is
// a REM for BASIC.  BC (the USR result) is 0, interrupts on.
func (h *HLE) returnToBasic() {
	h.M.SetBC(0)
	h.M.SetIY(0x5C3A)
	h.M.SetIFF(true)
	h.leave()
	h.ret()
}
