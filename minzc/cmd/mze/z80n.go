package main

import (
	"fmt"

	"github.com/minz/minzc/pkg/emulator"
)

// The CPU flag lives here, not in main.go: main.go is pinned by the frozen
// Autosiril file gate (see paging.go).
var cpuName string

const cpuHelp = `

CPU (--cpu z80 | z80n):
  z80n  ZX Spectrum Next Z80N: the extended instructions of pkg/z80n (MUL D,E,
        ADD HL,A, barrel shifts, NEXTREG, ...) with their table T-states.
        NEXTREG writes are recorded; MMU0-7 ($50-$57) map 8K pages into the
        64K space. Not combinable with --model 128k.`

func init() {
	rootCmd.Flags().StringVar(&cpuName, "cpu", "z80", "CPU: z80, z80n (ZX Spectrum Next extended instructions)")
	rootCmd.Long += cpuHelp
}

// setupCPU applies --cpu to a freshly created machine (called from the
// machine hook in paging.go).
func setupCPU(cpu *emulator.RemogattoZ80, name, model string) error {
	switch name {
	case "", "z80":
		return nil
	case "z80n", "next":
		if model != "" && model != "48k" {
			return fmt.Errorf("--cpu z80n has its own 8K MMU; it cannot be combined with --model %s", model)
		}
		cpu.EnableZ80N()
		return nil
	}
	return fmt.Errorf("unknown --cpu %q (z80, z80n)", name)
}
