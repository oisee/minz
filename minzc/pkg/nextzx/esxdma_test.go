package nextzx

import (
	"os"
	"path/filepath"
	"testing"
)

// A burst DMA (memory to an undecoded port, here $DF) running while an
// esxDOS F_READ is charged at a finite card rate: the DMA keeps its bytes
// coming at the prescaler's period inside the read, as on the machine where
// the firmware's code is what the DMA interrupts, and the call ends later by
// the clocks the DMA held the bus. PortOut sees every DMA write with its
// clock.
func TestDMADuringESXDOSRead(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), make([]byte, 1000), 0o644); err != nil {
		t.Fatal(err)
	}
	const n, p = 10, 10
	prog := []byte{
		0xF3,
		0xDD, 0x21, 0x00, 0x90, 0x06, 0x01, 0xCF, 0x9A, // F_OPEN big.bin, read
		0x5F, 0x3E, 0x87, 0xD3, 0x6B, 0x7B, // LD E,A; LD A,enable; OUT ($6B),A; LD A,E
		0xDD, 0x21, 0x00, 0xA0, 0x01, 0xE8, 0x03, // LD IX,$A000; LD BC,1000
		0xCF, 0x9D, // F_READ (at $8016)
		0x76,
	}
	type write struct {
		v byte
		t int
	}
	run := func(enable byte) (writes []write, rstT, haltT int) {
		m := New()
		if err := m.AttachSD(dir, false); err != nil {
			t.Fatal(err)
		}
		defer m.Close()
		m.SetSDRate(35000) // 1000 bytes: 100000 T at 3.5 MHz
		m.Load(0x9000, []byte("big.bin\x00"))
		for i := 0; i < n; i++ {
			m.Page(0)[i] = byte(0x40 + i) // $C000 in slot 6
		}
		// A $C000 memory increment -> B port $DF I/O fixed, prescaler p, burst
		dp := dmaCopyProg(0xC000, 0x00DF, n, []byte{0x14}, []byte{0x68, 0x21, p}, 0x87)
		dp[len(dp)-5] = 0xCD
		for _, b := range dp[:len(dp)-1] {
			m.out(0x6B, b)
		}
		prog[11] = enable
		m.Load(0x8000, prog)
		m.CPU.SetPC(0x8000)
		m.CPU.SetSP(0xBFF0)
		m.PortOut = func(a uint16, v byte, _ uint64, tt int) {
			if a&0xFF == 0xDF {
				writes = append(writes, write{v, tt})
			}
		}
		for m.CPU.PC() != 0x8016 {
			if m.CPU.Tstates > 10000 {
				t.Fatal("RST not reached")
			}
			m.step()
		}
		rstT = m.CPU.Tstates
		if _, ok := m.RunUntilHalt(10); !ok {
			t.Fatal("no HALT")
		}
		return writes, rstT, m.CPU.Tstates
	}
	base, _, baseHalt := run(0x83) // DMA disabled
	if len(base) != 0 {
		t.Fatalf("disabled DMA wrote %d bytes", len(base))
	}
	writes, rstT, haltT := run(0x87)
	if len(writes) != n {
		t.Fatalf("%d DMA writes before the HALT, want %d", len(writes), n)
	}
	inside := 0
	for i, w := range writes {
		if w.v != byte(0x40+i) {
			t.Errorf("write %d: %02X", i, w.v)
		}
		if i > 0 && writes[i-1].t > rstT { // inside the call: the DMA's own period
			if d := w.t - writes[i-1].t; d != 4*p+6 {
				t.Errorf("write %d: %d T after the previous one, want the burst period %d", i, d, 4*p+6)
			}
		}
		if w.t > rstT && w.t < haltT {
			inside++
		}
	}
	if inside < n-2 {
		t.Errorf("%d of %d DMA writes inside the read (RST at %d, HALT at %d): the DMA stopped during the call", inside, n, rstT, haltT)
	}
	// Each burst byte holds the bus for 10 clocks (WAITING_ACK, 3 + 3,
	// and 3 until the CPU runs).
	if d := haltT - baseHalt; d < 10*n || d > 10*n+4*p+6 {
		t.Errorf("the DMA made the program %d T longer, want about %d", d, 10*n)
	}
}

// DMABusy follows the bus: true while a continuous transfer holds it.
func TestDMABusyExported(t *testing.T) {
	m := New()
	if m.DMABusy() {
		t.Fatal("idle DMA busy")
	}
	for _, b := range dmaCopyProg(0xC000, 0x4000, 4, []byte{0x14}, []byte{0x10}, 0x87) {
		m.out(0x6B, b)
	}
	if !m.DMABusy() {
		t.Fatal("enabled continuous DMA not busy")
	}
	for m.dma.active {
		m.step()
	}
	if m.DMABusy() {
		t.Fatal("finished DMA busy")
	}
}
