package mir2

import (
	"slices"
	"strings"
	"testing"
)

// widen is the text emitADLExtendPair writes for a zero widening of DE.
const adlWidenDE = `    ; @adlx DE z
    PUSH HL
    OR A
    SBC HL, HL
    LD H, D
    LD L, E
    EX DE, HL
    POP HL
    ; @adlx-end`

const adlWidenDESigned = `    ; @adlx DE s
    PUSH HL
    OR A
    SBC HL, HL
    BIT 7, D
    JR Z, .adl_sext_1
    DEC HL
.adl_sext_1:
    LD H, D
    LD L, E
    EX DE, HL
    POP HL
    ; @adlx-end`

func adlCountWidenings(s string) int { return strings.Count(s, "SBC HL, HL") }

func TestADLUpperRemovesWideningOfKnownPair(t *testing.T) {
	cases := []struct {
		name, body string
		keep       int // widenings left
	}{
		{"const zero-upper", "    LD DE, 5\n" + adlWidenDE, 0},
		{"const 65535", "    LD DE, 65535\n" + adlWidenDE, 0},
		{"negative const is not zero-upper", "    LD DE, -3\n" + adlWidenDE, 1},
		{"negative const is sign-extended", "    LD DE, -3\n" + adlWidenDESigned, 0},
		{"40000 is not sign-extended", "    LD DE, 40000\n" + adlWidenDESigned, 1},
		{"memory load is unknown", "    LD DE, (x)\n" + adlWidenDE, 1},
		{"byte writes keep the fact", "    LD DE, 0\n    LD E, A\n    LD D, B\n" + adlWidenDE, 0},
		{"fact moves through the stack", "    LD HL, 7\n    PUSH HL\n    POP DE\n" + adlWidenDE, 0},
		{"EX DE,HL moves the fact", "    LD HL, 7\n    EX DE, HL\n" + adlWidenDE, 0},
		{"a call kills", "    LD DE, 7\n    CALL g\n" + adlWidenDE, 1},
		{".S arithmetic kills", "    LD DE, 7\n    EX DE, HL\n    ADD.S HL, BC\n    EX DE, HL\n" + adlWidenDE, 1},
		{"24-bit INC kills", "    LD DE, 7\n    INC DE\n" + adlWidenDE, 1},
		{"proven INC keeps", "    LD DE, 7\n    INC DE ; @adlnw\n" + adlWidenDE, 0},
		{"join with unknown", "    LD DE, 7\n    JR Z, .f_j\n    LD DE, (x)\n.f_j:\n" + adlWidenDE, 1},
		{"join of known", "    LD DE, 7\n    JR Z, .f_j\n    LD DE, 9\n.f_j:\n" + adlWidenDE, 0},
	}
	for _, c := range cases {
		src := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n" + c.body + "\n    ADD HL, DE\n    LD A, (HL)\n    RET\n"
		out := adlUpperPass(src)
		if got := adlCountWidenings(out); got != c.keep {
			t.Errorf("%s: %d widenings left, want %d:\n%s", c.name, got, c.keep, out)
		}
		if strings.Contains(out, "@adl") {
			t.Errorf("%s: marker left in output:\n%s", c.name, out)
		}
	}
}

