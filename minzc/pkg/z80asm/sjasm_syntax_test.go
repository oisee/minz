package z80asm

import (
	"bytes"
	"strings"
	"testing"
)

// assembleZX assembles src for the ZX Spectrum target and returns the result
// and the first final-pass error, if any.
func assembleZX(t *testing.T, src string) (*Result, string) {
	t.Helper()
	a := NewAssembler()
	if err := a.SetTarget(TargetZXSpectrum); err != nil {
		t.Fatal(err)
	}
	res, err := a.AssembleString(src)
	if err != nil {
		return nil, err.Error()
	}
	if len(res.Errors) > 0 {
		return res, res.Errors[0].Message
	}
	return res, ""
}

func mustAssemble(t *testing.T, src string) []byte {
	t.Helper()
	a := NewAssembler()
	res, err := a.AssembleString(src)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	if len(res.Errors) > 0 {
		t.Fatalf("assemble: line %d: %s", res.Errors[0].Line, res.Errors[0].Message)
	}
	return res.Binary
}

// TestIndexDisplacementExpressions: (IX+d) / (IY+d) take a symbol or an
// expression as the displacement, forward symbols included, and blanks
// inside the parentheses. Bytes checked against sjasmplus 1.21.1.
func TestIndexDisplacementExpressions(t *testing.T) {
	got := mustAssemble(t, `    ORG $8000
ENT_X EQU 3
OFF EQU 4
SIZE EQU 6
    LD A,(IX+ENT_X)
    LD A,(IY+OFF+1)
    LD A,(IX-SIZE)
    LD A,(ix + 0)
    LD (IX+FWD),5
    LD A,(IX-SIZE+1)
    LD A,(IXTAB)
    RET
FWD EQU 7
IXTAB: DB 0
`)
	want := []byte{0xDD, 0x7E, 0x03, 0xFD, 0x7E, 0x05, 0xDD, 0x7E, 0xFA, 0xDD, 0x7E, 0x00,
		0xDD, 0x36, 0x07, 0x05, 0xDD, 0x7E, 0xFB, 0x3A, 0x17, 0x80, 0xC9, 0x00}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % X\nwant % X", got, want)
	}
	a := NewAssembler()
	res, _ := a.AssembleString("    ORG $8000\nBIG EQU 200\n    LD A,(IX+BIG)\n")
	if res == nil || len(res.Errors) == 0 {
		t.Fatal("an out-of-range displacement must be an error")
	}
}

// TestIndexCopyFormsAssembleAsOneInstruction: RL (IX+5),H is the
// undocumented DD CB 05 14 (rotate and copy to H). It used to be split by the
// multi-argument expansion into RL (IX+5) and RL H. Bytes as sjasmplus.
func TestIndexCopyFormsAssembleAsOneInstruction(t *testing.T) {
	got := mustAssemble(t, `    ORG $8000
    RL (IX+5),H
    RLC (IY-2),B
    SRL (IX+1),A
    SLL (IY+0),L
    RES 3,(IX+4),C
    SET 7,(IY-1),E
    RL (IX+5)
    SRL A,A
`)
	want := []byte{0xDD, 0xCB, 0x05, 0x14, 0xFD, 0xCB, 0xFE, 0x00, 0xDD, 0xCB, 0x01, 0x3F,
		0xFD, 0xCB, 0x00, 0x35, 0xDD, 0xCB, 0x04, 0x99, 0xFD, 0xCB, 0xFF, 0xFB,
		0xDD, 0xCB, 0x05, 0x16, 0xCB, 0x3F, 0xCB, 0x3F}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % X\nwant % X", got, want)
	}
}

// TestSjasmplusExpressionOperators: LOW/HIGH in both spellings, unary minus
// on a symbol or after another operator, and comparisons (true = -1, as in
// sjasmplus). This and the next test's bytes match sjasmplus 1.21.1.
func TestSjasmplusExpressionOperators(t *testing.T) {
	got := mustAssemble(t, `    ORG $8000
NOTE EQU $1234
R EQU 18
    LD E,LOW NOTE
    LD E,HIGH NOTE
    LD A,LOW(NOTE)+1
    LD A,HIGH(NOTE+$100)
    LD A,-R
    LD A,2*-R+40
    LD A,5--1
    LD A,-(R+2)
    LD A,(3<=4)&7
    LD A,1|(R==19)
`)
	want := []byte{0x1E, 0x34, 0x1E, 0x12, 0x3E, 0x35, 0x3E, 0x13, 0x3E, 0xEE,
		0x3E, 0x04, 0x3E, 0x06, 0x3E, 0xEC, 0x3E, 0x07, 0x3E, 0x01}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % X\nwant % X", got, want)
	}
}

