package pipeline

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Loop state across calls on eZ80 (spill_store_sink.go): loops whose
// carried words are live across calls to a function that writes every
// register, so they get memory homes, and that change on some paths and
// only pass the old value along on others (also through nested ifs, a
// second loop level, and early exits). The calls also read the state, so
// a cell holding a stale value shows in the result. Each function is
// evaluated on the host and asserted on the emulator, default and
// --Osize.
//
// Half the functions also exchange two variables through vt (the join
// edges then pass other cells' reloads) or change a variable around a call
// and restore it (the edge passes the reload taken before the change).
// Mutation checks (W84): skipping the edge stores fails at seed 0;
// dropping the refusal of a store over a tied value live at the edge
// (spillTiedLiveAtEnd) fails at seeds 13 and 19, so the default runs 24.
//
// MZ_LOOPCALL_SEEDS=N runs N seeds (default 24).

type loopCallGen struct {
	r     *rand.Rand
	nv    int
	lines []string
	ops   []func(v []int64, h *int64) bool // true: early exit of the loop
	depth int
	rot   bool // also exchanges of two variables
}

func (g *loopCallGen) indent(s string) string {
	return strings.Repeat("    ", g.depth) + s
}

func (g *loopCallGen) block(n int) {
	for s := 0; s < n; s++ {
		g.stmt()
	}
}

func (g *loopCallGen) stmt() {
	i, j := g.r.Intn(g.nv), g.r.Intn(g.nv)
	k := int64(g.r.Intn(600) - 300)
	c := g.r.Intn(9)
	if g.rot && g.r.Intn(3) == 0 {
		c = 9 + g.r.Intn(2)
	}
	switch {
	case c < 2: // call reading state: h = mix(h, vi) (writes every register)
		g.lines = append(g.lines, g.indent(fmt.Sprintf("mix(v%d)", i)))
		g.ops = append(g.ops, func(v []int64, h *int64) bool {
			*h = mulStageWrap16(*h*3+v[i], true)
			return false
		})
	case c < 4:
		g.lines = append(g.lines, g.indent(fmt.Sprintf("v%d = v%d + (%d as i16)", i, j, k)))
		g.ops = append(g.ops, func(v []int64, h *int64) bool { v[i] = mulStageWrap16(v[j]+k, true); return false })
	case c < 5:
		g.lines = append(g.lines, g.indent(fmt.Sprintf("v%d = v%d", i, j)))
		g.ops = append(g.ops, func(v []int64, h *int64) bool { v[i] = v[j]; return false })
	case c < 8 && g.depth < 4: // if / else with work on some paths only
		cmp := []string{"<", ">=", "==", "!="}[g.r.Intn(4)]
		kk := int64(g.r.Intn(400) - 200)
		g.lines = append(g.lines, g.indent(fmt.Sprintf("if v%d %s (%d as i16) {", i, cmp, kk)))
		mark := len(g.ops)
		g.depth++
		g.block(1 + g.r.Intn(3))
		g.depth--
		thenOps := append([]func([]int64, *int64) bool(nil), g.ops[mark:]...)
		g.ops = g.ops[:mark]
		var elseOps []func([]int64, *int64) bool
		if g.r.Intn(2) == 0 {
			g.lines = append(g.lines, g.indent("} else {"))
			g.depth++
			g.block(1 + g.r.Intn(2))
			g.depth--
			elseOps = append(elseOps, g.ops[mark:]...)
			g.ops = g.ops[:mark]
		}
		g.lines = append(g.lines, g.indent("}"))
		test := func(x int64) bool {
			switch cmp {
			case "<":
				return x < kk
			case ">=":
				return x >= kk
			case "==":
				return x == kk
			}
			return x != kk
		}
		g.ops = append(g.ops, func(v []int64, h *int64) bool {
			ops := elseOps
			if test(v[i]) {
				ops = thenOps
			}
			for _, op := range ops {
				if op(v, h) {
					return true
				}
			}
			return false
		})
	case c == 9 && i != j: // exchange through vt: the join edges then
		// pass other cells' reloads as arguments (parallel copies)
		g.lines = append(g.lines, g.indent(fmt.Sprintf("vt = v%d", i)),
			g.indent(fmt.Sprintf("v%d = v%d", i, j)), g.indent(fmt.Sprintf("v%d = vt", j)))
		g.ops = append(g.ops, func(v []int64, h *int64) bool { v[i], v[j] = v[j], v[i]; return false })
	case c == 10: // change a variable, use it in a call, then restore it:
		// the join edge passes the reload taken before the change
		g.lines = append(g.lines, g.indent(fmt.Sprintf("vt = v%d", i)),
			g.indent(fmt.Sprintf("v%d = v%d + (%d as i16)", i, j, k)),
			g.indent(fmt.Sprintf("mix(v%d)", i)), g.indent(fmt.Sprintf("v%d = vt", i)))
		g.ops = append(g.ops, func(v []int64, h *int64) bool {
			*h = mulStageWrap16(*h*3+mulStageWrap16(v[j]+k, true), true)
			return false
		})
	case c == 9:
		g.lines = append(g.lines, g.indent(fmt.Sprintf("mix(v%d)", i)))
		g.ops = append(g.ops, func(v []int64, h *int64) bool {
			*h = mulStageWrap16(*h*3+v[i], true)
			return false
		})
	default: // early exit from the function (inside the loop)
		kk := int64(g.r.Intn(64))
		g.lines = append(g.lines, g.indent(fmt.Sprintf("if (u16(v%d) & 63) == %d {", i, kk)),
			g.indent("    return"), g.indent("}"))
		g.ops = append(g.ops, func(v []int64, h *int64) bool { return v[i]&63 == kk })
	}
}