func TestADLUpperByteIndexAndHoist(t *testing.T) {
	// A byte index zero-extended into DE: LD DE,0 / LD E,A, whatever sits
	// between that does not touch DE.
	src := "f:\n    LD E, A\n    LD D, 0\n    LD HL, tab\n" + adlWidenDE + "\n    ADD HL, DE\n    LD A, (HL)\n    RET\n"
	out := adlUpperPass(src)
	if adlCountWidenings(out) != 0 || !strings.Contains(out, "LD DE, 0") || strings.Contains(out, "LD D, 0") {
		t.Fatalf("byte index not rewritten:\n%s", out)
	}
	// A loop whose only writes to DE are byte writes: the widening moves
	// in front of the loop (DE's old upper byte is dead there).
	loop := `; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L
f:
    LD B, 10
.f_head:
    LD E, B
    LD D, C
    LD HL, tab
` + adlWidenDE + `
    ADD HL, DE
    LD (HL), A
    DEC B
    JRS NZ, .f_head
    RET
`
	out = adlUpperPass(loop)
	head := strings.Index(out, ".f_head:")
	if adlCountWidenings(out) != 0 || !strings.Contains(out[:head], "LD DE, 0") {
		t.Fatalf("widening not hoisted:\n%s", out)
	}
	// The same loop with a pointer loaded into DE inside: no hoist.
	bad := strings.Replace(loop, "    LD (HL), A\n", "    LD (HL), A\n    LD DE, (p)\n    LD (DE), A\n", 1)
	out = adlUpperPass(bad)
	if strings.Contains(out[:strings.Index(out, ".f_head:")], "LD DE, 0") {
		t.Fatalf("widening hoisted out of a loop that reloads DE:\n%s", out)
	}
	// DE live into the loop head with a significant upper byte: no hoist.
	live := strings.Replace(loop, "    LD B, 10\n", "    LD B, 10\n    LD DE, (p)\n", 1)
	live = strings.Replace(live, "    LD E, B\n    LD D, C\n", "    LD A, (DE)\n    LD E, B\n    LD D, C\n", 1)
	out = adlUpperPass(live)
	if strings.Contains(out[:strings.Index(out, ".f_head:")], "LD DE, 0") {
		t.Fatalf("widening hoisted where DE's upper byte is live:\n%s", out)
	}
}

func TestADLUpperOpaqueRegionUnchanged(t *testing.T) {
	// A relative jump makes the CFG unknown: nothing is rewritten.
	src := "f:\n    LD DE, 5\n    JR $+3\n" + adlWidenDE + "\n    ADD HL, DE\n    RET\n"
	if out := adlUpperPass(src); adlCountWidenings(out) != 1 {
		t.Fatalf("opaque region rewritten:\n%s", out)
	}
}

func TestADLUpperLocalRewrites(t *testing.T) {
	hdr := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	cases := []struct{ name, body, want, notWant string }{
		{"dead flags drop .S", "    ADD.S HL, DE\n    LD A, (BC)\n    LD (HL), A\n    RET\n", "    ADD HL, DE", "ADD.S"},
		{"live carry keeps .S", "    ADD.S HL, DE\n    JR C, .f_x\n    LD (HL), A\n.f_x:\n    RET\n", "ADD.S HL, DE", ""},
		{"ADC.S zero flag live", "    ADC.S HL, DE\n    JR Z, .f_x\n    LD (HL), A\n.f_x:\n    RET\n", "ADC.S HL, DE", ""},
		{"word store with A dead", "    PUSH AF\n    LD A, L\n    LD (x), A\n    LD A, H\n    LD (x+1), A\n    POP AF\n    LD A, 5\n    LD (y), A\n    RET\n", "LD (x+1), A", "PUSH AF"},
		{"word store with A live", "    PUSH AF\n    LD A, L\n    LD (x), A\n    LD A, H\n    LD (x+1), A\n    POP AF\n    LD (y), A\n    RET\n", "PUSH AF", ""},
		{"save of an unwritten pair", "    PUSH BC\n    PUSH DE\n    OR A\n    SBC.S HL, DE\n    POP DE\n    POP BC\n    JR C, .f_x\n    LD (BC), A\n.f_x:\n    RET\n", "SBC.S HL, DE", "PUSH DE"},
		{"save of a written live pair", "    PUSH HL\n    INC HL\n    LD (HL), A\n    POP HL\n    LD (HL), B\n    RET\n", "PUSH HL", ""},
	}
	for _, c := range cases {
		out := adlUpperPass(hdr + c.body)
		if !strings.Contains(out, c.want) || c.notWant != "" && strings.Contains(out, c.notWant) {
			t.Errorf("%s:\n%s", c.name, out)
		}
	}
	// A RET of a function that does not clobber A reads A: the save stays.
	keep := "; fun g() ; clobbers: H, L, HL\ng:\n    PUSH AF\n    LD A, L\n    LD (x), A\n    POP AF\n    RET\n"
	if out := adlUpperPass(keep); !strings.Contains(out, "PUSH AF") {
		t.Errorf("A preserved by contract was dropped:\n%s", out)
	}
}

