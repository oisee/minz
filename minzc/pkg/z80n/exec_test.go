package z80n_test

import (
	"math/rand"
	"testing"

	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/z80n"
	"github.com/remogatto/z80"
)

// flatBus is 64 KB of RAM with recorded port writes and NEXTREG writes.
type flatBus struct {
	mem   [65536]byte
	outs  [][2]uint16
	nregs [][2]byte
	in    byte
}

func (b *flatBus) Read(a uint16) byte     { return b.mem[a] }
func (b *flatBus) Write(a uint16, v byte) { b.mem[a] = v }
func (b *flatBus) In(p uint16) byte       { return b.in }
func (b *flatBus) Out(p uint16, v byte)   { b.outs = append(b.outs, [2]uint16{p, uint16(v)}) }
func (b *flatBus) NextReg(r, v byte)      { b.nregs = append(b.nregs, [2]byte{r, v}) }

type nopPorts struct{ bus *flatBus }

func (p nopPorts) ReadPort(a uint16) byte                     { return p.bus.in }
func (p nopPorts) WritePort(a uint16, v byte)                 {}
func (p nopPorts) ReadPortInternal(a uint16, c bool) byte     { return p.bus.in }
func (p nopPorts) WritePortInternal(a uint16, v byte, c bool) {}
func (p nopPorts) ContendPortPreio(a uint16)                  {}
func (p nopPorts) ContendPortPostio(a uint16)                 {}

// TestExecMatchesEmulator runs every Z80N instruction from random register
// states through Exec and through pkg/emulator's own Z80N step, and compares
// registers, memory around the pointers, and T-states.
func TestExecMatchesEmulator(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	const org = 0x6000
	for _, in := range z80n.Table {
		if in.Opcode == 0x98 { // JP (C) reads a port: the emulator's port model differs; covered below
			continue
		}
		for k := 0; k < 200; k++ {
			code := []byte{0xED, in.Opcode, byte(rng.Intn(256)), byte(rng.Intn(256))}
			if in.Opcode == 0x91 || in.Opcode == 0x92 {
				code[2] = 0x07 // a register with no side effect in the emulator (not MMU)
			}
			r := emulator.Registers{A: byte(rng.Intn(256)), F: byte(rng.Intn(256)), BC: uint16(rng.Intn(65536)),
				DE: uint16(0x8000 + rng.Intn(0x4000)), HL: uint16(0x8000 + rng.Intn(0x4000)), SP: 0xF000, PC: org}
			if in.TLast != 0 {
				r.BC = uint16(1 + rng.Intn(3))
			}
			fill := make([]byte, 0x6000)
			rng.Read(fill)

			ref := emulator.NewRemogattoZ80()
			ref.EnableZ80N()
			ref.LoadMemory(0x8000, fill)
			ref.LoadMemory(org, code)
			ref.SetRegisters(r)
			refT := ref.Step()
			rr := ref.GetRegisters()

			bus := &flatBus{}
			copy(bus.mem[0x8000:], fill)
			copy(bus.mem[org:], code)
			c := z80.NewZ80(bus2mem{bus}, nopPorts{bus})
			c.A, c.F = r.A, r.F
			c.SetBC(r.BC)
			c.SetDE(r.DE)
			c.SetHL(r.HL)
			c.SetSP(r.SP)
			c.SetPC(r.PC)
			gotT, ok := z80n.Exec(c, bus)
			if !ok {
				t.Fatalf("%s: not executed", in.Mnemonic)
			}
			got := emulator.Registers{A: c.A, F: c.F, BC: c.BC(), DE: c.DE(), HL: c.HL(), SP: c.SP(), PC: c.PC()}
			got.IX, got.IY = rr.IX, rr.IY
			if got != rr || gotT != refT {
				t.Fatalf("%s case %d: got %+v %dT, emulator %+v %dT", in.Mnemonic, k, got, gotT, rr, refT)
			}
			for a := 0x8000; a < 0xE000; a++ {
				if bus.mem[a] != ref.GetMemory(uint16(a)) {
					t.Fatalf("%s case %d: memory %04X = %02X, emulator %02X", in.Mnemonic, k, a, bus.mem[a], ref.GetMemory(uint16(a)))
				}
			}
			if in.Opcode == 0x91 && (len(bus.nregs) != 1 || bus.nregs[0] != [2]byte{0x07, code[3]}) {
				t.Fatalf("NEXTREG reg,val: %v", bus.nregs)
			}
		}
	}
}

func TestExecJPC(t *testing.T) {
	bus := &flatBus{in: 0x12}
	copy(bus.mem[0x8000:], []byte{0xED, 0x98})
	c := z80.NewZ80(bus2mem{bus}, nopPorts{bus})
	c.SetPC(0x8000)
	if tt, ok := z80n.Exec(c, bus); !ok || tt != 13 || c.PC() != 0x8000+0x12<<6 {
		t.Fatalf("JP (C): %v %d PC=%04X", ok, tt, c.PC())
	}
}

func TestExecIgnoresZ80(t *testing.T) {
	bus := &flatBus{}
	copy(bus.mem[0x8000:], []byte{0xED, 0xB0}) // LDIR
	c := z80.NewZ80(bus2mem{bus}, nopPorts{bus})
	c.SetPC(0x8000)
	if _, ok := z80n.Exec(c, bus); ok || c.PC() != 0x8000 {
		t.Fatal("LDIR must be left to the Z80 core")
	}
}

// bus2mem adapts flatBus to z80.MemoryAccessor (only what NewZ80 needs).
type bus2mem struct{ b *flatBus }

func (m bus2mem) ReadByte(a uint16) byte                          { return m.b.mem[a] }
func (m bus2mem) ReadByteInternal(a uint16) byte                  { return m.b.mem[a] }
func (m bus2mem) WriteByte(a uint16, v byte)                      { m.b.mem[a] = v }
func (m bus2mem) WriteByteInternal(a uint16, v byte)              { m.b.mem[a] = v }
func (m bus2mem) ContendRead(a uint16, t int)                     {}
func (m bus2mem) ContendReadNoMreq(a uint16, t int)               {}
func (m bus2mem) ContendReadNoMreq_loop(a uint16, t int, c uint)  {}
func (m bus2mem) ContendWriteNoMreq(a uint16, t int)              {}
func (m bus2mem) ContendWriteNoMreq_loop(a uint16, t int, c uint) {}
func (m bus2mem) Read(a uint16) byte                              { return m.b.mem[a] }
func (m bus2mem) Write(a uint16, v byte, protectROM bool)         { m.b.mem[a] = v }
func (m bus2mem) Data() []byte                                    { return m.b.mem[:] }
