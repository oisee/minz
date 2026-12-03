//go:build mzx_headless

package main

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/minz/minzc/pkg/spectrum"
)

// A tone on the second TurboSound chip only must reach the headless WAV.
func TestHeadlessWAVMixesTurboSoundChips(t *testing.T) {
	m, err := spectrum.NewPentagon128(embedded48ROM, embedded48ROM)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.EnableTurboSound(); err != nil {
		t.Fatal(err)
	}
	m.AY2.WriteRegister(0, 0x40)
	m.AY2.WriteRegister(7, 0x3E)
	m.AY2.WriteRegister(8, 0x0F)
	m.CPU.SetPC(0x8000)
	m.Memory.Write(0x8000, 0x18, false) // JR $
	m.Memory.Write(0x8001, 0xFE, false)
	chips := []*spectrum.AYChip{m.AY, m.AY2}
	a := &headlessAudio{}
	for i := 0; i < 10; i++ {
		m.RunFrame()
		a.drain(chips)
	}
	if len(a.l) < 9*spectrum.BeeperSampleRate/50 {
		t.Fatalf("%d samples for 10 frames", len(a.l))
	}
	path := filepath.Join(t.TempDir(), "t.wav")
	if err := a.writeWAV(path); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if string(b[0:4]) != "RIFF" || binary.LittleEndian.Uint32(b[40:]) != uint32(len(a.l)*4) {
		t.Fatal("bad WAV header")
	}
	lo, hi := 0, 0
	for i := 44; i+1 < len(b); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(b[i:])))
		lo, hi = min(lo, v), max(hi, v)
	}
	if hi-lo < 10000 {
		t.Errorf("tone on chip 1 missing: range %d..%d", lo, hi)
	}
}
