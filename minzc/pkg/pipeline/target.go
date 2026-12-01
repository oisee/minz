package pipeline

import (
	"github.com/minz/minzc/pkg/emulator"
	"github.com/minz/minzc/pkg/mir2"
	"github.com/minz/minzc/pkg/z80asm"
)

// normalizeTarget turns Backend "z80n" (ADR 0056 stage A) into a Z80
// compile with the Z80N target: the Z80N has the Z80's registers, widths and
// ABI, so every Z80 path of the pipeline applies, and the emitter asks the
// target description for the extra instructions.
func normalizeTarget(opts []Options) []Options {
	if len(opts) == 0 || opts[0].Backend != "z80n" && opts[0].Backend != "next" {
		return opts
	}
	out := append([]Options(nil), opts...)
	for i := range out {
		if out[i].Backend == "z80n" || out[i].Backend == "next" || out[i].Backend == "" || out[i].Backend == "z80" {
			out[i].Backend = "z80"
			out[i].z80n = true
		}
	}
	return out
}

// target is the processor description of a compile.
func (o Options) target() *mir2.Target {
	switch {
	case o.z80n:
		return mir2.TargetZ80N
	case o.Backend == "ez80":
		return mir2.TargetEZ80
	}
	return mir2.TargetZ80
}

// wide24 reports whether the compile targets 24-bit pairs and pointers (the
// eZ80 in ADL mode, ADR 0054): pointer-type repair and verification, the
// 16-bit relabelling before emission, and the ADL emitter mode.
func (o Options) wide24() bool { return o.target().Has(mir2.FeatWide24) }

// z80Backend reports whether the compile uses the Z80 emitter at 16 bits
// (Z80 or Z80N), as opposed to another backend ("c", ...) or the eZ80.
func (o Options) z80Backend() bool { return o.Backend == "" || o.Backend == "z80" }

// asmTarget is the pipeline.Assemble target of a Z80-family product.
func (o Options) asmTarget() string {
	if o.z80n {
		return string(z80asm.TargetZXNext)
	}
	return "z80"
}

// newTargetEmulator returns a fresh emulator for the target's CPU.
func newTargetEmulator(t *mir2.Target) *emulator.RemogattoZ80 {
	z := emulator.NewRemogattoZ80()
	if t != nil && t.CPU == "z80n" {
		z.EnableZ80N()
	}
	return z
}

// assemblerFor returns an assembler for the CPU the emulator runs.
func assemblerFor(z *emulator.RemogattoZ80) *z80asm.Assembler {
	return newZ80Assembler(z.Z80N())
}

func newZ80Assembler(z80n bool) *z80asm.Assembler {
	a := z80asm.NewAssembler()
	if z80n {
		a.SetCPUMode(z80asm.CPUModeZ80N)
	}
	return a
}

// target is the processor description the product was compiled for.
func (s Steps) target() *mir2.Target {
	if s.tgt != nil {
		return s.tgt
	}
	if s.z80n {
		return mir2.TargetZ80N
	}
	return mir2.TargetZ80
}