func TestEZ80LoopStateAcrossCalls(t *testing.T) {
	seeds := 24
	if s, err := strconv.Atoi(os.Getenv("MZ_LOOPCALL_SEEDS")); err == nil && s > 0 {
		seeds = s
	}
	for seed := 0; seed < seeds; seed++ {
		r := rand.New(rand.NewSource(int64(seed)*7907 + 11))
		var src strings.Builder
		// mix writes every register pair and both index registers.
		src.WriteString(`global h: i16 = 0
global ring: [i16; 3]
fun mix(x: i16) -> void {
    var a: i16 = ring[0]
    var b: i16 = ring[1]
    var c: i16 = ring[2]
    var d: i16 = x xor 85
    var e: i16 = a + b
    var f: i16 = c - d
    ring[0] = b
    ring[1] = c + e - e
    ring[2] = f + d
    h = h * 3 + x
}
`)
		for fn := 0; fn < 10; fn++ {
			g := &loopCallGen{r: r, nv: 2 + r.Intn(9), depth: 2, rot: fn%2 == 1}
			fmt.Fprintf(&src, "fun g%d(p0: i16, p1: i16, n: u8) -> void {\n", fn)
			if g.rot {
				src.WriteString("    var vt: i16 = 0\n")
			}
			init := make([]func(p []int64) int64, g.nv)
			for j := 0; j < g.nv; j++ {
				pa, k := r.Intn(2), int64(r.Intn(400)-200)
				fmt.Fprintf(&src, "    var v%d: i16 = p%d + (%d as i16)\n", j, pa, k)
				init[j] = func(p []int64) int64 { return mulStageWrap16(p[pa]+k, true) }
			}
			nested := r.Intn(3) == 0
			inner := 1 + r.Intn(3)
			src.WriteString("    var i: u8 = 0\n    while i < n {\n")
			if nested {
				g.depth = 3
				src.WriteString("        var j: u8 = 0\n        while j < " + strconv.Itoa(inner) + " {\n")
			}
			g.block(2 + r.Intn(5))
			for _, l := range g.lines {
				src.WriteString(l + "\n")
			}
			if nested {
				src.WriteString("            j = j + 1\n        }\n")
			}
			src.WriteString("        i = i + 1\n    }\n")
			var sum []string
			for j := 0; j < g.nv; j++ {
				sum = append(sum, fmt.Sprintf("v%d", j))
			}
			fmt.Fprintf(&src, "    mix(%s)\n}\n", strings.Join(sum, " + "))
			fmt.Fprintf(&src, "fun f%d(p0: i16, p1: i16, n: u8) -> i16 {\n    h = 0\n    g%d(p0, p1, n)\n    return h\n}\n", fn, fn)
			for a := 0; a < 4; a++ {
				p := []int64{int64(r.Intn(65536) - 32768), int64(r.Intn(400) - 200)}
				n := int64(r.Intn(7))
				v := make([]int64, g.nv)
				for j := range v {
					v[j] = init[j](p)
				}
				var hv int64
				exited := false
			outer:
				for i := int64(0); i < n; i++ {
					reps := 1
					if nested {
						reps = inner
					}
					for rep := 0; rep < reps; rep++ {
						for _, op := range g.ops {
							if op(v, &hv) {
								exited = true
								break outer
							}
						}
					}
				}
				if !exited {
					var s int64
					for _, x := range v {
						s += x
					}
					hv = mulStageWrap16(hv*3+mulStageWrap16(s, true), true)
				}
				fmt.Fprintf(&src, "assert f%d(%d, %d, %d) == %d\n", fn, p[0], p[1], n, hv)
			}
		}
		if dir := os.Getenv("MZ_LOOPCALL_DUMP"); dir != "" {
			if err := os.WriteFile(fmt.Sprintf("%s/loopcall%d.nanz", dir, seed), []byte(src.String()), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		t.Run(fmt.Sprintf("seed%d", seed), func(t *testing.T) {
			runEZ80Native(t, fmt.Sprintf("loopcall%d.nanz", seed), src.String())
		})
	}
}

// A block parameter stored to a loop-carried cell and also passed on by the
// block's jump: store sinking must not place another store of the cell at
// the end of that block, because the parameter may be kept in the cell
// itself (foldSpilledTemps) and the jump would then read the new value.
// Wrong code from #384 (seed 33 of the exchange shapes above); the branch is
// not taken for the first input.
func TestEZ80StoreSinkTiedValueLiveAtEdge(t *testing.T) {
	runEZ80Native(t, "store_sink_tied_live.nanz", `global h: i16 = 0
global ring: [i16; 3]
fun mix(x: i16) -> void {
    var a: i16 = ring[0]
    var b: i16 = ring[1]
    var c: i16 = ring[2]
    var d: i16 = x xor 85
    var e: i16 = a + b
    var f: i16 = c - d
    ring[0] = b
    ring[1] = c + e - e
    ring[2] = f + d
    h = h * 3 + x
}
fun g1(p0: i16, p1: i16, n: u8) -> void {
    var vt: i16 = 0
    var v0: i16 = p0 + (-100 as i16)
    var v1: i16 = p0 + (-160 as i16)
    var v2: i16 = p0 + (86 as i16)
    var v3: i16 = p1 + (-56 as i16)
    var v4: i16 = p0 + (-29 as i16)
    var v5: i16 = p1 + (156 as i16)
    var v6: i16 = p0 + (190 as i16)
    var v7: i16 = p0 + (129 as i16)
    var v8: i16 = p1 + (169 as i16)
    var v9: i16 = p1 + (188 as i16)
    var i: u8 = 0
    while i < n {
        if v9 == (-67 as i16) {
            v6 = vt
            v5 = v0 + (-298 as i16)
            if v9 >= (7 as i16) {
                vt = v4
                v4 = v9
                v9 = vt
                v2 = v1
                v1 = vt
            }
        }
        i = i + 1
    }
    mix(v0 + v1 + v2 + v3 + v4 + v5 + v6 + v7 + v8 + v9)
}
fun f1(p0: i16, p1: i16, n: u8) -> i16 {
    h = 0
    g1(p0, p1, n)
    return h
}
assert f1(1836, -23, 5) == 11497
assert f1(0, -255, 5) == -936
assert f1(100, -255, 3) == -336
assert f1(-500, -255, 6) == -3936
`)
}