func TestADLUpperPairCopies(t *testing.T) {
	hdr := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	// A narrow value copied and used as 16 bits: byte loads.
	// (HL stays live, so EX DE,HL is not an option.)
	out := adlUpperPass(hdr + "    PUSH HL\n    POP DE\n    LD A, E\n    ADD A, D\n    LD (HL), A\n    RET\n")
	if !strings.Contains(out, "LD D, H") || strings.Contains(out, "POP DE") {
		t.Errorf("narrow copy not rewritten:\n%s", out)
	}
	// The copy is used as an address: all 24 bits must move.
	out = adlUpperPass(hdr + "    PUSH HL\n    POP DE\n    LD A, (DE)\n    LD (HL), A\n    RET\n")
	if !strings.Contains(out, "POP DE") {
		t.Errorf("address copy rewritten:\n%s", out)
	}
	// Copied into a pair that is then stored whole (3 bytes): kept.
	out = adlUpperPass(hdr + "    PUSH HL\n    POP BC\n    LD (p), BC\n    RET\n")
	if !strings.Contains(out, "POP BC") {
		t.Errorf("pair store copy rewritten:\n%s", out)
	}
	// HL -> IX has no byte form; with IX's upper byte dead the copy goes
	// through DE and swaps back.
	hdrAll := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L, IX, IXH, IXL, IY, IYH, IYL\nf:\n"
	out = adlUpperPass(hdrAll + "    PUSH HL\n    POP IX\n    LD A, IXL\n    LD (x), A\n    RET\n")
	if strings.Contains(out, "POP IX") || !strings.Contains(out, "EX DE, HL\n    LD IXL, E\n    EX DE, HL") {
		t.Errorf("HL->IX not copied through DE:\n%s", out)
	}
	// ... and is kept when IX is then used as an address (all 24 bits).
	out = adlUpperPass(hdrAll + "    PUSH HL\n    POP IX\n    LD A, (IX+0)\n    LD (x), A\n    RET\n")
	if !strings.Contains(out, "POP IX") {
		t.Errorf("HL->IX address copy rewritten:\n%s", out)
	}
	// IX -> HL: LEA, which moves all 24 bits (here an address).
	out = adlUpperPass(hdr + "    PUSH IX\n    POP HL\n    LD A, (HL)\n    LD (x), A\n    RET\n")
	if strings.Contains(out, "POP HL") || !strings.Contains(out, "LEA HL, IX+0") {
		t.Errorf("IX->HL not LEA:\n%s", out)
	}
	// IY -> DE with both halves used as 16 bits: LEA (3 cycles, the byte
	// loads are 4) ...
	out = adlUpperPass(hdr + "    PUSH IY\n    POP DE\n    LD A, E\n    ADD A, D\n    LD (x), A\n    RET\n")
	if !strings.Contains(out, "LEA DE, IY+0") {
		t.Errorf("IY->DE not LEA:\n%s", out)
	}
	// ... and the byte copy when one half is dead (that load then goes).
	out = adlUpperPass(hdr + "    PUSH IY\n    POP DE\n    LD A, E\n    LD (x), A\n    RET\n")
	if !strings.Contains(out, "LD E, IYL") || strings.Contains(out, "LEA") {
		t.Errorf("IY->DE low half not a byte load:\n%s", out)
	}
	// A parallel copy BC <- DE, DE <- IY: the copy out of IY is taken at
	// the POP, since nothing in between writes IY ...
	out = adlUpperPass(hdr + "    PUSH IY\n    LD B, D\n    LD C, E\n    POP DE\n    LD A, (DE)\n    LD (BC), A\n    RET\n")
	if strings.Contains(out, "POP DE") || !strings.Contains(out, "LD C, E\n    LEA DE, IY+0") {
		t.Errorf("non-adjacent IY->DE copy not LEA:\n%s", out)
	}
	// ... but not when the code in between writes the source.
	out = adlUpperPass(hdrAll + "    PUSH IY\n    LD IY, 5\n    POP DE\n    LD A, (DE)\n    LD (IY+0), A\n    RET\n")
	if !strings.Contains(out, "POP DE") {
		t.Errorf("copy of a source written in between rewritten:\n%s", out)
	}
	// The known upper byte travels through LEA as through PUSH/POP.
	out = adlUpperPass(hdr + "    LD IX, 7\n    LEA DE, IX+0\n" + adlWidenDE + "\n    RET\n")
	if strings.Contains(out, "SBC HL, HL") {
		t.Errorf("widening after LEA of a known pair kept:\n%s", out)
	}
	// DE -> IX by halves.
	hdrIX := "; fun f() ; clobbers: A, F, IX, IXH, IXL\nf:\n"
	out = adlUpperPass(hdrIX + "    PUSH DE\n    POP IX\n    LD A, IXL\n    LD (x), A\n    RET\n")
	if !strings.Contains(out, "LD IXL, E") || strings.Contains(out, "POP IX") {
		t.Errorf("DE->IX not rewritten:\n%s", out)
	}
}

