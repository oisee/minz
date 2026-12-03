package mir2

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"

	"github.com/minz/minzc/pkg/blockprof"
)

// Measured block frequencies (ADR 0056 Stage D, decision 5).
//
// A profile records, per function, how often each MIR block ran on a
// workload (package blockprof). With one, the allocator's block weights
// (loopWeightsFor) are the measured counts normalised to the function's
// entry count instead of LoopWeightBase^depth. Everything else is unchanged:
// a profile can only move values between homes, which the emitter handles
// for any allocation, so it changes speed, never meaning.

// FuncShapeHash identifies a function's MIR at allocation entry: a profile
// recorded for another shape (the source or the compiler changed) is stale
// and must not be applied.
func FuncShapeHash(f *Func) string {
	var sb strings.Builder
	dumpFunc(&sb, f)
	sum := sha256.Sum256([]byte(sb.String()))
	return hex.EncodeToString(sum[:8])
}

// ProfileFuncMap is the map entry of f before its symbols are resolved:
// its hash, and per block its label as the emitter writes it and its
// natural-loop depth.
func ProfileFuncMap(f *Func) blockprof.FuncMap {
	depth := loopDepths(f)
	fm := blockprof.FuncMap{Name: f.Name, Hash: FuncShapeHash(f)}
	for _, b := range f.Blocks {
		var succs []string
		if b.Term != nil {
			succs = b.Successors()
		}
		fm.Blocks = append(fm.Blocks, blockprof.BlockMap{Label: b.Label, Depth: depth[b.Label], Succs: succs, Syms: []string{blockLabel(f.Name, b.Label)}})
	}
	return fm
}

