package main

import (
	"bytes"
	"os"
	"testing"

	"github.com/minz/minzc/pkg/spectrum"
	"github.com/minz/minzc/pkg/spectrum/formats"
	"github.com/minz/minzc/pkg/spectrum/trdos"
)

// A synthetic TR-DOS disk booted the way mzx boots a real one: the 48K ROM
// runs the BASIC "boot" file, whose TR-DOS command loads a machine-code
// loader, and the loader reads sectors with the frame interrupt enabled -
// one through the #3D2F trampoline and the DOS ROM's read routine (driving
// the WD1793 itself), one through the #3D13 function table.
//
// Everything on the disk is built here; no ROM other than the 48K BASIC ROM
// already embedded in mzx is involved.

// z80 is a minimal assembler: raw bytes plus 16-bit label references.
type z80 struct {
	org    uint16
	code   []byte
	labels map[string]uint16
	fixups map[int]string
}

func newZ80(org uint16) *z80 {
	return &z80{org: org, labels: map[string]uint16{}, fixups: map[int]string{}}
}
func (a *z80) db(b ...byte)    { a.code = append(a.code, b...) }
func (a *z80) dw(v uint16)     { a.db(byte(v), byte(v>>8)) }
func (a *z80) label(n string)  { a.labels[n] = a.org + uint16(len(a.code)) }
func (a *z80) ref(n string)    { a.fixups[len(a.code)] = n; a.db(0, 0) }
func (a *z80) call(n string)   { a.db(0xCD); a.ref(n) }
func (a *z80) ldIX(v uint16)   { a.db(0xDD, 0x21); a.dw(v) }
func (a *z80) rom(addr uint16) { a.ldIX(addr); a.call("romcall") }
func (a *z80) ldA(v byte)      { a.db(0x3E, v) }
func (a *z80) ldBC(v uint16)   { a.db(0x01); a.dw(v) }
func (a *z80) ldDE(v uint16)   { a.db(0x11); a.dw(v) }
func (a *z80) ldHL(v uint16)   { a.db(0x21); a.dw(v) }
func (a *z80) ldHLlabel(n string) {
	a.db(0x21)
	a.ref(n)
}
func (a *z80) bytes(t *testing.T) []byte {
	for pos, n := range a.fixups {
		v, ok := a.labels[n]
		if !ok {
			t.Fatalf("undefined label %q", n)
		}
		a.code[pos], a.code[pos+1] = byte(v), byte(v>>8)
	}
	return a.code
}

const (
	loaderOrg   = 0x8000
	loaderBufWD = 0x9000 // sector read through the ROM routine
	loaderBufFn = 0x9100 // sector read through #3D13
	isrAddr     = 0xBFBF
)

