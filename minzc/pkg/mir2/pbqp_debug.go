package mir2

import (
	"fmt"
	"os"
	"slices"
	"strings"
)

// pbqpDebugFunc names a function whose PBQP cost vectors and result are
// printed to stderr (MZ_PBQP_DEBUG=name), for allocation investigations.
var pbqpDebugFunc = os.Getenv("MZ_PBQP_DEBUG")

func pbqpDebugDump(f *Func, states map[Reg]*regState, locs []PhysLoc, result *AllocResult) {
	fmt.Fprintf(os.Stderr, "== pbqp %s\n", f.Name)
	regs := slices.Sorted(func(yield func(Reg) bool) {
		for r := range states {
			if !yield(r) {
				return
			}
		}
	})
	for _, r := range regs {
		st := states[r]
		var parts []string
		for i, c := range st.costs {
			if c < InfCost {
				parts = append(parts, fmt.Sprintf("%s=%d", locs[i].Name, c))
			}
		}
		fmt.Fprintf(os.Stderr, "  r%d %v cls=%v -> %s  [%s]\n", r, st.info.Ty, st.info.Cls, physName(result.Locs[r]), strings.Join(parts, " "))
	}
}
