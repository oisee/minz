package main

import "testing"

// Both entry points build banked machines through newBankedModel: scorpion
// has the Scorpion frame, scorpion-memory keeps the Pentagon frame.
func TestNewBankedModelScorpion(t *testing.T) {
	for _, c := range []struct {
		model string
		frame int
		intT  int
	}{
		{"scorpion", 69888, 36},
		{"scorpion-memory", 71680, 32},
		{"pentagon", 71680, 32},
		{"pentagon512", 71680, 32},
	} {
		m, err := newBankedModel(c.model, nil, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.model, err)
		}
		if m.Mode.TStatesPerFrame() != c.frame || m.Mode.IntT() != c.intT {
			t.Errorf("%s: frame %d INT %d, want %d %d", c.model, m.Mode.TStatesPerFrame(), m.Mode.IntT(), c.frame, c.intT)
		}
		if scorp := c.model == "scorpion" || c.model == "scorpion-memory"; m.Memory.ScorpionPagingEnabled() != scorp {
			t.Errorf("%s: Scorpion paging %v", c.model, !scorp)
		}
	}
	if _, err := newBankedModel("48k", nil, nil); err == nil {
		t.Error("48k accepted as a banked model")
	}
}