func TestADLUpperFindings(t *testing.T) {
	hdr := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	// F07: a byte index shifted into a word index (SLA C / RL B) still
	// gets LD BC,0 up front instead of the widening.
	src := hdr + "    LD C, A\n    LD B, 0\n    SLA C\n    RL B\n    LD HL, tab\n" + strings.ReplaceAll(adlWidenDE, "DE", "BC") + "\n    ADD HL, BC\n    LD A, (HL)\n    RET\n"
	src = strings.Replace(src, "LD H, D\n    LD L, E\n    EX BC, HL", "LD H, B\n    LD L, C\n    PUSH HL\n    POP BC", 1)
	out := adlUpperPass(src)
	if adlCountWidenings(out) != 0 || !strings.Contains(out, "LD BC, 0") {
		t.Errorf("shifted byte index still widened:\n%s", out)
	}
	// Dead register loads go; F11: LD L,D / LD H,L with L dead -> LD H,D.
	ret16 := "; fun f() -> u16 = HL ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	out = adlUpperPass(ret16 + "    LD L, D\n    LD H, 0\n    LD H, L\n    LD L, 0\n    RET\n")
	if strings.Contains(out, "LD H, 0") || !strings.Contains(out, "LD H, D") || strings.Contains(out, "LD L, D") {
		t.Errorf("F11 shuffle kept:\n%s", out)
	}
}

// Found by the player with item 4: EX DE,HL moves a pair's upper byte, so a
// zeroing placed before it does not reach the widening (no LD DE,0 across
// the swap, and the widening of a 24-bit sum stays).
func TestADLUpperZeroNotAcrossExchange(t *testing.T) {
	src := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n" +
		"    LD DE, 12\n    LD C, A\n    LD B, 0\n    PUSH HL\n    EX DE, HL\n    ADD.S HL, BC\n    EX DE, HL\n    POP HL\n" +
		adlWidenDE + "\n    ADD HL, DE\n    LD A, (HL)\n    RET\n"
	if out := adlUpperPass(src); adlCountWidenings(out) != 1 {
		t.Fatalf("widening of DE removed across EX DE,HL:\n%s", out)
	}
	src2 := "f:\n    LD E, A\n    LD D, 0\n    EX DE, HL\n    EX DE, HL\n" + adlWidenDE + "\n    ADD HL, DE\n    RET\n"
	if out := adlUpperPass(src2); strings.Contains(out, "LD DE, 0") && strings.Index(out, "LD DE, 0") < strings.Index(out, "EX DE, HL") {
		t.Fatalf("zeroing placed before EX DE,HL:\n%s", out)
	}
}

