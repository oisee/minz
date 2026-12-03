// Package blockprof holds measured block-execution-count profiles (ADR 0056
// Stage D, decision 5): what the compiler writes to locate its MIR blocks in
// the assembled program, what an emulator writes when it counts executions
// per instruction address, and the fold that turns the two into per-function
// block counts the allocator can read back.
//
// The three files are plain JSON or text with a stable order, so a profile
// can be checked in and diffed:
//
//   - Map (mz --profile-map FILE): for every function, the hash of its MIR at
//     allocation entry, and for every block the assembler symbols at which an
//     execution of the block starts (its label, plus the label of each copy
//     of a loop header test that loop rotation placed at a latch), and the
//     block's static natural-loop depth.
//   - Counts (mze80/mze -pc-counts FILE): one line per executed instruction
//     address, "ADDR COUNT", hexadecimal address, ascending.
//   - Profile (mzprof fold): per function, the map's hash and the execution
//     count of every block.
//
// A block's count is the number of times the first instruction at one of its
// symbols executed. Two blocks whose symbols share an address (a block that
// emitted no code) both get that address's count; Fold reports them.
package blockprof

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// MapSchema and ProfileSchema version the two JSON files.
const (
	MapSchema     = "minz.block-map/v1"
	ProfileSchema = "minz.block-profile/v1"
)

// Map locates every MIR block of a compiled module in its assembly.
type Map struct {
	Schema string    `json:"schema"`
	Target string    `json:"target"`
	Funcs  []FuncMap `json:"funcs"`
}

// FuncMap is one function of a Map.
type FuncMap struct {
	Name   string     `json:"name"`
	Hash   string     `json:"hash"`
	Blocks []BlockMap `json:"blocks"`
}

// BlockMap is one block of a FuncMap. Syms are fully qualified assembler
// symbols (a local label prefixed with its global scope, as mza's symbol
// file writes it); an empty Syms means the block's label is not in the
// final assembly.
type BlockMap struct {
	Label string   `json:"label"`
	Depth int      `json:"depth"`
	Succs []string `json:"succs,omitempty"`
	Syms  []string `json:"syms,omitempty"`
	// Empty: no instruction between the block's label and the next label,
	// so the address it shares with that label counts the next block.
	Empty bool `json:"empty,omitempty"`
}

// Profile is a measured block-execution-count profile.
type Profile struct {
	Schema string                  `json:"schema"`
	Funcs  map[string]*FuncProfile `json:"funcs"`
}

// FuncProfile is one function of a Profile. Counts has an entry for every
// block of the map, zero when the block never ran or could not be located
// (Unmapped lists the latter; Shared lists blocks whose address another
// block of the function also starts at).
type FuncProfile struct {
	Hash     string            `json:"hash"`
	Counts   map[string]uint64 `json:"counts"`
	Unmapped []string          `json:"unmapped,omitempty"`
	Shared   []string          `json:"shared,omitempty"`
	Repaired []string          `json:"repaired,omitempty"`
}

// ReadMap, ReadProfile and WriteJSON load and store the JSON files.
func ReadMap(path string) (*Map, error) {
	var m Map
	if err := readJSON(path, &m); err != nil {
		return nil, err
	}
	if m.Schema != MapSchema {
		return nil, fmt.Errorf("%s: schema %q, want %q", path, m.Schema, MapSchema)
	}
	return &m, nil
}

func ReadProfile(path string) (*Profile, error) {
	var p Profile
	if err := readJSON(path, &p); err != nil {
		return nil, err
	}
	if p.Schema != ProfileSchema {
		return nil, fmt.Errorf("%s: schema %q, want %q", path, p.Schema, ProfileSchema)
	}
	if p.Funcs == nil {
		p.Funcs = map[string]*FuncProfile{}
	}
	return &p, nil
}

func readJSON(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Marshal renders v as indented JSON (map keys sorted, so the output is
// stable).
func Marshal(v any) []byte {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err) // only plain structs and maps are marshalled
	}
	return append(data, '\n')
}