// buildLoader returns the loader's machine code and its labels.  cyl/sector select the
// sector read at controller level; fnTrack/fnSector the one read by #3D13.
func buildLoader(t *testing.T, cyl, sector byte, fnTrack, fnSector byte) (code []byte, labels map[string]uint16) {
	a := newZ80(loaderOrg)
	a.db(0xF3) // DI
	// IM 2 with a 257-byte vector table at #BE00 pointing at isrAddr.
	a.ldHL(0xBE00)
	a.label("fill")
	a.db(0x36, isrAddr>>8) // LD (HL),n
	a.db(0x2C)             // INC L
	a.db(0x20, 0xFB)       // JR NZ,fill
	a.db(0x24)             // INC H
	a.db(0x36, isrAddr>>8) // LD (HL),n
	// copy the interrupt handler into place
	a.ldHLlabel("isr")
	a.ldDE(isrAddr)
	a.ldBC(isrLen)
	a.db(0xED, 0xB0) // LDIR
	a.ldA(0xBE)
	a.db(0xED, 0x47) // LD I,A
	a.db(0xED, 0x5E) // IM 2
	a.db(0xFB)       // EI

	// drive A, side 0, through the "write the system latch" routine
	a.ldA(0x3C)
	a.rom(0x1FF3)
	// seek: cylinder into the data register, command #18, wait for INTRQ
	a.ldA(cyl)
	a.ldBC(0x007F)
	a.rom(0x2A53)
	a.ldA(0x18)
	a.rom(0x2FC3)
	a.rom(0x3FE5)
	// sector register
	a.ldA(sector)
	a.ldBC(0x005F)
	a.rom(0x2A53)
	// read it: command #80, HL = buffer, C = data port, B = tries;
	// the routine takes a list pointer and the return address on the stack
	a.ldHL(loaderBufWD)
	a.ldBC(0x037F)
	a.ldA(0x80)
	a.call("readsector")
	a.db(0xF5)       // PUSH AF  (A = 1 on return)
	a.db(0xE1)       // POP HL
	a.db(0x22)       // LD (afterwd),HL
	a.ref("afterwd") //
	a.db(0xED, 0x57) // LD A,I  (P/V = IFF2: are interrupts back on?)
	a.db(0xF5, 0xE1) // PUSH AF / POP HL
	a.db(0x22)       // LD (iffwd),HL
	a.ref("iffwd")

	// one more sector through the DOS function table: C = 5, B = count,
	// D = logical track, E = sector (0-based), HL = buffer
	a.db(0xF3) // DI: the function must hand interrupts back enabled
	a.ldHL(loaderBufFn)
	a.ldDE(uint16(fnTrack)<<8 | uint16(fnSector))
	a.ldBC(0x0105)
	a.db(0xCD, 0x13, 0x3D) // CALL #3D13
	a.db(0xED, 0x43)       // LD (fnbc),BC
	a.ref("fnbc")
	a.db(0xED, 0x53) // LD (fnde),DE
	a.ref("fnde")
	a.db(0xED, 0x57) // LD A,I
	a.db(0xF5, 0xE1) // PUSH AF / POP HL
	a.db(0x22)       // LD (ifffn),HL
	a.ref("ifffn")

	a.ldA(1)
	a.db(0x32) // LD (done),A
	a.ref("done")
	a.label("idle")
	a.db(0x76)       // HALT
	a.db(0x18, 0xFD) // JR idle

	a.label("romcall") // enter the DOS ROM routine whose address is in IX
	a.db(0xDD, 0xE5)   // PUSH IX
	a.db(0xC3, 0x2F, 0x3D)

	a.label("readsector")
	a.db(0xDD, 0x21) // LD IX,list
	a.ref("list")
	a.db(0xDD, 0xE5) // PUSH IX
	a.ldIX(0x2093)
	a.db(0xDD, 0xE5)
	a.db(0xC3, 0x2F, 0x3D)

	// The interrupt handler counts frames and returns through #3D2F, as a
	// handler must when the interrupted code may be inside the DOS ROM.
	a.label("isr")
	a.db(0xF5, 0xE5) // PUSH AF / PUSH HL
	a.db(0x2A)       // LD HL,(ticks)
	a.ref("ticks")
	a.db(0x23) // INC HL
	a.db(0x22) // LD (ticks),HL
	a.ref("ticks")
	a.db(0xE1, 0xF1)       // POP HL / POP AF
	a.db(0xFB)             // EI
	a.db(0xC3, 0x2F, 0x3D) // JP #3D2F
	if got := int(a.org) + len(a.code) - int(a.labels["isr"]); got != isrLen {
		t.Fatalf("interrupt handler is %d bytes, isrLen says %d", got, isrLen)
	}

	a.label("list")
	a.db(0x01) // end of the sector list
	for _, n := range []string{"done", "ticks", "afterwd", "iffwd", "fnbc", "fnde", "ifffn"} {
		a.label(n)
		a.dw(0)
	}
	return a.bytes(t), a.labels
}

const isrLen = 15

// basicLine encodes one BASIC program line.
func basicLine(number int, text ...byte) []byte {
	text = append(text, 0x0D)
	return append([]byte{byte(number >> 8), byte(number), byte(len(text)), byte(len(text) >> 8)}, text...)
}