// A CALL of a module function with a header reads only its parameters (a
// narrow parameter without its pair's upper byte), so the copy into the
// argument pair becomes byte loads; an unknown callee still reads all.
func TestADLUpperCallUses(t *testing.T) {
	hdr := "; fun g(p: i16 = DE) -> i16 = HL ; clobbers: A, F, H, HL, L\ng:\n    EX DE, HL\n    RET\n" +
		"; fun w(p: ^u8 = DE) -> u8 = A ; clobbers: A, F\nw:\n    LD A, (DE)\n    RET\n" +
		"; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	out := adlUpperPass(hdr + "    PUSH BC\n    POP DE\n    CALL g\n    LD (x), BC\n    RET\n")
	if !strings.Contains(out, "LD D, B") || strings.Contains(out, "POP DE") {
		t.Errorf("narrow argument copy not rewritten:\n%s", out)
	}
	out = adlUpperPass(hdr + "    PUSH BC\n    POP DE\n    CALL w\n    LD (x), BC\n    RET\n")
	if !strings.Contains(out, "POP DE") {
		t.Errorf("pointer argument copy rewritten:\n%s", out)
	}
	out = adlUpperPass(hdr + "    PUSH BC\n    POP DE\n    CALL __unknown\n    LD (x), BC\n    RET\n")
	if !strings.Contains(out, "POP DE") {
		t.Errorf("argument copy for an unknown callee rewritten:\n%s", out)
	}
	// A save around a known call of a register that is dead afterwards goes;
	// around an unknown callee (which may read the stack) it stays.
	out = adlUpperPass(hdr + "    PUSH BC\n    CALL g\n    POP BC\n    LD BC, 5\n    LD (x), BC\n    RET\n")
	if strings.Contains(out, "PUSH BC") {
		t.Errorf("dead save around a known call kept:\n%s", out)
	}
	out = adlUpperPass(hdr + "    PUSH BC\n    CALL __unknown\n    POP BC\n    LD BC, 5\n    LD (x), BC\n    RET\n")
	if !strings.Contains(out, "PUSH BC") {
		t.Errorf("save around an unknown call dropped:\n%s", out)
	}
}

// PUSH HL / POP DE with HL dead afterwards is EX DE,HL; two adjacent
// exchanges cancel; a source still live keeps the copy.
func TestADLUpperExchangeCopies(t *testing.T) {
	hdr := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	out := adlUpperPass(hdr + "    PUSH HL\n    LD HL, tab\n    ADD HL, DE\n    PUSH HL\n    POP DE\n    POP HL\n    LD A, (DE)\n    LD (HL), A\n    RET\n")
	// (adlSaveSumToDE then also replaces the outer save of HL: the sum goes
	// to DE through EX DE,HL.)
	if strings.Count(out, "PUSH HL") > 1 || !strings.Contains(out, "EX DE, HL") || strings.Contains(out, "POP DE") {
		t.Errorf("PUSH HL / POP DE not exchanged:\n%s", out)
	}
	if adlSaveRules && strings.Contains(out, "PUSH HL") {
		t.Errorf("save of HL around the sum kept:\n%s", out)
	}
	out = adlUpperPass(hdr + "    PUSH HL\n    POP DE\n    LD A, (DE)\n    LD (HL), A\n    RET\n")
	if !strings.Contains(out, "POP DE") {
		t.Errorf("copy with a live source rewritten:\n%s", out)
	}
	out = adlUpperPass(hdr + "    EX DE, HL\n    EX DE, HL\n    LD A, (DE)\n    LD (HL), A\n    RET\n")
	if strings.Contains(out, "EX DE, HL") {
		t.Errorf("EX DE,HL pair kept:\n%s", out)
	}
	// Code inside a widening that stays is rewritten too (its brackets go).
	out = adlUpperPass(hdr + "    LD DE, (q)\n" + adlWidenDE + "\n    LD HL, (p)\n    ADD HL, DE\n    LD A, (HL)\n    LD (x), A\n    RET\n")
	if strings.Contains(out, "@adlx") {
		t.Errorf("widening brackets left:\n%s", out)
	}
}