var (
	globalLabelLine = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_$.]*):`)
	localLabelLine  = regexp.MustCompile(`^(\.[A-Za-z_][A-Za-z0-9_$.]*):`)
	probeLine       = regexp.MustCompile(`^\.__prof_rot[0-9]+:$`)
	rotationLine    = regexp.MustCompile(`^\s*; loop rotation: test of (\S+) repeated at the back edge`)
)

// InsertProfileProbes resolves the block labels of funcs (as ProfileFuncMap
// writes them) to the symbols the assembler gives them in asm, and places an
// unreferenced local label after every loop-rotation marker, so the copy of
// a header test at a latch counts as an execution of the header. Labels
// assemble to no bytes: the returned text assembles to the same binary.
func InsertProfileProbes(asm string, funcs []blockprof.FuncMap) (string, []blockprof.FuncMap) {
	type ref struct{ f, b int }
	byLabel := map[string][]ref{}
	byFunc := map[string]int{}
	labelSym := map[ref]string{}
	out := make([]blockprof.FuncMap, len(funcs))
	for fi, f := range funcs {
		out[fi] = blockprof.FuncMap{Name: f.Name, Hash: f.Hash, Blocks: make([]blockprof.BlockMap, len(f.Blocks))}
		byFunc[sanitizeIdent(f.Name)] = fi
		for bi, b := range f.Blocks {
			out[fi].Blocks[bi] = blockprof.BlockMap{Label: b.Label, Depth: b.Depth, Succs: b.Succs}
			if len(b.Syms) > 0 {
				byLabel[b.Syms[0]] = append(byLabel[b.Syms[0]], ref{fi, bi})
			}
		}
	}
	// Idempotent: probes of an earlier call (a compile nested in another,
	// such as the variant search's product) are replaced.
	var lines []string
	for _, line := range strings.Split(asm, "\n") {
		if !probeLine.MatchString(line) {
			lines = append(lines, line)
		}
	}
	var sb strings.Builder
	sb.Grow(len(asm) + 1024)
	scope, curFunc, probes := "", -1, 0
	// pending: blocks whose label was the last label line; a block is empty
	// when another label follows before any instruction.
	var pending []ref
	empty := map[ref]bool{}
	for i, line := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(line)
		if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, ";") {
			if globalLabelLine.MatchString(line) || localLabelLine.MatchString(line) {
				for _, r := range pending {
					empty[r] = true
				}
			}
			pending = nil
		}
		if m := globalLabelLine.FindStringSubmatch(line); m != nil {
			scope = m[1]
			if fi, ok := byFunc[scope]; ok {
				curFunc = fi
			} else {
				curFunc = -1
			}
			for _, r := range byLabel[scope] {
				if labelSym[r] == "" {
					labelSym[r] = scope
					pending = append(pending, r)
				}
			}
			continue
		}
		if m := localLabelLine.FindStringSubmatch(line); m != nil && scope != "" {
			for _, r := range byLabel[m[1]] {
				if labelSym[r] == "" {
					labelSym[r] = scope + m[1]
					pending = append(pending, r)
				}
			}
			continue
		}
		if m := rotationLine.FindStringSubmatch(line); m != nil && curFunc >= 0 && scope != "" {
			for bi, b := range out[curFunc].Blocks {
				if b.Label == m[1] {
					probe := fmt.Sprintf(".__prof_rot%d", probes)
					probes++
					sb.WriteString("\n" + probe + ":")
					out[curFunc].Blocks[bi].Syms = append(out[curFunc].Blocks[bi].Syms, scope+probe)
					break
				}
			}
		}
	}
	// Each block: its label's symbol first (the first definition, should a
	// label ever be defined twice), then its rotation probes.
	for fi := range out {
		for bi := range out[fi].Blocks {
			b := &out[fi].Blocks[bi]
			var syms []string
			b.Empty = empty[ref{fi, bi}]
			if l := labelSym[ref{fi, bi}]; l != "" {
				syms = append(syms, l)
			}
			b.Syms = append(syms, b.Syms...)
		}
	}
	return sb.String(), out
}

// DefaultProfileWeightCap bounds a measured block weight (the static
// estimate's bound is 8^3 = 512).
const DefaultProfileWeightCap = 4096

// MeasuredBlockWeights normalises a function's measured block counts to
// weights the allocator reads like LoopWeightBase^depth: the entry block
// weighs 1, a block that ran k times per entry weighs round(k), every block
// at least 1 (a block that never ran on the workload is not free) and at
// most limit. It returns nil when the entry never ran (no information:
// the static estimate applies). A block the fold could not locate (its code
// was merged away by a text pass) has no count of its own; it weighs as
// much as its heaviest located predecessor.
func MeasuredBlockWeights(f *Func, counts map[string]uint64, unmapped []string, limit int) map[string]int {
	if len(f.Blocks) == 0 || limit < 1 {
		return nil
	}
	entry := counts[f.Blocks[0].Label]
	if entry == 0 {
		return nil
	}
	w := make(map[string]int, len(f.Blocks))
	if profileWeightMode == "branch" {
		// Branch probabilities only: a block in a loop weighs the static
		// weight of its loop times how often it runs per execution of the
		// loop's header; the loop's own weight stays 8^depth.
		static := blockWeights(f, 8, 3)
		inner := innermostLoopHeaders(f)
		for _, b := range f.Blocks {
			base, ref := uint64(1), entry
			if h, ok := inner[b.Label]; ok {
				base, ref = uint64(static[b.Label]), counts[h]
			}
			v := uint64(1)
			if ref > 0 {
				v = (counts[b.Label]*base + ref/2) / ref
			} else {
				v = base
			}
			w[b.Label] = int(max(1, min(v, uint64(limit))))
		}
		return w
	}
	if pow := envInt("MZ_W94_POW", 100); pow != 100 {
		// Compressed: (count per entry)^(pow/100).
		for _, b := range f.Blocks {
			r := math.Pow(float64(counts[b.Label])/float64(entry), float64(pow)/100)
			w[b.Label] = int(max(1, min(math.Round(r), float64(limit))))
		}
		return w
	}
	for _, b := range f.Blocks {
		c := counts[b.Label]
		v := (c + entry/2) / entry
		switch {
		case v < 1:
			w[b.Label] = 1
		case v > uint64(limit):
			w[b.Label] = limit
		default:
			w[b.Label] = int(v)
		}
	}
	if len(unmapped) > 0 {
		lost := map[string]bool{}
		for _, l := range unmapped {
			lost[l] = true
		}
		for _, b := range f.Blocks {
			for _, s := range b.Successors() {
				if lost[s] && !lost[b.Label] && w[b.Label] > w[s] {
					w[s] = w[b.Label]
				}
			}
		}
	}
	return w
}

// profileWeightMode selects how counts become weights (measurement
// switch MZ_W94_MODE): "" = counts per entry; "branch" = static loop weights
// scaled by in-loop branch frequencies.
var profileWeightMode = os.Getenv("MZ_W94_MODE")

// innermostLoopHeaders maps every block in a natural loop to the header of
// the smallest loop containing it.
func innermostLoopHeaders(f *Func) map[string]string {
	bodies := naturalLoopBodies(f)
	out := map[string]string{}
	for h, body := range bodies {
		for l := range body {
			if cur, ok := out[l]; !ok || len(body) < len(bodies[cur]) || len(body) == len(bodies[cur]) && h < cur {
				out[l] = h
			}
		}
	}
	return out
}

// MeasuredWeights holds one function's measured block weights.
type MeasuredWeights struct{ W map[string]int }

// profileWeightsFor returns z.BlockWeights extended to every block of f
// (a block the profile does not know weighs 1).
func profileWeightsFor(f *Func, weights map[string]int) map[string]int {
	out := make(map[string]int, len(f.Blocks))
	for _, b := range f.Blocks {
		if v := weights[b.Label]; v > 0 {
			out[b.Label] = v
		} else {
			out[b.Label] = 1
		}
	}
	return out
}

// StaticBlockWeights is the estimate a profile replaces (exported for the
// estimate-vs-measured report).
func StaticBlockWeights(f *Func) map[string]int {
	return blockWeights(f, 8, 3)
}
