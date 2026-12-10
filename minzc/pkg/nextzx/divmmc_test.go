package nextzx

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/minz/minzc/pkg/z80asm"
)

// romBanks64 is a 64 KB ROM image whose bytes in bank b are $B0+b, so a
// read tells which ROM is mapped.
func romBanks64() []byte {
	r := make([]byte, 0x10000)
	for i := range r {
		r[i] = 0xB0 + byte(i>>14)
	}
	return r
}

func TestROMBankingPlus3(t *testing.T) {
	m := New()
	m.machType = machP3
	m.LoadROM(romBanks64())
	cases := []struct {
		p7, p1 byte
		want   byte
	}{{0x00, 0x00, 0xB0}, {0x10, 0x00, 0xB1}, {0x00, 0x04, 0xB2}, {0x10, 0x04, 0xB3}}
	for _, c := range cases {
		m.out(0x7FFD, c.p7)
		m.out(0x1FFD, c.p1)
		if got := m.Peek(0x1234); got != c.want {
			t.Fatalf("$7FFD=%02X $1FFD=%02X: ROM byte %02X, want %02X", c.p7, c.p1, got, c.want)
		}
	}
	// +3 decode: $3FFD (A14 = 0) is not $7FFD.
	m.out(0x7FFD, 0x00)
	m.out(0x1FFD, 0x00)
	m.out(0x3FFD, 0x10)
	if m.p7ffd != 0 {
		t.Fatal("$3FFD paged as $7FFD on the +3 machine type")
	}
	// $8C locks ROM1+ROM0 = ROM 3 whatever the ports say.
	m.SetNextReg(0x8C, 0x30)
	if got := m.Peek(0); got != 0xB3 {
		t.Fatalf("$8C lock: %02X", got)
	}
	m.SetNextReg(0x8C, 0x00)
	// Alternate ROM: writes with bit 6, reads without it.
	m.SetNextReg(0x8C, 0xC0)
	m.Poke(0x0010, 0x77)
	if m.Peek(0x0010) != 0xB0 {
		t.Fatal("alt ROM visible on reads in write mode")
	}
	m.SetNextReg(0x8C, 0x80)
	if m.Peek(0x0010) != 0x77 || m.altROM[0][0x10] != 0x77 {
		t.Fatalf("alt ROM read %02X", m.Peek(0x0010))
	}
	m.SetNextReg(0x8C, 0x00)
	// Plain ROM writes are dropped.
	m.Poke(0x0020, 0x55)
	if m.Peek(0x0020) != 0xB0 {
		t.Fatal("ROM written")
	}
	// $DFFD extends the bank: bank 8 + 3 = 11 -> pages 22/23.
	m.out(0xDFFD, 0x01)
	m.out(0x7FFD, 0x03)
	if m.slot[6] != 22 || m.slot[7] != 23 {
		t.Fatalf("$DFFD bank: slots %d %d", m.slot[6], m.slot[7])
	}
	// $8E reads the three ports; a write with bit 3 sets the bank.
	if got := m.read8E(); got != 0x80|0x30|0x08 {
		t.Fatalf("$8E read %02X", got)
	}
	m.SetNextReg(0x8E, 0x08|0x50|0x01) // bank 5, ROM bit 0
	if m.slot[6] != 10 || m.p7ffd&0x10 == 0 || m.pdffd != 0 {
		t.Fatalf("$8E write: slot 6 %d 7ffd %02X dffd %02X", m.slot[6], m.p7ffd, m.pdffd)
	}
	// Special (all-RAM) mode: $1FFD bits 2-1 = 01 -> banks 4, 5, 6, 7.
	m.out(0x1FFD, 0x03)
	if want := [8]byte{8, 9, 10, 11, 12, 13, 14, 15}; m.slot != want {
		t.Fatalf("all-RAM mode 1: %v", m.slot)
	}
	m.out(0x1FFD, 0x00) // leaving it restores 5, 2 and the bank
	if want := [8]byte{ROMPage, ROMPage, 10, 11, 4, 5, 10, 11}; m.slot != want {
		t.Fatalf("after all-RAM mode: %v", m.slot)
	}
	// Bit 5 of $7FFD locks all three ports.
	m.out(0x7FFD, 0x20)
	m.out(0x1FFD, 0x04)
	m.out(0xDFFD, 0x02)
	if m.p1ffd != 0 || m.pdffd != 0 {
		t.Fatal("locked paging changed")
	}
}