func TestADLUpperShortForms(t *testing.T) {
	hdr := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	out := adlUpperPass(hdr + "    LD A, L\n    SUB 0\n    LD A, H\n    SBC A, 4\n    JP M, .f_x\n    LD (x), A\n.f_x:\n    RET\n")
	if strings.Contains(out, "SUB 0") || strings.Contains(out, "SBC A, 4") || !strings.Contains(out, "SUB 4") {
		t.Errorf("compare with a zero low byte not shortened:\n%s", out)
	}
	out = adlUpperPass(hdr + "    LD A, L\n    SUB 1\n    LD A, H\n    SBC A, 4\n    JP M, .f_x\n    LD (x), A\n.f_x:\n    RET\n")
	if !strings.Contains(out, "SBC A, 4") {
		t.Errorf("compare with a non-zero low byte rewritten:\n%s", out)
	}
	out = adlUpperPass(hdr + "    LD A, IXH\n    PUSH AF\n    LD A, 0\n    LD H, A\n    POP AF\n    LD L, A\n    LD (y), HL\n    RET\n")
	if strings.Contains(out, "PUSH AF") || !strings.Contains(out, "LD H, 0") {
		t.Errorf("byte constant through A not shortened:\n%s", out)
	}
	out = adlUpperPass(hdr + "    LD DE, rw_Dmel\n    LD A, (DE)\n    LD (x), A\n    RET\n")
	if strings.Contains(out, "LD DE") || !strings.Contains(out, "LD A, (rw_Dmel)") {
		t.Errorf("byte load through a dead pair not shortened:\n%s", out)
	}
	out = adlUpperPass(hdr + "    LD DE, rw_dmel\n    LD A, (DE)\n    LD (DE), A\n    RET\n")
	if !strings.Contains(out, "LD DE, rw_dmel") {
		t.Errorf("byte load through a live pair rewritten:\n%s", out)
	}
}

// Found by fuzz_ptr: PUSH DE / POP HL (DE dead only because a later POP DE
// reloads it) must not become EX DE,HL in the same round in which the
// PUSH DE / POP DE around it is deleted as redundant.
func TestADLUpperExchangeAloneInRound(t *testing.T) {
	hdr := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	out := adlUpperPass(hdr + "    PUSH HL\n    PUSH DE\n    PUSH DE\n    PUSH DE\n    POP HL\n    POP DE\n    OR A\n    SBC HL, DE\n    POP DE\n    POP HL\n    JR Z, .f_x\n    LD (HL), A\n.f_x:\n    LD (DE), A\n    RET\n")
	if strings.Contains(out, "EX DE, HL\n    OR A\n    SBC HL, DE") {
		t.Errorf("exchange broke the compare of DE with itself:\n%s", out)
	}
}

// With the module's representations (adlSignatures) a parameter's width
// does not depend on how its type prints: a 16-bit value under another name
// (an alias) is narrow, a pointer is not, and a header whose parameter count
// differs from the signature falls back to the type names.
func TestADLUpperCallUsesFromReprs(t *testing.T) {
	hdr := "; fun g(p: Score = DE) -> Score = HL ; clobbers: A, F, H, HL, L\ng:\n    EX DE, HL\n    RET\n" +
		"; fun w(p: Cell = DE) -> u8 = A ; clobbers: A, F\nw:\n    LD A, (DE)\n    RET\n" +
		"; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	body := func(callee string) string {
		return hdr + "    PUSH BC\n    POP DE\n    CALL " + callee + "\n    LD (x), BC\n    RET\n"
	}
	sigs := map[string]adlSig{"g": {params: []bool{true}, single: true, retNarrow: true}, "w": {params: []bool{false}, single: true, retNarrow: true}}
	if out := adlUpperPassWith(body("g"), sigs); !strings.Contains(out, "LD D, B") || strings.Contains(out, "POP DE") {
		t.Errorf("narrow (by representation) argument copy not rewritten:\n%s", out)
	}
	if out := adlUpperPass(body("g")); !strings.Contains(out, "POP DE") {
		t.Errorf("by type name an alias is not narrow:\n%s", out)
	}
	if out := adlUpperPassWith(body("w"), sigs); !strings.Contains(out, "POP DE") {
		t.Errorf("pointer argument copy rewritten:\n%s", out)
	}
	bad := map[string]adlSig{"g": {params: []bool{true, true}}}
	if out := adlUpperPassWith(body("g"), bad); !strings.Contains(out, "POP DE") {
		t.Errorf("a signature with another parameter count was used:\n%s", out)
	}
}

