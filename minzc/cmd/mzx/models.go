package main

import (
	"fmt"

	"github.com/minz/minzc/pkg/spectrum"
)

// newBankedModel creates the banked (128K-style) machine for a --model name,
// shared by the graphical and the headless entry points. The models are:
// 128k and pentagon (Pentagon 128 timing), pentagon256/512/1024,
// scorpion-memory (Scorpion 256K paging with the Pentagon frame, kept for
// compatibility) and scorpion (Scorpion 256K paging with the Scorpion frame:
// 69888 T, 312 x 224, INT 36 T).
func newBankedModel(model string, rom0, rom1 []byte) (*spectrum.Machine, error) {
	switch model {
	case "128k", "pentagon":
		return spectrum.NewPentagon128(rom0, rom1)
	case "pentagon256":
		return spectrum.NewPentagon(rom0, rom1, 256)
	case "pentagon512":
		return spectrum.NewPentagon(rom0, rom1, 512)
	case "pentagon1024":
		return spectrum.NewPentagon(rom0, rom1, 1024)
	case "scorpion-memory":
		return spectrum.NewScorpionMemory256(rom0, rom1)
	case "scorpion":
		return spectrum.NewScorpion256(rom0, rom1)
	}
	return nil, fmt.Errorf("not a banked model: %s", model)
}
