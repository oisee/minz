package pipeline

import (
	"fmt"
	"hash/fnv"
	"sort"

	"github.com/minz/minzc/pkg/blockprof"
	"github.com/minz/minzc/pkg/mir2"
)

// Measured block profiles (ADR 0056 Stage D): the map is taken at
// allocation entry, where the profile is also applied, so the hash a map
// records is the hash a later compile with the profile checks.

// prepareBlockProfile records the allocation-entry map of every function
// (Options.ProfileMap) and returns the measured weights of the functions
// whose profile entry matches (Options.BlockProfile).
func prepareBlockProfile(m *mir2.Module, opt Options, s *Steps) map[string]*mir2.MeasuredWeights {
	if seed := w39Int("MZ_W94_RANDPROF", 0); seed != 0 && opt.BlockProfile == nil {
		return randomBlockWeights(m, seed)
	}
	if !opt.ProfileMap && opt.BlockProfile == nil {
		return nil
	}
	s.profileFuncs = nil
	s.ProfileWarnings = nil
	var out map[string]*mir2.MeasuredWeights
	limit := w39Int("MZ_W94_CAP", mir2.DefaultProfileWeightCap)
	for _, f := range m.Funcs {
		fm := mir2.ProfileFuncMap(f)
		s.profileFuncs = append(s.profileFuncs, fm)
		if opt.BlockProfile == nil {
			continue
		}
		fp := opt.BlockProfile.Funcs[f.Name]
		switch {
		case fp == nil:
			s.ProfileWarnings = append(s.ProfileWarnings, fmt.Sprintf("profile: no entry for %s (estimated weights)", f.Name))
		case fp.Hash != fm.Hash:
			s.ProfileWarnings = append(s.ProfileWarnings, fmt.Sprintf("profile: %s is stale (MIR hash %s, profile %s); estimated weights", f.Name, fm.Hash, fp.Hash))
		default:
			if w := mir2.MeasuredBlockWeights(f, fp.Counts, fp.Unmapped, limit); w != nil {
				if out == nil {
					out = map[string]*mir2.MeasuredWeights{}
				}
				out[f.Name] = &mir2.MeasuredWeights{W: w}
			}
		}
	}
	sort.Strings(s.ProfileWarnings)
	return out
}

// finishBlockMap resolves the recorded map against the final assembly and
// inserts the rotation probes.
func finishBlockMap(s *Steps, opt Options) {
	asm, funcs := mir2.InsertProfileProbes(s.Assembly, s.profileFuncs)
	s.Assembly = asm
	s.BlockMap = &blockprof.Map{Schema: blockprof.MapSchema, Target: opt.target().Name, Funcs: funcs}
}

// randomBlockWeights gives every block of every function an arbitrary
// weight in [1, DefaultProfileWeightCap], derived from seed, the function
// and the block (MZ_W94_RANDPROF=seed, a test switch). A profile may hold
// any counts: compiling with one must change speed only, never results, so
// the differential fuzzers run with random weights too.
func randomBlockWeights(m *mir2.Module, seed int) map[string]*mir2.MeasuredWeights {
	out := map[string]*mir2.MeasuredWeights{}
	for _, f := range m.Funcs {
		w := map[string]int{}
		for _, b := range f.Blocks {
			h := fnv.New64a()
			fmt.Fprintf(h, "%d/%s/%s", seed, f.Name, b.Label)
			v := h.Sum64()
			// Mostly small weights, sometimes the cap: log-uniform.
			w[b.Label] = 1 << (v % 13)
			if w[b.Label] > mir2.DefaultProfileWeightCap {
				w[b.Label] = mir2.DefaultProfileWeightCap
			}
		}
		out[f.Name] = &mir2.MeasuredWeights{W: w}
	}
	return out
}
