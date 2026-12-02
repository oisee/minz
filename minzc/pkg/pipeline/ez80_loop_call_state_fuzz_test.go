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
// MZ_LOOPCALL_SEEDS=N runs N seeds (default 6).

type loopCallGen struct {
	r     *rand.Rand
	nv    int
	lines []string
	ops   []func(v []int64, h *int64) bool // true: early exit of the loop
	depth int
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
	switch c := g.r.Intn(9); {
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
	default: // early exit from the function (inside the loop)
		kk := int64(g.r.Intn(64))
		g.lines = append(g.lines, g.indent(fmt.Sprintf("if (u16(v%d) & 63) == %d {", i, kk)),
			g.indent("    return"), g.indent("}"))
		g.ops = append(g.ops, func(v []int64, h *int64) bool { return v[i]&63 == kk })
	}
}

func TestEZ80LoopStateAcrossCalls(t *testing.T) {
	seeds := 6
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
			g := &loopCallGen{r: r, nv: 2 + r.Intn(9), depth: 2}
			fmt.Fprintf(&src, "fun g%d(p0: i16, p1: i16, n: u8) -> void {\n", fn)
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