// divMachine is a +3-type machine with banked ROMs, a DivMMC ROM of $D5
// bytes (NOPs elsewhere are what the CPU runs) and automap enabled.
func divMachine(t *testing.T) *Machine {
	t.Helper()
	m := New()
	m.machType = machP3
	rom := make([]byte, 0x10000) // NOPs: every ROM
	m.LoadROM(rom)
	for i := range m.div.rom {
		m.div.rom[i] = 0x00
	}
	m.div.rom[0x0100] = 0xD5
	m.SetNextReg(0x0A, 0x10)
	return m
}

func runAt(m *Machine, pc uint16) {
	m.CPU.SetPC(pc)
	m.step()
}

func TestDivMMCAutomap(t *testing.T) {
	m := divMachine(t)
	mapped := func() bool { return m.Peek(0x0100) == 0xD5 }

	// $0000: valid always ($B9 bit 0), delayed ($BA bit 0 = 0).
	runAt(m, 0x0000)
	if !mapped() {
		t.Fatal("$0000 did not map")
	}
	// $1FF8-$1FFF: delayed off.
	runAt(m, 0x1FFA)
	if mapped() {
		t.Fatal("$1FFA did not unmap")
	}
	// Delayed: the fetch at the entry point reads the ROM.
	m.rom[0] = 0x3C // INC A in ROM 0
	m.div.rom[0] = 0x00
	m.CPU.A = 0
	runAt(m, 0x0000)
	if m.CPU.A != 1 {
		t.Fatal("delayed entry: the fetch did not come from the ROM")
	}
	runAt(m, 0x1FF8)
	// Instant ($BA bit 0): the fetch reads DivMMC.
	m.SetNextReg(0xBA, 0x01)
	m.CPU.A = 0
	runAt(m, 0x0000)
	if m.CPU.A != 0 || !mapped() {
		t.Fatal("instant entry: the fetch came from the ROM")
	}
	runAt(m, 0x1FF8)
	m.SetNextReg(0xBA, 0x00)
	m.rom[0] = 0

	// $0008 is "ROM3 only" by default: no automap with ROM 0, automap with ROM 3.
	runAt(m, 0x0008)
	if mapped() {
		t.Fatal("$0008 mapped with ROM 0 selected")
	}
	m.out(0x7FFD, 0x10)
	m.out(0x1FFD, 0x04)
	runAt(m, 0x0008)
	if !mapped() {
		t.Fatal("$0008 did not map with ROM 3")
	}
	// RETN unmaps.
	m.CPU.SetSP(0x8000)
	m.Poke(0x8000, 0x00)
	m.Poke(0x8001, 0x90)
	m.div.rom[0x0200], m.div.rom[0x0201] = 0xED, 0x45
	runAt(m, 0x0200)
	if mapped() || m.CPU.PC() != 0x9000 {
		t.Fatalf("RETN: mapped %v PC %04X", mapped(), m.CPU.PC())
	}
	// $3Dxx is instant, ROM3 only ($BB bit 7).
	runAt(m, 0x3D00)
	if !mapped() {
		t.Fatal("$3D00 did not map")
	}
	runAt(m, 0x1FFF)
	// Automap off ($0A bit 4 = 0): nothing maps.
	m.SetNextReg(0x0A, 0x00)
	runAt(m, 0x0000)
	if mapped() {
		t.Fatal("automap with $0A bit 4 clear")
	}
}

