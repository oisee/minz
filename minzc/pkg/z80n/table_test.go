package z80n

import "testing"

func TestTableShape(t *testing.T) {
	if len(Table) != 29 {
		t.Fatalf("table has %d rows, want 29", len(Table))
	}
	seen := map[byte]bool{}
	for _, in := range Table {
		if seen[in.Opcode] {
			t.Errorf("duplicate opcode ED %02X", in.Opcode)
		}
		seen[in.Opcode] = true
		if len(in.Flags) != 6 {
			t.Errorf("%s: flags %q want 6 characters", in.Mnemonic, in.Flags)
		}
		if Lookup(in.Opcode) == nil || Lookup(in.Opcode).Mnemonic != in.Mnemonic {
			t.Errorf("%s: lookup mismatch", in.Mnemonic)
		}
		if (in.TLast != 0) != (in.Opcode == 0xB4 || in.Opcode == 0xB7 || in.Opcode == 0xBC) {
			t.Errorf("%s: TLast only on repeating forms", in.Mnemonic)
		}
	}
	if Lookup(0x8A).Size() != 4 || Lookup(0x27).Size() != 3 || Lookup(0x92).Size() != 3 || Lookup(0x91).Size() != 4 || Lookup(0x30).Size() != 2 {
		t.Fatal("sizes")
	}
	if Lookup(0xA0) != nil {
		t.Fatal("LDI is a Z80 instruction, not Z80N")
	}
}
