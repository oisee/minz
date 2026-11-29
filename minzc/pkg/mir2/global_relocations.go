package mir2

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// VerifyGlobalRelocations validates the layout and symbolic initializer ABI.
func VerifyGlobalRelocations(m *Module) error {
	if err := VerifyGlobalInitializers(m); err != nil {
		return err
	}
	symbols := map[string]bool{}
	for _, g := range m.Globals {
		symbols[g.Name] = true
	}
	for _, f := range m.Funcs {
		if f != nil {
			symbols[f.Name] = true
		}
	}
	for _, g := range m.Globals {
		if len(g.Relocs) == 0 {
			continue
		}
		if g.Ty == nil || g.Storage != StorageNormal || g.At != nil {
			return fmt.Errorf("invalid relocation storage for global %s", g.Name)
		}
		width := ByteWidth(g.Ty)
		slot := relocationBytes(m)
		used := map[int]bool{}
		for _, r := range g.Relocs {
			overlap := false
			for k := 0; k < slot; k++ {
				overlap = overlap || used[r.Offset+k]
			}
			if r.Offset < 0 || r.Offset > width-slot || overlap {
				return fmt.Errorf("invalid or overlapping relocation offset %d in %s", r.Offset, g.Name)
			}
			for k := 0; k < slot; k++ {
				used[r.Offset+k] = true
			}
			valid := symbols[r.Symbol]
			if strings.HasPrefix(r.Symbol, "@mir2.str.") {
				i, err := strconv.Atoi(strings.TrimPrefix(r.Symbol, "@mir2.str."))
				valid = err == nil && i >= 0 && i < m.Strings.Len()
			}
			if r.Symbol == "" || !valid {
				return fmt.Errorf("unknown relocation symbol %q in %s", r.Symbol, g.Name)
			}
		}
	}
	return nil
}

// relocationBytes is the width of an address in static data: the module's
// pointer width (2 bytes on the Z80, 3 for the eZ80 ADL pointer ABI).
func relocationBytes(m *Module) int {
	return m.PointerType().Width() / 8
}

func emitRelocatedGlobalData(sb *strings.Builder, g Global, slot int) {
	data := make([]byte, ByteWidth(g.Ty))
	copy(data, g.Init)
	relocs := append([]GlobalRelocation(nil), g.Relocs...)
	sort.Slice(relocs, func(i, j int) bool { return relocs[i].Offset < relocs[j].Offset })
	start := 0
	for _, r := range relocs {
		if r.Offset > start {
			emitDBLine(sb, data[start:r.Offset])
		}
		directive := "DW"
		if slot == 3 {
			directive = "DL"
		}
		fmt.Fprintf(sb, "    %s %s%+d\n", directive, sanitizeIdent(r.Symbol), r.Addend)
		start = r.Offset + slot
	}
	if start < len(data) {
		emitDBLine(sb, data[start:])
	}
}
