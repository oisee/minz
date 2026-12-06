package wcet

import "strings"

// Annotate inserts each function's "; cost:" line directly under its
// "; fun NAME(" header. Comment lines only: the assembled bytes do not change.
func Annotate(asm string, r *Report) string {
	costs := map[string]string{}
	for _, f := range r.Functions {
		costs[f.Name] = f.Comment()
	}
	lines := strings.SplitAfter(asm, "\n")
	var b strings.Builder
	b.Grow(len(asm) + 32*len(costs))
	for _, line := range lines {
		b.WriteString(line)
		if !strings.HasPrefix(line, "; fun ") {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(line, "; fun "), "(")
		if c, ok := costs[strings.TrimSpace(name)]; ok {
			if !strings.HasSuffix(line, "\n") {
				b.WriteString("\n")
			}
			b.WriteString(c + "\n")
		}
	}
	return b.String()
}
