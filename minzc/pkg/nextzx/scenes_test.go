package nextzx

// Self-consistency scenes: small Z80N programs assembled with the MinZ
// assembler (target "next"), run on the machine, and compared pixel by pixel
// with a frame computed here from the program's intent, without calling the
// renderer. They check that the pieces agree with each other and with the
// documented model; they are not a check against real hardware.

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

func assembleNext(t *testing.T, src string) []byte {
	t.Helper()
	a := z80asm.NewAssembler()
	if err := a.SetTarget(z80asm.TargetZXNext); err != nil {
		t.Fatal(err)
	}
	res, err := a.AssembleString("ORG $8000\n" + src)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		t.Fatalf("assemble: %v\n%s", err, src)
	}
	return res.Binary
}

// db formats bytes as DB lines.
func db(b []byte) string {
	var s strings.Builder
	for i := 0; i < len(b); i += 16 {
		s.WriteString(" DB ")
		for j := i; j < min(i+16, len(b)); j++ {
			if j > i {
				s.WriteString(",")
			}
			fmt.Fprintf(&s, "$%02X", b[j])
		}
		s.WriteString("\n")
	}
	return s.String()
}

// Expected colours, written independently of the renderer.
func resetPal(i byte) uint16 { // RRRGGGBB -> RRRGGGBBB, third blue bit = B1|B0
	c := uint16(i) << 1
	if i&3 != 0 {
		c |= 1
	}
	return c
}

func stdColour(i int) uint16 { // Spectrum colour 0-15
	lv := uint16(5)
	if i >= 8 {
		lv = 7
	}
	var c uint16
	if i&2 != 0 {
		c |= lv << 6
	}
	if i&4 != 0 {
		c |= lv << 3
	}
	if i&1 != 0 {
		c |= lv
	}
	return c
}

// runScene assembles and runs src (ending in DI; HALT) and then frames more
// frames, and compares the last frame with want.
func runScene(t *testing.T, name, src string, frames int, want func(x, y int) uint16) {
	t.Helper()
	m := New()
	code := assembleNext(t, src)
	m.Load(0x8000, code)
	m.CPU.SetPC(0x8000)
	m.CPU.SetSP(0xBFF0)
	for i := 0; i < 100 && !(m.CPU.Halted && m.CPU.IFF1 == 0); i++ {
		m.RunFrame()
	}
	if !m.CPU.Halted {
		t.Fatalf("%s: no HALT, PC=%04X", name, m.CPU.PC())
	}
	for i := 0; i < frames; i++ {
		m.RunFrame()
	}
	bad := 0
	for y := 0; y < ScreenH; y++ {
		for x := 0; x < ScreenW; x++ {
			w := rgbOf(want(x, y))
			if got := fbAt(m, x, y); got != w {
				if bad < 5 {
					t.Errorf("%s: (%d,%d) = %v, want %v", name, x, y, got, w)
				}
				bad++
			}
		}
	}
	if bad > 0 {
		t.Errorf("%s: %d pixels differ", name, bad)
	}
}

func TestSceneLayer2Mode0Palette(t *testing.T) {
	src := `
 DI
 NEXTREG $12,9
 LD A,18
page:
 NEXTREG $56,A
 LD HL,$C000
fill:
 LD (HL),L
 INC HL
 LD C,A
 LD A,H
 OR A
 LD A,C
 JR NZ,fill
 INC A
 CP 24
 JR NZ,page
 NEXTREG $43,$10
 NEXTREG $40,5
 NEXTREG $41,$1C
 LD BC,$123B
 LD A,2
 OUT (C),A
 HALT
`
	runScene(t, "layer2 256x192", src, 1, func(x, y int) uint16 {
		sx, sy := x-32, y-32
		if sx < 0 || sx >= 256 || sy < 0 || sy >= 192 {
			return stdColour(0)
		}
		switch sx {
		case 0xE3:
			return stdColour(0)
		case 5:
			return resetPal(0x1C)
		}
		return resetPal(byte(sx))
	})
}