func TestADLSignatures(t *testing.T) {
	m := &Module{PointerBits: 24}
	f := &Func{Name: "f", Contract: Contract{
		Params:  []Param{{Name: "a", Ty: TyU8, Reg: 1}, {Name: "b", Ty: TyU16, Reg: 2}, {Name: "p", Ty: PointerToFor(24, TyU16), Reg: 3}, {Name: "l", Ty: TyU32, Reg: 4}},
		Returns: []Return{{Ty: PtrFor(24)}},
	}}
	m.Funcs = []*Func{f}
	s := adlSignatures(m, TargetEZ80)["f"]
	if want := []bool{true, true, false, false}; !slices.Equal(s.params, want) || !s.single || s.retNarrow || !s.retPointer {
		t.Fatalf("adlSignatures = %+v, want params %v and a pointer return", s, want)
	}
	if adlSignatures(m, TargetZ80) != nil {
		t.Fatal("signatures on a 16-bit-pair target")
	}
}

// A pair saved around its use as scratch (PUSH BC / LEA BC,IX+0 / ADD HL,BC
// / POP BC) uses the other of BC/DE instead when that one is free there.
func TestADLUpperScratchRename(t *testing.T) {
	hdr := "; fun f() ; clobbers: A, B, BC, C, D, DE, E, F, H, HL, L\nf:\n"
	body := "    LD HL, (p)\n    PUSH BC\n    LEA BC, IX+0\n    ADD HL, BC\n    POP BC\n    LD (q), HL\n    LD A, C\n    LD (x), A\n"
	out := adlUpperPass(hdr + body + "    RET\n")
	if strings.Contains(out, "PUSH BC") || !strings.Contains(out, "LEA DE, IX+0\n    ADD HL, DE") {
		t.Errorf("scratch BC not renamed to the free DE:\n%s", out)
	}
	// DE live after the POP: unchanged.
	out = adlUpperPass(hdr + body + "    LD A, E\n    LD (y), A\n    RET\n")
	if !strings.Contains(out, "PUSH BC") || strings.Contains(out, "LEA DE") {
		t.Errorf("rename into a live DE:\n%s", out)
	}
	// The saved pair is read before it is written in between: unchanged.
	out = adlUpperPass(hdr + "    LD HL, (p)\n    PUSH BC\n    LD A, C\n    LEA BC, IX+0\n    ADD HL, BC\n    POP BC\n    LD (q), HL\n    LD (x), A\n    LD A, C\n    LD (z), A\n    RET\n")
	if !strings.Contains(out, "PUSH BC") {
		t.Errorf("rename of a pair read before its scratch write:\n%s", out)
	}
	// DE is preserved by the contract (not clobbered): it is live at RET.
	hdr2 := "; fun f() ; clobbers: A, B, BC, C, F, H, HL, L\nf:\n"
	out = adlUpperPass(hdr2 + body + "    RET\n")
	if !strings.Contains(out, "PUSH BC") {
		t.Errorf("rename into a pair the contract preserves:\n%s", out)
	}
	// EX DE,HL in between fixes the pair: no rename from DE.
	out = adlUpperPass(hdr + "    LD HL, (p)\n    PUSH DE\n    LD DE, 4\n    EX DE, HL\n    ADD HL, DE\n    EX DE, HL\n    LD (q), DE\n    POP DE\n    LD A, E\n    LD (x), A\n    RET\n")
	if !strings.Contains(out, "PUSH DE") {
		t.Errorf("rename across EX DE,HL:\n%s", out)
	}
}
