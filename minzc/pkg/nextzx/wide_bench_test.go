package nextzx

import "testing"

// BenchmarkRender draws whole frames of a tilemap over the ULA with Layer 2
// on: the 320 path alone (wide output off, the default), and with the wide
// output on for a 40x32 tilemap (rows doubled) and an 80x32 one (every row
// mixed twice).
func BenchmarkRender(b *testing.B) {
	for _, c := range []struct {
		name string
		wide bool
		tm   byte
	}{{"off", false, 0x80}, {"on40", true, 0x80}, {"on80", true, 0xC0}} {
		b.Run(c.name, func(b *testing.B) {
			m := New()
			m.SetNextReg(0x6B, c.tm)
			m.SetNextReg(0x69, 0x80)
			m.SetWideOutput(c.wide)
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				m.Render()
			}
		})
	}
}