// TestMultipleStatementsPerLine: "ld a,1 : ld b,a" is two instructions; a
// leading label stays with the first; colons in quotes or comments do not
// split.
func TestMultipleStatementsPerLine(t *testing.T) {
	got := mustAssemble(t, `    ORG $8000
    ld a,1 : ld b,a : nop
lbl: ld c,':' : jr lbl ; comment: not a statement
    DB "a:b" : ret
K: EQU 5
    ld a,K
`)
	want := []byte{0x3E, 0x01, 0x47, 0x00, 0x0E, ':', 0x18, 0xFC, 'a', ':', 'b', 0xC9, 0x3E, 0x05}
	if !bytes.Equal(got, want) {
		t.Fatalf("got % X\nwant % X", got, want)
	}
}

// TestDisplayAndAssert: DISPLAY keeps the final pass's text in sjasmplus
// format; ASSERT fails with its message when false, forward symbols included.
func TestDisplayAndAssert(t *testing.T) {
	res, msg := assembleZX(t, `    ORG $8000
start:
    DISPLAY "size: ", /D, end - start, " bytes at ", start
    ASSERT end - start <= 2, "fits"
    nop : nop
end:
`)
	if msg != "" {
		t.Fatalf("unexpected error: %s", msg)
	}
	if len(res.Display) != 1 || res.Display[0] != "size: 2 bytes at 0x8000" {
		t.Fatalf("display = %q", res.Display)
	}
	_, msg = assembleZX(t, `    ORG $8000
start:
    ASSERT end - start <= 1, "too big"
    nop : nop
end:
`)
	if !strings.Contains(msg, "assertion failed: end - start <= 1: too big") {
		t.Fatalf("got %q", msg)
	}
}

// TestDeviceSavesnaLua: DEVICE accepts Spectrum devices, SAVESNA sets the
// snapshot's entry point (the file name is not written), and LUA blocks are
// refused with a reason, as one error, not one per Lua line.
func TestDeviceSavesnaLua(t *testing.T) {
	res, msg := assembleZX(t, `    DEVICE ZXSPECTRUM48
    ORG $8000
    nop
go: ret
    SAVESNA "out.sna", go
`)
	if msg != "" {
		t.Fatalf("unexpected error: %s", msg)
	}
	if res.EntryPoint != 0x8001 {
		t.Fatalf("entry point $%04X, want $8001", res.EntryPoint)
	}
	if _, msg = assembleZX(t, "    DEVICE AMSTRADCPC464\n"); !strings.Contains(msg, "DEVICE AMSTRADCPC464 is not supported") {
		t.Fatalf("got %q", msg)
	}
	if _, msg = assembleZX(t, "    ORG $8000\n    SAVESNA \"x.sna\", $8000\n"); !strings.Contains(msg, "SAVESNA needs a ZX Spectrum DEVICE") {
		t.Fatalf("got %q", msg)
	}
	res, msg = assembleZX(t, `    ORG $8000
    LUA ALLPASS
    for i = 0, 3 do sj.add_byte(i) end -- ; "quotes" : colons
    ENDLUA
    nop
`)
	if !strings.Contains(msg, "LUA blocks are not supported by mza") || res == nil || len(res.Errors) != 1 || res.Errors[0].Line != 2 {
		t.Fatalf("got %q", msg)
	}
	if _, msg = assembleZX(t, "    ORG $8000\n    SAVEBIN \"x\", $8000, 1\n"); !strings.Contains(msg, "unsupported directive SAVEBIN") {
		t.Fatalf("got %q", msg)
	}
}

// TestPredefinedTargetSymbol: a source may define a symbol the target
// predefines when the value agrees; a different value is an error naming
// both values.
func TestPredefinedTargetSymbol(t *testing.T) {
	if _, msg := assembleZX(t, "ATTR_BASE EQU $5800\n    ORG $8000\n    ld hl,ATTR_BASE\n"); msg != "" {
		t.Fatalf("same value: %s", msg)
	}
	_, msg := assembleZX(t, "ATTR_BASE EQU $5980\n    ORG $8000\n    ld hl,ATTR_BASE\n")
	if !strings.Contains(msg, "ATTR_BASE' = $5980 conflicts with") || !strings.Contains(msg, "predefined ATTR_BASE = $5800") {
		t.Fatalf("different value: %q", msg)
	}
	// Defining it twice in the source is still a redefinition.
	if _, msg := assembleZX(t, "ATTR_BASE EQU $5800\nATTR_BASE EQU $5800\n"); !strings.Contains(msg, "already defined") {
		t.Fatalf("twice: %q", msg)
	}
}
