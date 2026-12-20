package wcet

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/minz/minzc/pkg/z80effects"
)

// delayMarker matches the comment that the delay(N) builtin leaves in the
// assembly: "; @delay N [position]".
var delayMarker = regexp.MustCompile(`^\s*; @delay (\d+)(?: (\S+))?\s*$`)

// HasDelays reports whether source holds delay(N) markers.
func HasDelays(source string) bool {
	for _, line := range strings.Split(source, "\n") {
		if delayMarker.MatchString(line) {
			return true
		}
	}
	return false
}

// ExpandDelays replaces each delay(N) marker of source (the text p was
// assembled from) by fillers of exactly N T-states (Filler) that change no
// register or flag live at that point. retLive gives, per function, what is
// live after its RET. Liveness and known flags are those of the next
// instruction; fillers of one marker change nothing another marker relies
// on, so all are expanded from one analysis.
func ExpandDelays(p *Program, source string, retLive func(name string) z80effects.Registers) ([]ExactEdit, error) {
	a := newAnalyzer(p, Facts{FlagPrune: true})
	byLine := make([]*Node, 0, len(p.Nodes))
	for _, n := range p.Nodes {
		byLine = append(byLine, n)
	}
	sort.Slice(byLine, func(i, j int) bool { return byLine[i].Line < byLine[j].Line })
	var edits []ExactEdit
	var errs []string
	for i, line := range strings.Split(source, "\n") {
		m := delayMarker.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		t, _ := strconv.ParseInt(m[1], 10, 64)
		where := m[2]
		if where == "" {
			where = fmt.Sprintf("line %d", i+1)
		}
		k := sort.Search(len(byLine), func(j int) bool { return byLine[j].Line > i+1 })
		if k == len(byLine) || byLine[k].Owner == nil {
			errs = append(errs, fmt.Sprintf("%s: delay(%d): no instruction follows it in its function", where, t))
			continue
		}
		next := byLine[k]
		f := next.Owner
		ctx := FillContext{Live: allRegisters}
		if live, ok := a.liveIn(f, retLive(f.Name))[next.PC]; ok {
			ctx.Live = live
		}
		if s, ok := a.flagsIn(f)[next.PC]; ok {
			ctx.KnownMask, ctx.KnownVal = s.mask, s.val
		}
		text, err := Filler(t, ctx)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: delay(%d): %v", where, t, err))
			continue
		}
		edits = append(edits, ExactEdit{Line: i + 1, Replace: append([]string{fmt.Sprintf("; delay(%d): %d T", t, t)}, text...)})
	}
	if len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "\n"))
	}
	return edits, nil
}
