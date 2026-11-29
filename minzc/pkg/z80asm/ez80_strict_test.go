package z80asm

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
)

func assembleEZ80(t *testing.T, adl int, src string) (*Result, string) {
	t.Helper()
	r, err := NewAssembler().AssembleString(fmt.Sprintf(".ASSUME ADL=%d\nORG $1000\n%s\n", adl, src))
	if err != nil {
		return nil, err.Error()
	}
	var msgs []string
	for _, e := range r.Errors {
		msgs = append(msgs, e.Error())
	}
	return r, strings.Join(msgs, "; ")
}

// Each refusal names its reason.
func TestEZ80StrictRefusals(t *testing.T) {
	for _, tc := range []struct {
		adl       int
		src, want string
	}{
		{1, "SLL B", "traps on its Z80 encoding CB 30"},
		{0, "SLL (HL)", "traps on its Z80 encoding CB 36"},
		{1, "IN F,(C)", "traps on its Z80 encoding ED 70"},
		{1, "OUT (C),0", "traps on its Z80 encoding ED 71"},
		{1, "LD B,B", "is the eZ80 .SIS suffix"},
		{0, "LD C,C", "is the eZ80 .LIS suffix"},
		{1, "LD D,D", "is the eZ80 .SIL suffix"},
		{0, "LD E,E", "is the eZ80 .LIL suffix"},
		{1, "LD.LIL A,B", "takes no memory-mode suffix"},
		{1, "NOP.S", "takes no memory-mode suffix"},
		{0, "JR.L $+2", "takes no memory-mode suffix"},
		{1, "JP.SIL $1234", "illegal suffix for JP Mmn"},
		{0, "JP.L $1234", ".L completes to .LIS in ADL=0"},
		{1, "RET.S", "illegal suffix for RET"},
		{1, "LD.FOO A,B", "unknown suffix .FOO"},
		{0, "LD HL,$123456", "does not fit the 16-bit operand"},
		{1, "LD.SIS HL,$040000", "does not fit the 16-bit operand"},
		{1, "LD A,($1000000)", "does not fit the 24-bit operand"},
		{1, "LD A,256", "does not fit the 8-bit operand"},
		{1, "LD A,-129", "does not fit the 8-bit operand"},
		{1, "LD (IX+128),A", "outside -128..127"},
		{1, "OUT ($100),A", "port 256 is outside 0..255"},
		{1, "JR $+200", "relative jump out of range"},
		{0, "DJNZ $-200", "relative jump out of range"},
		{1, "BIT 8,A", "BIT accepts 0, 1, 2, 3, 4, 5, 6, 7"},
		{1, "RST $09", "RST accepts 00h"},
		{1, "ORG $1000000", "24-bit address space"},
	} {
		if _, msg := assembleEZ80(t, tc.adl, tc.src); !strings.Contains(msg, tc.want) {
			t.Errorf("ADL%d %s: got %q, want %q", tc.adl, tc.src, msg, tc.want)
		}
	}
}

