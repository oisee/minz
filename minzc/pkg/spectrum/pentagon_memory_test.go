package spectrum

import "testing"

// pageCode writes signature byte p at $C000 of every page p selected by the
// given $7FFD values (and $EFF7 first, if eff7 >= 0), then HALTs.
func pageCode(eff7 int, vals []byte) []byte {
	var code []byte
	if eff7 >= 0 {
		code = append(code, out(0xEFF7, byte(eff7))...)
	}
	for i, v := range vals {
		code = append(code, out(0x7FFD, v)...)
		code = append(code, 0x3E, byte(i), 0x32, 0x00, 0xC0) // LD A,i; LD ($C000),A
	}
	return append(code, 0x76)
}

func TestPentagonMemoryPageBits(t *testing.T) {
	for _, tc := range []struct {
		kb   int
		eff7 int
		val  byte
		want int // physical page
	}{
		{512, -1, 0x03, 3},
		{512, -1, 0x43, 11}, // bit 6 -> page bit 3
		{512, -1, 0x83, 19}, // bit 7 -> page bit 4
		{512, -1, 0xC7, 31},
		{256, -1, 0xC7, 15},  // 256: bit 7 ignored
		{1024, -1, 0x27, 39}, // 1024 mode after reset: bit 5 -> page bit 5
		{1024, -1, 0xE7, 63},
		{1024, 0x04, 0xC7, 31}, // $EFF7 bit 2: 128K mode
	} {
		m, err := NewPentagon(nil, nil, tc.kb)
		if err != nil {
			t.Fatal(err)
		}
		code := pageCode(tc.eff7, []byte{tc.val})
		code[len(code)-5] = 0xA5 // signature value
		runCode(t, m, code)
		if g := m.Memory.PageHi(); g != tc.want {
			t.Errorf("%d KB, $7FFD=%02X: page %d, want %d", tc.kb, tc.val, g, tc.want)
		}
		if g := m.Memory.ReadRAMDirect(tc.want, 0); g != 0xA5 {
			t.Errorf("%d KB, $7FFD=%02X: page %d holds %02X", tc.kb, tc.val, tc.want, g)
		}
	}
}

// In 1024 mode bit 5 is a page bit, not the lock; in 128K mode it locks.
func TestPentagon1024LockOnlyIn128Mode(t *testing.T) {
	m, _ := NewPentagon(nil, nil, 1024)
	runCode(t, m, pageCode(-1, []byte{0x20, 0x01}))
	if g := m.Memory.PageHi(); g != 1 {
		t.Errorf("1024 mode: page %d after $20,$01, want 1 (no lock)", g)
	}
	m, _ = NewPentagon(nil, nil, 1024)
	runCode(t, m, pageCode(0x04, []byte{0x20, 0x01}))
	if g := m.Memory.PageHi(); g != 0 {
		t.Errorf("128K mode: page %d after lock, want 0", g)
	}
}

// Memory sizing by signatures: page numbers beyond the fitted RAM wrap.
func TestPentagonMemoryWrapsForSizing(t *testing.T) {
	for kb, top := range map[int]int{128: 8, 256: 16, 512: 32} {
		m, _ := NewPentagon(nil, nil, kb)
		vals := make([]byte, 32)
		for p := range vals {
			vals[p] = byte(p&7) | byte(p>>3&1)<<6 | byte(p>>4&1)<<7
		}
		runCode(t, m, pageCode(-1, vals))
		// page 0 was last written by the highest logical page that aliases it
		if g := int(m.Memory.ReadRAMDirect(0, 0)); g != 32-top {
			t.Errorf("%d KB: page 0 signature %d, want %d", kb, g, 32-top)
		}
	}
	if _, err := NewPentagon(nil, nil, 384); err == nil {
		t.Error("384 KB accepted")
	}
}