// WriteJSON writes v to path as Marshal renders it.
func WriteJSON(path string, v any) error {
	return os.WriteFile(path, Marshal(v), 0o644)
}

// Counts maps an instruction address to the number of times an instruction
// started there.
type Counts map[uint32]uint64

// WriteCounts writes c as "ADDR COUNT" lines, ascending address, address in
// hexadecimal (six digits), count in decimal.
func WriteCounts(w io.Writer, c Counts) error {
	addrs := make([]uint32, 0, len(c))
	for a, n := range c {
		if n != 0 {
			addrs = append(addrs, a)
		}
	}
	sort.Slice(addrs, func(i, j int) bool { return addrs[i] < addrs[j] })
	bw := bufio.NewWriter(w)
	for _, a := range addrs {
		fmt.Fprintf(bw, "%06X %d\n", a, c[a])
	}
	return bw.Flush()
}

// CountsFromSlice converts a dense per-address counter (index = address).
func CountsFromSlice(dense []uint64) Counts {
	c := Counts{}
	for a, n := range dense {
		if n != 0 {
			c[uint32(a)] = n
		}
	}
	return c
}

// ReadCounts parses what WriteCounts writes.
func ReadCounts(r io.Reader) (Counts, error) {
	c := Counts{}
	sc := bufio.NewScanner(r)
	line := 0
	for sc.Scan() {
		line++
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 {
			return nil, fmt.Errorf("counts line %d: want ADDR COUNT", line)
		}
		a, err := strconv.ParseUint(f[0], 16, 32)
		if err != nil {
			return nil, fmt.Errorf("counts line %d: %w", line, err)
		}
		n, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("counts line %d: %w", line, err)
		}
		c[uint32(a)] += n
	}
	return c, sc.Err()
}

// ReadCountsFile reads counts written by mze80 -pc-counts (text), or the
// "exec" heatmap of mze --profile (JSON: hexadecimal address -> count).
func ReadCountsFile(path string) (Counts, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if t := strings.TrimSpace(string(data)); strings.HasPrefix(t, "{") {
		var heat struct {
			Exec map[string]uint64 `json:"exec"`
		}
		if err := json.Unmarshal(data, &heat); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		c := Counts{}
		for k, n := range heat.Exec {
			a, err := strconv.ParseUint(k, 16, 32)
			if err != nil {
				return nil, fmt.Errorf("%s: address %q: %w", path, k, err)
			}
			c[uint32(a)] += n
		}
		return c, nil
	}
	return ReadCounts(strings.NewReader(string(data)))
}

var symLine = regexp.MustCompile(`^\s*(\S+)\s*=\s*\$([0-9A-Fa-f]+)`)

// ReadSymbols parses an mza symbol file ("name = $ADDR (decimal)" lines).
func ReadSymbols(r io.Reader) (map[string]int, error) {
	syms := map[string]int{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		m := symLine.FindStringSubmatch(sc.Text())
		if m == nil {
			continue
		}
		v, err := strconv.ParseUint(m[2], 16, 32)
		if err != nil {
			return nil, err
		}
		syms[m[1]] = int(v)
	}
	return syms, sc.Err()
}

// Fold turns a map, the assembled program's symbols and an emulator's
// per-address counts into a profile. Only symbols are looked up, so the
// addresses may come from any origin the program was assembled at.
func Fold(m *Map, syms map[string]int, counts Counts) *Profile {
	p := &Profile{Schema: ProfileSchema, Funcs: map[string]*FuncProfile{}}
	for _, f := range m.Funcs {
		fp := &FuncProfile{Hash: f.Hash, Counts: make(map[string]uint64, len(f.Blocks))}
		owner := map[int][]string{}
		for _, b := range f.Blocks {
			var n uint64
			found := false
			for i, s := range b.Syms {
				a, ok := syms[s]
				if !ok {
					continue
				}
				found = true
				n += counts[uint32(a)]
				if i == 0 {
					owner[a] = append(owner[a], b.Label)
				}
			}
			if !found {
				fp.Unmapped = append(fp.Unmapped, b.Label)
			}
			fp.Counts[b.Label] = n
		}
		for _, labels := range owner {
			if len(labels) > 1 {
				fp.Shared = append(fp.Shared, labels...)
			}
		}
		fp.Repaired = repairFlow(f, fp.Counts, fp.Shared)
		sort.Strings(fp.Shared)
		p.Funcs[f.Name] = fp
	}
	return p
}

