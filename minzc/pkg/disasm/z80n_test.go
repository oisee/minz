package disasm_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/disasm"
	"github.com/minz/minzc/pkg/z80asm"
	"github.com/minz/minzc/pkg/z80n"
)

func asmNext(t *testing.T, src string) []byte {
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
		t.Fatalf("%q: %v", src, err)
	}
	return res.Binary
}

// Every Z80N instruction, for every operand byte pattern below, survives
// bytes -> text -> bytes; plain Z80 decoding is unchanged (DB / Z80 ED forms).
func TestZ80NRoundTrip(t *testing.T) {
	disasm.Z80N = true
	defer func() { disasm.Z80N = false }()
	operandBytes := [][2]byte{{0x00, 0x00}, {0x12, 0x34}, {0xFF, 0x80}, {0x7F, 0x01}}
	for _, in := range z80n.Table {
		for _, ob := range operandBytes {
			code := []byte{0xED, in.Opcode, ob[0], ob[1]}[:in.Size()]
			text, size := disasm.Disasm(append(code, 0, 0), 0x8000)
			if size != in.Size() {
				t.Errorf("% X: size %d want %d (%s)", code, size, in.Size(), text)
				continue
			}
			if got := asmNext(t, text); !bytes.Equal(got, code) {
				t.Errorf("% X -> %q -> % X", code, text, got)
			}
		}
	}
	// Byte-order quirks read back as written.
	for src, want := range map[string]string{
		"PUSH $1234":      "PUSH $1234",
		"ADD HL,$1234":    "ADD HL,$1234",
		"NEXTREG $50,$20": "NEXTREG $50,$20",
		"NEXTREG $52,A":   "NEXTREG $52,A",
		"TEST $0F":        "TEST $0F",
	} {
		if text, _ := disasm.Disasm(asmNext(t, src), 0x8000); text != want {
			t.Errorf("%s -> %q want %q", src, text, want)
		}
	}
}

func TestZ80NOffDecodesAsZ80(t *testing.T) {
	disasm.Z80N = false
	for _, in := range z80n.Table {
		text, size := disasm.Disasm([]byte{0xED, in.Opcode, 0, 0}, 0)
		if size != 2 || !strings.HasPrefix(text, "DB $ED") {
			t.Errorf("ED %02X without --z80n: %q size %d", in.Opcode, text, size)
		}
	}
	// A Z80 ED instruction is unchanged in either mode.
	for _, mode := range []bool{false, true} {
		disasm.Z80N = mode
		if text, size := disasm.Disasm([]byte{0xED, 0xB0}, 0); text != "LDIR" || size != 2 {
			t.Errorf("z80n=%v: LDIR -> %q", mode, text)
		}
	}
	disasm.Z80N = false
}
