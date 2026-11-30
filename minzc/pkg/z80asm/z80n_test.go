package z80asm

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/minz/minzc/pkg/z80n"
)

// z80nSample writes a table row with concrete operands and returns the
// expected encoding.
func z80nSample(in z80n.Instr) (string, []byte) {
	enc := []byte{0xED, in.Opcode}
	switch in.Operand {
	case z80n.OpImm8:
		return strings.Replace(in.Mnemonic, " n", " $A5", 1), append(enc, 0xA5)
	case z80n.OpImm16LE:
		return strings.Replace(in.Mnemonic, ",nn", ",$1234", 1), append(enc, 0x34, 0x12)
	case z80n.OpImm16BE:
		return "PUSH $1234", append(enc, 0x12, 0x34)
	case z80n.OpRegImm8:
		return "NEXTREG $50,$20", append(enc, 0x50, 0x20)
	case z80n.OpReg:
		return "NEXTREG $57,A", append(enc, 0x57)
	}
	return in.Mnemonic, enc
}

func assembleZ80N(t *testing.T, z80nMode bool, src string) (*Result, error) {
	t.Helper()
	a := NewAssembler()
	if z80nMode {
		if err := a.SetTarget(TargetZXNext); err != nil {
			t.Fatal(err)
		}
	}
	res, err := a.AssembleString("ORG $8000\n" + src)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	return res, err
}

// Every row of the Z80N table assembles to its table encoding under the
// z80n target, and is refused (with a message naming the target) without it.
func TestZ80NEncodings(t *testing.T) {
	for _, in := range z80n.Table {
		src, want := z80nSample(in)
		res, err := assembleZ80N(t, true, src)
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if !bytes.Equal(res.Binary, want) {
			t.Errorf("%s: got % X want % X", src, res.Binary, want)
		}
		if len(want) != in.Size() {
			t.Errorf("%s: size %d, table %d", src, len(want), in.Size())
		}
		if _, err := assembleZ80N(t, false, src); err == nil || !strings.Contains(err.Error(), "Z80N") {
			t.Errorf("%s: plain Z80 must refuse with a Z80N message, got %v", src, err)
		}
	}
}

func TestZ80NSpellingsAndQuirks(t *testing.T) {
	cases := []struct {
		src  string
		want []byte
	}{
		{"MUL", []byte{0xED, 0x30}},
		{"mul d, e", []byte{0xED, 0x30}},
		{"MIRROR", []byte{0xED, 0x24}},
		{"PUSH $00FF", []byte{0xED, 0x8A, 0x00, 0xFF}},     // big-endian operand
		{"ADD HL, $00FF", []byte{0xED, 0x34, 0xFF, 0x00}},  // little-endian
		{"ADD DE, -1", []byte{0xED, 0x35, 0xFF, 0xFF}},     // two's complement
		{"NEXTREG $07, 3", []byte{0xED, 0x91, 0x07, 0x03}}, // register first
		{"TEST 0", []byte{0xED, 0x27, 0x00}},
		{"JP (C)", []byte{0xED, 0x98}},
		{"PUSH lbl\nlbl: NOP", []byte{0xED, 0x8A, 0x80, 0x04, 0x00}}, // forward reference
		// Z80 forms keep their Z80 encodings in z80n mode.
		{"ADD HL, BC", []byte{0x09}},
		{"PUSH HL", []byte{0xE5}},
		{"JP (HL)", []byte{0xE9}},
		{"ADD A, 5", []byte{0xC6, 0x05}},
		{"OUT (C), A", []byte{0xED, 0x79}},
	}
	for _, c := range cases {
		res, err := assembleZ80N(t, true, c.src)
		if err != nil {
			t.Errorf("%q: %v", c.src, err)
			continue
		}
		if !bytes.Equal(res.Binary, c.want) {
			t.Errorf("%q: got % X want % X", c.src, res.Binary, c.want)
		}
	}
	// Out-of-range byte operand is refused, not truncated.
	if _, err := assembleZ80N(t, true, "TEST 300"); err == nil {
		t.Error("TEST 300 must be refused")
	}
	// Plain Z80 assembly is untouched by the Z80N table: a Z80 program gives
	// the same bytes in both modes.
	src := "LD HL, 1\nADD HL, DE\nPUSH BC\nJP (IX)\nIN A, (C)\nNEG\n"
	a, err1 := assembleZ80N(t, false, src)
	b, err2 := assembleZ80N(t, true, src)
	if err1 != nil || err2 != nil || !bytes.Equal(a.Binary, b.Binary) {
		t.Fatalf("Z80 program differs between modes: %v %v", err1, err2)
	}
	_ = fmt.Sprint
}