func TestSceneLayer2Mode1ScrollClip(t *testing.T) {
	src := `
 DI
 NEXTREG $12,9
 NEXTREG $70,$10
 LD A,18
page:
 NEXTREG $56,A
 LD HL,$C000
fill:
 LD (HL),H
 INC HL
 LD C,A
 LD A,H
 OR A
 LD A,C
 JR NZ,fill
 INC A
 CP 28
 JR NZ,page
 NEXTREG $1C,1
 NEXTREG $18,8
 NEXTREG $18,159
 NEXTREG $18,0
 NEXTREG $18,255
 NEXTREG $16,5
 NEXTREG $17,10
 NEXTREG $69,$80
 HALT
`
	runScene(t, "layer2 320x256 scroll+clip", src, 1, func(x, y int) uint16 {
		if x < 16 {
			return stdColour(0)
		}
		return resetPal(byte(0xC0 + ((x+5)%320)%32))
	})
}

var bandColours = []byte{0x03, 0x1C, 0xE0, 0xFF, 0x12, 0x49, 0x92, 0xDB}

func TestSceneCopperBands(t *testing.T) {
	var prog []byte
	ins := func(w uint16) { prog = append(prog, byte(w>>8), byte(w)) }
	for k, c := range bandColours {
		ins(0x8000 | uint16(k*24))
		ins(0x4010) // MOVE $40,16 (ULA paper 0, also the border)
		ins(0x4100 | uint16(c))
	}
	ins(0xFFFF) // WAIT 63,511: never
	var s strings.Builder
	s.WriteString(" DI\n NEXTREG $61,0\n NEXTREG $62,0\n")
	for _, b := range prog {
		fmt.Fprintf(&s, " NEXTREG $60,$%02X\n", b)
	}
	s.WriteString(" NEXTREG $62,$C0\n HALT\n")
	runScene(t, "copper bands", s.String(), 2, func(x, y int) uint16 {
		k := 7
		if y >= 32 {
			k = min(7, (y-32)/24)
		}
		return resetPal(bandColours[k])
	})
}

// spriteData returns patterns 0 (value = y*16+x), 1 (all $55) and 2 (4-bit,
// nibble = x).
func spriteData() []byte {
	var p []byte
	for i := 0; i < 256; i++ {
		p = append(p, byte(i))
	}
	for i := 0; i < 256; i++ {
		p = append(p, 0x55)
	}
	for i := 0; i < 128; i++ {
		k := byte(i & 7)
		p = append(p, (2*k)<<4|(2*k+1))
	}
	return p
}

func spriteScene(t *testing.T, ctl byte) {
	attrs := []byte{
		40, 40, 0x00, 0x80, // 0: plain (4 bytes)
		70, 40, 0x04, 0x80, // 1: Y mirror
		100, 40, 0x0A, 0x80, // 2: X mirror + rotate
		130, 40, 0x00, 0xC1, 0x10, // 3: pattern 1, X scale x4
		40, 80, 0x50, 0xC2, 0x80, // 4: pattern 2 as 4-bit, palette offset 5
		48, 88, 0x00, 0x81, // 5: pattern 1 overlapping sprite 4
	}
	pats := spriteData()
	src := fmt.Sprintf(`
 DI
 LD BC,$303B
 XOR A
 OUT (C),A
 LD HL,pats
 LD BC,$005B
 OTIR
 OTIR
 LD B,128
 OTIR
 LD HL,attrs
 LD BC,$%02X57
 OTIR
 NEXTREG $15,$%02X
 HALT
pats:
%sattrs:
%s`, len(attrs), ctl, db(pats), db(attrs))
	zeroTop := ctl&0x40 != 0
	runScene(t, fmt.Sprintf("sprites $15=%02X", ctl), src, 1, func(x, y int) uint16 {
		type hit struct {
			v  byte
			ok bool
		}
		var layers []hit // in sprite order
		in := func(x0, y0, w, h int) (int, int, bool) {
			return x - x0, y - y0, x >= x0 && x < x0+w && y >= y0 && y < y0+h
		}
		if dx, dy, ok := in(40, 40, 16, 16); ok {
			v := byte(dy*16 + dx)
			layers = append(layers, hit{v, v != 0xE3})
		}
		if dx, dy, ok := in(70, 40, 16, 16); ok {
			v := byte((15-dy)*16 + dx)
			layers = append(layers, hit{v, v != 0xE3})
		}
		if dx, dy, ok := in(100, 40, 16, 16); ok { // rotate then X mirror = transpose
			v := byte(dx*16 + dy)
			layers = append(layers, hit{v, v != 0xE3})
		}
		if _, _, ok := in(130, 40, 64, 16); ok {
			layers = append(layers, hit{0x55, true})
		}
		if dx, _, ok := in(40, 80, 16, 16); ok {
			layers = append(layers, hit{byte(0x50 | dx), dx != 3})
		}
		if _, _, ok := in(48, 88, 16, 16); ok {
			layers = append(layers, hit{0x55, true})
		}
		var top *hit
		for i := range layers {
			if !layers[i].ok {
				continue
			}
			if top == nil || !zeroTop {
				top = &layers[i]
			}
		}
		if top == nil {
			return stdColour(0)
		}
		return resetPal(top.v)
	})
}

