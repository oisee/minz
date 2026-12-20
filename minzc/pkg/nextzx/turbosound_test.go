package nextzx

import (
	"math"
	"testing"
)

// tsReg writes AY register r = v through ports $FFFD/$BFFD.
func tsReg(m *Machine, r, v byte) {
	m.out(0xFFFD, r)
	m.out(0xBFFD, v)
}

// NextReg $08 bit 1 gates the TurboSound chip select (turbosound.vhd): with
// it set, %1LR111cc on $FFFD selects an AY; with it clear the select is
// ignored and the selected AY stays ("frozen", nextreg.txt $08).
func TestTurboSoundEnableSelect(t *testing.T) {
	for _, c := range []struct {
		r08  byte
		want int // the AY that receives the write after selecting AY2
	}{{0x02, 1}, {0x00, 0}} {
		m := New()
		m.SetNextReg(0x08, c.r08)
		m.out(0xFFFD, 0xFE) // select AY2
		tsReg(m, 8, 13)
		for i := range m.AY {
			want := byte(0)
			if i == c.want {
				want = 13
			}
			if got := m.AY[i].ReadRegister(8); got != want {
				t.Errorf("$08=%02X: AY%d register 8 = %d, want %d", c.r08, i+1, got, want)
			}
		}
	}
	// select AY2, disable, select AY3: AY2 stays selected
	m := New()
	m.out(0xFFFD, 0xFE)
	m.SetNextReg(0x08, 0x00)
	m.out(0xFFFD, 0xFD)
	tsReg(m, 9, 7)
	if m.AY[1].ReadRegister(9) != 7 || m.AY[2].ReadRegister(9) != 0 {
		t.Fatalf("frozen select: AY2 %d AY3 %d", m.AY[1].ReadRegister(9), m.AY[2].ReadRegister(9))
	}
	// enabling again makes the select work
	m.SetNextReg(0x08, 0x02)
	m.out(0xFFFD, 0xFD)
	tsReg(m, 9, 5)
	if m.AY[2].ReadRegister(9) != 5 {
		t.Fatalf("select after re-enable: AY3 %d", m.AY[2].ReadRegister(9))
	}
}

// With TurboSound disabled only the selected AY is heard.
func TestTurboSoundEnableMix(t *testing.T) {
	energy := func(r08 byte) float64 {
		m := New()
		// AY1: tone on channel A at full volume
		tsReg(m, 0, 0x40)
		tsReg(m, 1, 0)
		tsReg(m, 7, 0x3E)
		tsReg(m, 8, 15)
		m.out(0xFFFD, 0xFE) // AY2 selected, silent
		m.SetNextReg(0x08, r08)
		m.Load(0x8000, []byte{0xF3, 0x18, 0xFE}) // DI; JR $
		m.CPU.SetPC(0x8000)
		m.RunFrame()
		m.RunFrame()
		l, _ := m.FrameAudio()
		var mean, e float64
		for _, v := range l {
			mean += v
		}
		mean /= float64(len(l))
		for _, v := range l {
			e += (v - mean) * (v - mean)
		}
		return math.Sqrt(e / float64(len(l)))
	}
	on, off := energy(0x02), energy(0x00)
	if on < 0.01 || off > 1e-9 {
		t.Fatalf("AY1 tone level with TurboSound on %g, off (AY2 selected) %g", on, off)
	}
}

// Reset value: the core resets $08 bit 1 to 0, the firmware sets it from
// config.ini "turbosound" (default 1). New() starts as the firmware leaves
// it; a card boot takes the card's setting.
func TestTurboSoundEnableReset(t *testing.T) {
	if New().Regs[0x08]&0x02 == 0 {
		t.Fatal("New: TurboSound disabled, want the firmware default (enabled)")
	}
	menu := []byte("menu=Next,2,8,a.rom,b.rom\n")
	for _, c := range []struct {
		cfg  string
		want byte
	}{{"", 0x02}, {"turbosound=1\n", 0x02}, {"turbosound=0\n", 0x00}} {
		bc, err := ParseBootConfig([]byte(c.cfg), menu)
		if err != nil {
			t.Fatal(err)
		}
		var got byte = 0xFF
		for _, rv := range bc.fwRegs() {
			if rv[0] == 0x08 {
				got = rv[1] & 0x02
			}
		}
		if got != c.want {
			t.Errorf("config %q: $08 bit 1 = %02X, want %02X", c.cfg, got, c.want)
		}
	}
	// a soft reset keeps $08 (zxnext.vhd: not in the reset branch)
	m := New()
	m.SetNextReg(0x08, 0x00)
	m.softReset()
	if m.Regs[0x08]&0x02 != 0 {
		t.Fatal("soft reset changed $08 bit 1")
	}
}