// basicNumber is a numeric literal as BASIC stores it: digits, then the
// hidden 5-byte integer form.
func basicNumber(digits string, v uint16) []byte {
	return append([]byte(digits), 0x0E, 0, 0, byte(v), byte(v>>8), 0)
}

func sectorPattern(n int, seed byte) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*13) ^ seed ^ byte(i>>8)*31
	}
	return b
}

func buildBootDisk(t *testing.T) (img *formats.TRDFile, data []byte, dataLogical int, labels map[string]uint16) {
	const (
		tkRANDOMIZE, tkUSR, tkREM, tkLOAD, tkCODE = 0xF9, 0xC0, 0xEA, 0xEF, 0xAF
	)
	// 10 RANDOMIZE USR 15619: REM : LOAD "loader" CODE
	// 20 RANDOMIZE USR 32768
	l10 := append([]byte{tkRANDOMIZE, tkUSR}, basicNumber("15619", 15619)...)
	l10 = append(l10, ':', tkREM, ':', tkLOAD, '"', 'l', 'o', 'a', 'd', 'e', 'r', '"', tkCODE)
	l20 := append([]byte{tkRANDOMIZE, tkUSR}, basicNumber("32768", loaderOrg)...)
	prog := append(basicLine(10, l10...), basicLine(20, l20...)...)
	bootFile := append(append([]byte{}, prog...), 0x80, 0xAA, 10, 0) // autostart at line 10

	d := trdos.NewBlank("TEST")
	if _, err := d.AddFile("boot", 'B', uint16(len(prog)), uint16(len(prog)), bootFile); err != nil {
		t.Fatal(err)
	}
	data = sectorPattern(40*256, 0x5A)
	// The data file goes on after a one-sector loader: logical 16 = boot,
	// 17 = loader, 18.. = data.
	dataLogical = 18
	wd := dataLogical + 21 // read at controller level: track 2 (cylinder 1, side 0), sector 8
	fn := dataLogical + 30 // read by #3D13: logical track 3, sector 0
	if wd/16 != 2 || fn/16 != 3 {
		t.Fatal("test layout changed")
	}
	code, labels := buildLoader(t, byte(wd/32), byte(wd%16+1), byte(fn/16), byte(fn%16))
	if len(code) > 256 {
		t.Fatalf("loader is %d bytes, layout assumes one sector", len(code))
	}
	if _, err := d.AddFile("loader", 'C', loaderOrg, uint16(len(code)), code); err != nil {
		t.Fatal(err)
	}
	e, err := d.AddFile("data", 'C', 0xC000, uint16(len(data)), data)
	if err != nil || e.Logical() != dataLogical {
		t.Fatalf("data file at logical %d: %v", e.Logical(), err)
	}
	img, err = formats.DiskImageFromBytes(d.Data, "")
	if err != nil {
		t.Fatal(err)
	}
	return img, data, dataLogical, labels
}

