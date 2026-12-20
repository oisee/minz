//go:build mzx_headless

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/minz/minzc/pkg/spectrum"
)

// tapBlock frames one tape block: length, flag, payload, XOR checksum.
func tapBlock(flag byte, data []byte) []byte {
	sum := flag
	for _, b := range data {
		sum ^= b
	}
	n := len(data) + 2
	out := []byte{byte(n), byte(n >> 8), flag}
	out = append(out, data...)
	return append(out, sum)
}

// A tape holding a BASIC program with an autostart line must load and run
// with no keys typed: --tap enters LOAD "" itself.
func TestHeadlessTapeAutoLoad(t *testing.T) {
	// 10 POKE 32768,42
	body := []byte{0xF4}
	body = append(body, "32768"...)
	body = append(body, 0x0E, 0x00, 0x00, 0x00, 0x80, 0x00, ',')
	body = append(body, "42"...)
	body = append(body, 0x0E, 0x00, 0x00, 0x2A, 0x00, 0x00, 0x0D)
	prog := append([]byte{0x00, 0x0A, byte(len(body)), byte(len(body) >> 8)}, body...)
	n := len(prog)
	header := append([]byte{0x00}, "autoload  "...)
	header = append(header, byte(n), byte(n>>8), 10, 0, byte(n), byte(n>>8))
	tape := append(tapBlock(0x00, header), tapBlock(0xFF, prog)...)
	path := filepath.Join(t.TempDir(), "p.tap")
	if err := os.WriteFile(path, tape, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, auto := range []bool{false, true} {
		m, err := spectrum.New48K(embedded48ROM)
		if err != nil {
			t.Fatal(err)
		}
		if err := installHeadlessTape(m, path, auto); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 200; i++ {
			m.RunFrame()
		}
		got := m.Memory.Read(0x8000)
		if auto && got != 42 {
			t.Errorf("autoload: (32768) = %d, want 42: the program did not run", got)
		}
		if !auto && got == 42 {
			t.Errorf("no autoload: the program ran without LOAD")
		}
	}
}