// repairFlow raises counts the code addresses undercount. The emitter may
// fold a block's test into another block's instruction (a loop header's
// test into the latch's DJNZ, say), so the block's own address runs less
// often than the block. Two sound lower bounds raise such counts until
// nothing changes: every execution of a block whose only predecessor is p
// follows an execution of p, so p ran at least as often as all such
// successors together; and every execution of a block whose only successor
// is s is followed by one of s, so s ran at least as often as all such
// predecessors together. It returns the raised blocks.
//
// A block whose address another block shares and that emitted no code has
// an upper bound there, not its count (an empty block before its successor
// gets the successor's count), so it never contributes to a bound.
func repairFlow(f FuncMap, counts map[string]uint64, shared []string) []string {
	// Of blocks sharing an address, the empty ones only have an upper
	// bound; with no emptiness recorded, all of them.
	marked := false
	isEmpty := map[string]bool{}
	for _, b := range f.Blocks {
		marked = marked || b.Empty
		isEmpty[b.Label] = b.Empty
	}
	upper := map[string]bool{}
	for _, l := range shared {
		if !marked || isEmpty[l] {
			upper[l] = true
		}
	}
	preds := map[string][]string{}
	succsOf := map[string][]string{}
	for _, b := range f.Blocks {
		succsOf[b.Label] = b.Succs
		for _, s := range b.Succs {
			preds[s] = append(preds[s], b.Label)
		}
	}
	raised := map[string]bool{}
	for pass := 0; pass < len(f.Blocks)+1; pass++ {
		changed := false
		for _, b := range f.Blocks {
			var sum uint64
			seen := map[string]bool{}
			for _, s := range b.Succs {
				if seen[s] {
					continue
				}
				seen[s] = true
				if len(preds[s]) == 1 && !upper[s] {
					sum += counts[s]
				}
			}
			var in uint64
			for _, p := range preds[b.Label] {
				if seen[p+"\x00in"] {
					continue
				}
				seen[p+"\x00in"] = true
				if succs := uniq(succsOf[p]); len(succs) == 1 && !upper[p] {
					in += counts[p]
				}
			}
			if in > sum {
				sum = in
			}
			if sum > counts[b.Label] {
				counts[b.Label] = sum
				raised[b.Label] = true
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	// A shared block that is one of the successors of a block p whose every
	// successor has p as its only predecessor ran exactly count(p) minus the
	// others (all located on their own): replace its upper bound by that.
	for pass := 0; pass < len(f.Blocks)+1; pass++ {
		changed := false
		for _, b := range f.Blocks {
			succs := uniq(b.Succs)
			var unknown string
			var rest uint64
			ok := len(succs) > 0
			for _, s := range succs {
				if len(preds[s]) != 1 {
					ok = false
					break
				}
				if upper[s] {
					if unknown != "" {
						ok = false
						break
					}
					unknown = s
					continue
				}
				rest += counts[s]
			}
			if ok && unknown != "" && rest <= counts[b.Label] {
				counts[unknown] = counts[b.Label] - rest
				raised[unknown] = true
				delete(upper, unknown)
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	var out []string
	for l := range raised {
		out = append(out, l)
	}
	sort.Strings(out)
	return out
}

func uniq(xs []string) []string {
	var out []string
	for _, x := range xs {
		dup := false
		for _, y := range out {
			dup = dup || x == y
		}
		if !dup {
			out = append(out, x)
		}
	}
	return out
}

// Equal reports whether two profiles hold the same counts for the same
// function hashes (Unmapped/Shared included).
func Equal(a, b *Profile) bool {
	return string(Marshal(a)) == string(Marshal(b))
}