func TestTRDOSBootRunsSyntheticLoader(t *testing.T) {
	rom, err := os.ReadFile("roms/48.rom")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		honest bool
		is48   bool
	}{{"128k-instant", false, false}, {"128k-honest", true, false}, {"48k-instant", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			var m *spectrum.Machine
			if c.is48 {
				m, err = spectrum.New48K(rom)
			} else {
				m, err = spectrum.NewPentagon128(rom, rom)
			}
			if err != nil {
				t.Fatal(err)
			}
			img, data, dataLogical, labels := buildBootDisk(t)
			stop := ""
			dos, err := formats.BootTRDOS(m, img, "", formats.TRDOSOptions{
				HonestTiming: c.honest,
				OnStop:       func(s string) { stop = s },
			})
			if err != nil {
				t.Fatal(err)
			}
			word := func(a uint16) uint16 {
				return uint16(m.Memory.Read(a)) | uint16(m.Memory.Read(a+1))<<8
			}
			frames := 0
			for ; frames < 1000 && word(labels["done"]) == 0 && stop == ""; frames++ {
				m.RunFrame()
			}
			if stop != "" {
				t.Fatalf("emulation stopped: %s", stop)
			}
			if word(labels["done"]) != 1 {
				t.Fatalf("loader did not finish in %d frames (pc=%04x)", frames, m.CPU.PC())
			}
			ram := func(a uint16, n int) []byte {
				b := make([]byte, n)
				for i := range b {
					b[i] = m.Memory.Read(a + uint16(i))
				}
				return b
			}
			off := func(logical int) int { return (logical - dataLogical) * 256 }
			if got, want := ram(loaderBufWD, 256), data[off(dataLogical+21):][:256]; !bytes.Equal(got, want) {
				t.Errorf("sector read through the ROM routine differs: % x ...", got[:8])
			}
			if got, want := ram(loaderBufFn, 256), data[off(dataLogical+30):][:256]; !bytes.Equal(got, want) {
				t.Errorf("sector read through #3D13 differs: % x ...", got[:8])
			}
			// the ROM read routine: A = 1, no error counted, interrupts on
			if a := word(labels["afterwd"]) >> 8; a != 1 {
				t.Errorf("read routine returned A = %d, want 1", a)
			}
			if m.Memory.Read(0x5CD6) != 0 {
				t.Errorf("error counter #5CD6 = %d", m.Memory.Read(0x5CD6))
			}
			if word(labels["iffwd"])&0x04 == 0 {
				t.Error("interrupts were off after the ROM read routine")
			}
			// #3D13: BC = 0 (no error), DE = #5CC2, interrupts enabled
			// although the caller had them disabled
			if bc, de := word(labels["fnbc"]), word(labels["fnde"]); bc != 0 || de != 0x5CC2 {
				t.Errorf("#3D13 returned BC=%04x DE=%04x", bc, de)
			}
			if word(labels["ifffn"])&0x04 == 0 {
				t.Error("interrupts were off after the #3D13 sector read")
			}
			if int(m.Memory.Read(0x5CF5))*16+int(m.Memory.Read(0x5CF4)) != dataLogical+31 {
				t.Errorf("#5CF4/#5CF5 not on the sector after the one read")
			}
			// the frame interrupt kept running while the loader was in the ROM
			if word(labels["ticks"]) == 0 || dos.Interrupts == 0 {
				t.Errorf("interrupts: handler ran %d times, %d taken inside the ROM", word(labels["ticks"]), dos.Interrupts)
			}
			if dos.WD.BytesRead < 256 || dos.Paged {
				t.Errorf("controller moved %d bytes, DOS paged = %v", dos.WD.BytesRead, dos.Paged)
			}
			t.Logf("%d frames, handler ran %d times, %d interrupts inside the ROM, %d lost-data events",
				frames, word(labels["ticks"]), dos.Interrupts, dos.WD.LostData)
		})
	}
}

func TestDiskFlagParsing(t *testing.T) {
	for _, c := range []struct {
		v          string
		autoSector bool
		want       string
	}{{"auto", false, "trdos"}, {"auto", true, "sector"}, {"trdos", true, "trdos"}, {"sector", false, "sector"}} {
		if got, err := resolveTRDAPI(c.v, c.autoSector); err != nil || got != c.want {
			t.Errorf("resolveTRDAPI(%q, %v) = %q, %v", c.v, c.autoSector, got, err)
		}
	}
	if _, err := resolveTRDAPI("rom", false); err == nil {
		t.Error("unknown --trd-api accepted")
	}
	if h, err := parseTRDTiming("honest"); err != nil || !h {
		t.Error("honest timing not recognised")
	}
	if h, err := parseTRDTiming("instant"); err != nil || h {
		t.Error("instant timing not recognised")
	}
	if _, err := parseTRDTiming("fast"); err == nil {
		t.Error("unknown --trd-timing accepted")
	}
}