func TestSceneSprites(t *testing.T) {
	spriteScene(t, 0x03) // visible, over border, highest number on top
	spriteScene(t, 0x43) // sprite 0 on top
}

func TestSceneTilemap(t *testing.T) {
	var defs []byte
	for n := 0; n < 4; n++ {
		for i := 0; i < 32; i++ {
			defs = append(defs, byte(n)<<4|byte(n))
		}
	}
	src := fmt.Sprintf(`
 DI
 LD HL,defs
 LD DE,$7800
 LD BC,128
 LDIR
 LD HL,$6C00
 LD D,0          ; row
row:
 LD E,0          ; column
col:
 LD A,D
 ADD A,E
 AND 3
 LD (HL),A
 INC HL
 INC E
 LD A,E
 CP 40
 JR NZ,col
 INC D
 LD A,D
 CP 32
 JR NZ,row
 NEXTREG $6F,$38
 NEXTREG $6C,$30
 NEXTREG $31,4
 NEXTREG $6B,$A0
 HALT
defs:
%s`, db(defs))
	runScene(t, "tilemap 40x32 no attributes", src, 1, func(x, y int) uint16 {
		sy := (y + 4) & 255
		n := (x/8 + sy/8) & 3
		return resetPal(byte(0x30 | n))
	})
}

func layerScene(t *testing.T, order byte) {
	src := fmt.Sprintf(`
 DI
 NEXTREG $12,9
 LD A,18
page:
 NEXTREG $56,A
 LD HL,$C000
 LD DE,$C001
 LD BC,$1FFF
 LD (HL),$10
 LDIR
 INC A
 CP 24
 JR NZ,page
 NEXTREG $56,18
 LD HL,$C000
 LD DE,$C001
 LD BC,$0FFF
 LD (HL),$E3
 LDIR
 LD HL,$5800
 LD DE,$5801
 LD BC,767
 LD (HL),$08
 LDIR
 LD BC,$303B
 XOR A
 OUT (C),A
 LD B,0
 LD A,$1C
pat:
 OUT ($5B),A
 DJNZ pat
 LD A,40
 OUT ($57),A
 OUT ($57),A
 XOR A
 OUT ($57),A
 LD A,$80
 OUT ($57),A
 NEXTREG $69,$80
 NEXTREG $15,$%02X
 HALT
`, 1|order<<2)
	runScene(t, fmt.Sprintf("layer order %d", order), src, 1, func(x, y int) uint16 {
		sx, sy := x-32, y-32
		inside := sx >= 0 && sx < 256 && sy >= 0 && sy < 192
		u := stdColour(0)
		if inside {
			u = stdColour(1)
		}
		var s, l *uint16
		sc, lc := resetPal(0x1C), resetPal(0x10)
		if x >= 40 && x < 56 && y >= 40 && y < 56 {
			s = &sc
		}
		if inside && sy >= 16 {
			l = &lc
		}
		pick := func(o ...*uint16) uint16 {
			for _, p := range o {
				if p != nil {
					return *p
				}
			}
			return u
		}
		switch order {
		case 0:
			return pick(s, l)
		case 1:
			return pick(l, s)
		case 2, 4:
			if order == 4 {
				return u
			}
			return pick(s)
		case 3:
			return pick(l)
		}
		return u
	})
}

func TestSceneLayerOrder(t *testing.T) {
	for _, o := range []byte{0, 1, 2, 3, 4, 5} {
		layerScene(t, o)
	}
}
