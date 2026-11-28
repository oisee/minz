package ez80emu

import (
	"os"
	"testing"
)

// TestDecodeTableGolden keeps testdata/decode_table.txt (the reviewable
// decode table) in sync with the code. Regenerate with EZ80_UPDATE=1.
func TestDecodeTableGolden(t *testing.T) {
	got := DecodeTable()
	const path = "testdata/decode_table.txt"
	if os.Getenv("EZ80_UPDATE") != "" {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Fatalf("%s is stale; regenerate with EZ80_UPDATE=1 go test ./pkg/ez80emu -run TestDecodeTableGolden", path)
	}
}

// TestDecodeTableCitations checks that every entry cites a UM0077 page title
// that exists in the manual's instruction-set chapter.
func TestDecodeTableCitations(t *testing.T) {
	for _, pg := range []*[256]*op{&pageMain, &pageCB, &pageED, &pageIdx, &pageIdxCB} {
		for code, o := range pg {
			if o == nil {
				continue
			}
			if _, ok := umPages[o.um]; !ok {
				t.Errorf("%02X %s: UM0077 title %q not found", code, o.mn, o.um)
			}
		}
	}
}