func TestDivMMCPortE3(t *testing.T) {
	m := divMachine(t)
	m.SetNextReg(0x0A, 0x00)
	// conmem: ROM at $0000, bank 2 at $2000.
	m.out(0x00E3, 0x82)
	if m.Peek(0x0100) != 0xD5 {
		t.Fatal("conmem did not map the DivMMC ROM")
	}
	m.Poke(0x2000, 0x42)
	if m.div.ram[2][0] != 0x42 {
		t.Fatal("bank 2 write")
	}
	m.Poke(0x0010, 0x99) // ROM: read-only
	if m.div.rom[0x10] == 0x99 {
		t.Fatal("DivMMC ROM written")
	}
	if got := m.in(0x00E3); got != 0x82 {
		t.Fatalf("$E3 read %02X", got)
	}
	// mapram: bank 3 read-only at $0000; the bit sticks.
	m.div.ram[3][0x100] = 0x33
	m.out(0x00E3, 0xC3)
	m.out(0x00E3, 0x83)
	if m.Peek(0x0100) != 0x33 || m.in(0x00E3)&0x40 == 0 {
		t.Fatal("mapram")
	}
	m.Poke(0x2001, 0x11) // bank 3 under mapram: read-only
	if m.div.ram[3][1] == 0x11 {
		t.Fatal("bank 3 written under mapram")
	}
	m.SetNextReg(0x09, 0x08) // NextReg $09 bit 3 clears mapram
	if m.in(0x00E3)&0x40 != 0 {
		t.Fatal("mapram not cleared by $09")
	}
	// Port disabled by NextReg $83 bit 0.
	m.out(0x00E3, 0x00)
	m.SetNextReg(0x83, 0xFE)
	m.out(0x00E3, 0x80)
	if m.Peek(0x0100) == 0xD5 {
		t.Fatal("port $E3 acted with NextReg $83 bit 0 clear")
	}
}

func TestParseBootConfig(t *testing.T) {
	cfg := []byte("scandoubler=1\r\n50_60hz=0\ntimex=1\ndivmmc=0\nmf=0\njoystick1=1\njoystick2=3\ndma=0\ndefault=0\nmousedpi=9\n")
	menu := []byte("menu=Machine A,2,8,a.rom,b.rom,c.rom\nmenu=Machine B,0,8,d.rom\n")
	c, err := ParseBootConfig(cfg, menu)
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "Machine A" || c.Mode != 2 || c.ROMFile != "a.rom" || c.DivFile != "b.rom" || c.MFFile != "c.rom" {
		t.Fatalf("entry: %+v", c)
	}
	if c.Settings["divmmc"] != 1 || c.Settings["mf"] != 1 || c.Settings["mousedpi"] != 3 {
		t.Fatalf("forced/clamped settings: %v", c.Settings)
	}
	// Expected values worked out by hand from boot.c init_registers() for
	// these settings (others at the config.c defaults).
	want := [][2]byte{{0x05, 0x71}, {0x06, 0x9D}, {0x08, 0x1E}, {0x09, 0x00}, {0x0A, 0x13},
		{0x82, 0xDA}, {0x83, 0x3F}, {0x84, 0xFF}, {0x85, 0x01}, {0x03, 0xB3}}
	if got := c.fwRegs(); len(got) != len(want) {
		t.Fatalf("regs %v", got)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("reg %02X = %02X, want %02X", got[i][0], got[i][1], want[i][1])
			}
		}
	}
	c, err = ParseBootConfig([]byte("default=7\n"), menu)
	if err != nil || c.Title != "Machine B" || c.DivFile != "" {
		t.Fatalf("default past the end: %+v %v", c, err)
	}
	if _, err := ParseBootConfig(nil, []byte("# nothing\n")); err == nil {
		t.Fatal("no menu line accepted")
	}
}

