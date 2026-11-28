package ez80emu

import (
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
)

// TestVectorDiag groups vector differences by page/opcode/fields (debug aid;
// set EZ80_DIAG=1, optionally EZ80_DIAG_FILTER=<id prefix>).
func TestVectorDiag(t *testing.T) {
	if os.Getenv("EZ80_DIAG") == "" {
		t.Skip("EZ80_DIAG not set")
	}
	filter := os.Getenv("EZ80_DIAG_FILTER")
	vecs := loadVectors(t, "testdata/vectors.jsonl.gz")
	groups := map[string][]string{}
	for i := range vecs {
		v := &vecs[i]
		if filter != "" && !strings.HasPrefix(v.In.ID, filter) {
			continue
		}
		ours, trapped := runVector(&v.In)
		d := diffFields(&ours, &v.Out)
		if v.Out.Err != "" {
			d = append(d, "referr")
		}
		if len(d) == 0 {
			continue
		}
		if classify(&v.In, &ours, &v.Out, trapped, d) != "" {
			continue
		}
		key := fmt.Sprintf("%s/%02X trap=%v %v", v.In.Page, v.In.Op, trapped, d)
		if v.In.Page == "directed" {
			key = fmt.Sprintf("directed %s %v", v.In.Notes, d)
		}
		groups[key] = append(groups[key], fmt.Sprintf("%s\n      ours %s\n      ref  %s", v.In.ID, brief(&ours), brief(&v.Out)))
	}
	keys := make([]string, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Printf("%-60s %d\n    %s\n", k, len(groups[k]), groups[k][0])
	}
	fmt.Printf("groups: %d\n", len(keys))
}
