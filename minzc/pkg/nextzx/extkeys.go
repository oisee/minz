package nextzx

// The Next keyboard's extra keys: NextRegs $B0/$B1 and their entries in
// the 8x5 matrix.
//
// Sources: nextreg.txt ($B0, $B1, $68 bit 4) and the core's zxnext.vhd
// (the $B0/$B1 read-back of i_KBD_EXTENDED_KEYS) and membrane.vhd
// (o_extended_keys: 1 = pressed; matrix_work_ex / matrix_state_ex: the
// key combination each extra key enters into the matrix; i_cancel_extended
// _entries = NextReg $68 bit 4 stops those entries), commit b047011d. A
// PS/2 keyboard reaches the same membrane state (keymaps.vhd: arrows,
// Backspace = DELETE, ...), so it sets the same bits.
//
// Bits of SetExtendedKeys: bits 7-0 read as $B0, bits 15-8 as $B1.

// Extended key bits for SetExtendedKeys.
const (
	ExtRight     = 1 << 0 // $B0 bit 0
	ExtLeft      = 1 << 1
	ExtDown      = 1 << 2
	ExtUp        = 1 << 3
	ExtPeriod    = 1 << 4 // .
	ExtComma     = 1 << 5 // ,
	ExtQuote     = 1 << 6 // "
	ExtSemicolon = 1 << 7 // ;
	ExtExtend    = 1 << 8 // $B1 bit 0
	ExtCapsLock  = 1 << 9
	ExtGraph     = 1 << 10
	ExtTrueVideo = 1 << 11
	ExtInvVideo  = 1 << 12
	ExtBreak     = 1 << 13
	ExtEdit      = 1 << 14
	ExtDelete    = 1 << 15
)

// extMatrix is the matrix combination of each extended key, as (row, bit)
// pairs: CAPS SHIFT = (0,0), SYMBOL SHIFT = (7,1) (membrane.vhd
// matrix_work_ex: UP = CS+7, DOWN = CS+6, LEFT = CS+5, RIGHT = CS+8,
// DELETE = CS+0, EDIT = CS+1, BREAK = CS+SPACE, INV = CS+4, TRUE = CS+3,
// GRAPH = CS+9, CAPS LOCK = CS+2, EXTEND = CS+SS, ; = SS+O, " = SS+P,
// , = SS+N, . = SS+M).
var extMatrix = [16][2][2]byte{
	{{0, 0}, {4, 2}}, // RIGHT
	{{0, 0}, {3, 4}}, // LEFT
	{{0, 0}, {4, 4}}, // DOWN
	{{0, 0}, {4, 3}}, // UP
	{{7, 1}, {7, 2}}, // .
	{{7, 1}, {7, 3}}, // ,
	{{7, 1}, {5, 0}}, // "
	{{7, 1}, {5, 1}}, // ;
	{{0, 0}, {7, 1}}, // EXTEND
	{{0, 0}, {3, 1}}, // CAPS LOCK
	{{0, 0}, {4, 1}}, // GRAPH
	{{0, 0}, {3, 2}}, // TRUE VIDEO
	{{0, 0}, {3, 3}}, // INV VIDEO
	{{0, 0}, {7, 0}}, // BREAK
	{{0, 0}, {3, 0}}, // EDIT
	{{0, 0}, {4, 0}}, // DELETE
}

// SetExtendedKeys sets the pressed extra keys (Ext* bits): they read in
// $B0/$B1 and, unless NextReg $68 bit 4 is set, press their combination in
// the key matrix as well.
func (m *Machine) SetExtendedKeys(mask uint16) {
	m.extKeys = mask
	m.extRows = [8]byte{}
	for k := 0; k < 16; k++ {
		if mask>>k&1 != 0 {
			for _, rb := range extMatrix[k] {
				m.extRows[rb[0]] |= 1 << rb[1]
			}
		}
	}
}

// keyRead is the port $FE key read for address high byte hi (0 = pressed).
func (m *Machine) keyRead(hi byte) byte {
	v := m.keys.Read(hi)
	if m.extKeys != 0 && m.Regs[0x68]&0x10 == 0 {
		for r := 0; r < 8; r++ {
			if hi>>r&1 == 0 {
				v &^= m.extRows[r]
			}
		}
	}
	return v
}