// TestBootFromCard boots synthetic ROMs from a synthetic card: the DivMMC
// ROM (entered by automap at $0000) initialises the card over SPI, reads
// block 0 to $C000, unmaps at $1FF8 and halts in RAM.
func TestBootFromCard(t *testing.T) {
	divSrc := `
 DB 0
 DI
 LD SP,$BFF0
 LD A,$FE
 OUT ($E7),A
 LD HL,cmd0
 CALL send
 LD B,4
acmd:
 PUSH BC
 LD HL,cmd55
 CALL send
 LD HL,cmd41
 CALL send
 POP BC
 OR A
 JR Z,ready
 DJNZ acmd
ready:
 LD HL,cmd17
 CALL send
tok:
 IN A,($EB)
 CP $FE
 JR NZ,tok
 LD HL,$C000
 LD BC,512
rd:
 IN A,($EB)
 LD (HL),A
 INC HL
 DEC BC
 LD A,B
 OR C
 JR NZ,rd
 LD A,$76
 LD ($8000),A
 LD HL,$8000
 JP $1FF8
send:
 LD B,6
sb:
 LD A,(HL)
 OUT ($EB),A
 INC HL
 DJNZ sb
 IN A,($EB)
wr1:
 IN A,($EB)
 CP $FF
 JR Z,wr1
 RET
cmd0:  DB $40,0,0,0,0,$95
cmd55: DB $77,0,0,0,0,$FF
cmd41: DB $69,$40,0,0,0,$FF
cmd17: DB $51,0,0,0,0,$FF
`
	div := assembleAt(t, divSrc, 0x0000)
	divROM := make([]byte, PageSize)
	copy(divROM, div)
	divROM[0x1FF8] = 0xE9 // JP (HL)
	nextROM := make([]byte, 0x10000)
	for i := range nextROM {
		nextROM[i] = 0x76 // HALT: never reached
	}
	nextROM[0] = 0xF3 // DI at $0000, the delayed entry point
	files := []fatFile{
		{path: "machines/next/config.ini", data: []byte("default=0\n")},
		{path: "machines/next/menu.def", data: []byte("menu=Test,2,8,next.rom,div.rom\n")},
		{path: "machines/next/next.rom", data: nextROM},
		{path: "machines/next/div.rom", data: divROM},
	}
	card := buildFAT16(t, files, false)
	img := NewSDImage(bytes.NewReader(card), int64(len(card)), nil)
	m := New()
	c, err := m.BootFromCard(img, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Title != "Test" || m.machType != machP3 {
		t.Fatalf("boot config %+v type %d", c, m.machType)
	}
	m.sel = 0x03
	if got := m.in(0x253B); got != 0x33 {
		t.Fatalf("NextReg $03 reads %02X", got)
	}
	if m.Regs[0x0A]&0x10 == 0 || m.Regs[0x02] != 0x01 || m.CPU.PC() != 0 {
		t.Fatalf("after boot: $0A %02X $02 %02X PC %04X", m.Regs[0x0A], m.Regs[0x02], m.CPU.PC())
	}
	run := func() {
		for i := 0; i < 10 && !(m.CPU.Halted && m.CPU.PC() >= 0x8000); i++ {
			m.RunFrame()
		}
		if !m.CPU.Halted || m.CPU.PC() < 0x8000 || m.CPU.PC() > 0x8001 {
			t.Fatalf("not halted in RAM: PC %04X", m.CPU.PC())
		}
		if m.div.mapped {
			t.Fatal("DivMMC still mapped after $1FF8")
		}
		var blk [512]byte
		for i := range blk {
			blk[i] = m.Peek(0xC000 + uint16(i))
		}
		if !bytes.Equal(blk[:], card[:512]) {
			t.Fatal("block 0 read over SPI differs from the card")
		}
	}
	run()
	// Soft reset through NextReg $02: ROMs and settings stay, PC = 0.
	for i := 0; i < 512; i++ {
		m.Poke(0xC000+uint16(i), 0)
	}
	m.SetNextReg(0x02, 0x01)
	if m.CPU.PC() != 0 || m.Regs[0x0A]&0x10 == 0 || m.Regs[0x03]&7 != machP3 {
		t.Fatal("soft reset lost the machine")
	}
	run()
	if m.SDCard() != img || img.Dirty() != 0 {
		t.Fatal("card not attached or written")
	}
}

// assembleAt assembles src (without an ORG) at org.
func assembleAt(t *testing.T, src string, org int) []byte {
	t.Helper()
	a := z80asm.NewAssembler()
	if err := a.SetTarget(z80asm.TargetZXNext); err != nil {
		t.Fatal(err)
	}
	res, err := a.AssembleString(fmt.Sprintf("ORG $%04X\n", org) + src)
	if err == nil && len(res.Errors) > 0 {
		err = res.Errors[0]
	}
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	return res.Binary
}