// Negative immediates sign-extend to the operand width; JRS still promotes.
func TestEZ80OperandWidths(t *testing.T) {
	for _, tc := range []struct {
		adl       int
		src, want string
	}{
		{1, "LD DE,-2", "11 FE FF FF"},
		{1, "LD.SIS DE,-2", "40 11 FE FF"},
		{0, "LD DE,-2", "11 FE FF"},
		{0, "LD.LIL DE,-2", "5B 11 FE FF FF"},
		{0, "LD.IL DE,-2", "52 11 FE FF FF"},
		{1, "LD.IS DE,$FFFF", "49 11 FF FF"},
		{1, "LD A,-1", "3E FF"},
		{1, "LD (IX-128),-128", "DD 36 80 80"},
		{1, "CALL.IS $1234", "49 CD 34 12"},
		{0, "CALL.IS $1234", "40 CD 34 12"},
		{1, "RST.LIL 08h", "5B CF"},
		{1, "ld.lil hl,0x123456", "5B 21 56 34 12"},
		{1, "LD A,0FFh", "3E FF"},
		{1, "JRS $+200", "C3 C8 10 00"},
		{0, "JRS NZ,$+200", "C2 C8 10"},
		{1, "LD BC,(IX+3)", "DD 07 03"},
		{1, "LD (IY-1),DE", "FD 1F FF"},
		{1, "LD IX,(IY+2)", "FD 31 02"},
		{1, "LD HL,(HL)", "ED 27"},
		{1, "LD (HL),BC", "ED 0F"},
		{1, "TST A,(HL)", "ED 34"},
		{1, "TST (HL)", "ED 34"},
		{1, "LD MB,A", "ED 6D"},
		{1, "LD A,MB", "ED 6E"},
		{1, "LD I,HL", "ED C7"},
		{1, "LD HL,I", "ED D7"},
		{1, "IN A,(C)", "ED 78"},
		{1, "EX AF,AF", "08"},
		{1, ".DL $123456,-1", "56 34 12 FF FF FF"},
	} {
		r, msg := assembleEZ80(t, tc.adl, tc.src)
		want, _ := parseExpectedHex(tc.want)
		if msg != "" || !bytes.Equal(r.Binary, want) {
			t.Errorf("ADL%d %s: got % X %s, want % X", tc.adl, tc.src, r.Binary, msg, want)
		}
	}
}

// Z80 targets keep the Z80 table: SLL, LD B,B and suffix bytes as before.
func TestZ80TargetUnchangedByEZ80Rules(t *testing.T) {
	for _, tc := range []struct{ src, want string }{
		{"SLL B", "CB 30"}, {"LD B,B", "40"}, {"JR $+200", "C3 C8 80"},
	} {
		r, err := NewAssembler().AssembleString("ORG $8000\n" + tc.src + "\n")
		want, _ := parseExpectedHex(tc.want)
		if err != nil || len(r.Errors) != 0 || !bytes.Equal(r.Binary, want) {
			t.Errorf("Z80 %s: got % X %v %v, want % X", tc.src, r.Binary, err, r.Errors, want)
		}
	}
}

// Addresses above 64 KB: generic target, 24-bit labels, every pass starts
// in the initial mode.
func TestEZ80HighOrigin(t *testing.T) {
	a := NewAssembler()
	if err := a.SetTarget(TargetGeneric); err != nil {
		t.Fatal(err)
	}
	r, err := a.AssembleString(".ASSUME ADL=1\nORG $050000\ntab: DL tab, tab>>16\nLD HL,tab+3\n.ASSUME ADL=0\nLD.LIL HL,tab\n")
	if err != nil || len(r.Errors) != 0 {
		t.Fatal(err, r.Errors)
	}
	want, _ := parseExpectedHex("00 00 05 05 00 00 21 03 00 05 5B 21 00 00 05")
	if !bytes.Equal(r.Binary, want) || r.Origin != 0x050000 || !r.EZ80 {
		t.Fatalf("got % X origin %X", r.Binary, r.Origin)
	}
}

// The fake pair copy LD rr,rr' expands to two byte moves before the CPU mode
// is known. In eZ80 mode a pair is 24 bits wide and the expansion would copy
// bits 0-15 only, so it is refused there; Z80 mode keeps the expansion.
func TestEZ80RefusesFakePairCopy(t *testing.T) {
	for _, mode := range []string{"    .ASSUME ADL=1\n", "    .ASSUME ADL=0\n"} {
		res, err := NewAssembler().AssembleString(mode + "    LD HL, DE\n")
		if err == nil && (res == nil || len(res.Errors) == 0) {
			t.Fatalf("%q: LD HL, DE assembled in eZ80 mode", mode)
		}
	}
	res, err := NewAssembler().AssembleString("    LD HL, DE\n    LD BC, HL\n")
	if err != nil || len(res.Errors) != 0 {
		t.Fatalf("Z80 mode: %v %v", err, res.Errors)
	}
	if string(res.Binary) != "\x62\x6b\x44\x4d" {
		t.Fatalf("Z80 expansion % X", res.Binary)
	}
}
