package mzxmobile

import (
	"encoding/binary"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinFrameAndPicture(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	e.RunFrames(50)
	if got := e.FramesRun(); got != 50 {
		t.Fatalf("FramesRun = %d, want 50", got)
	}
	w, h := e.FrameWidth(), e.FrameHeight()
	if w != 320 || h != 256 {
		t.Fatalf("frame %dx%d, want 320x256", w, h)
	}
	fb := make([]byte, w*h*4)
	if n := e.CopyFrameRGBA(fb); n != len(fb) {
		t.Fatalf("CopyFrameRGBA copied %d, want %d", n, len(fb))
	}
	colours := map[[3]byte]bool{}
	nonBlack := 0
	for i := 0; i < len(fb); i += 4 {
		c := [3]byte{fb[i], fb[i+1], fb[i+2]}
		colours[c] = true
		if c != [3]byte{} {
			nonBlack++
		}
		if fb[i+3] != 255 {
			t.Fatalf("pixel %d alpha %d", i/4, fb[i+3])
		}
	}
	if nonBlack < len(fb)/4/4 || len(colours) < 8 {
		t.Fatalf("frame looks empty: %d non-black pixels, %d colours", nonBlack, len(colours))
	}
	if got := e.FrameRGBA(); string(got) != string(fb) {
		t.Fatal("FrameRGBA differs from CopyFrameRGBA")
	}
	if e.Program() != "builtin" {
		t.Fatalf("Program = %q", e.Program())
	}
}

func TestAudioBytesPerFrameAndTone(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	const n = 10
	e.RunFrames(n)
	if got, want := e.AudioBuffered(), n*BytesPerAudioFrame; got != want {
		t.Fatalf("AudioBuffered = %d, want %d", got, want)
	}
	if BytesPerAudioFrame != 44100/50*4 {
		t.Fatalf("BytesPerAudioFrame = %d", BytesPerAudioFrame)
	}
	buf := make([]byte, 1<<20)
	got := e.ReadAudio(buf)
	if got != n*BytesPerAudioFrame {
		t.Fatalf("ReadAudio = %d, want %d", got, n*BytesPerAudioFrame)
	}
	if e.AudioBuffered() != 0 || e.ReadAudio(buf) != 0 {
		t.Fatal("audio not drained")
	}
	// the beeper tone: non-silent, both signs, left == right
	peak, pos, neg := 0, 0, 0
	for i := 0; i+3 < got; i += 4 {
		l := int(int16(binary.LittleEndian.Uint16(buf[i:])))
		r := int(int16(binary.LittleEndian.Uint16(buf[i+2:])))
		if l != r {
			t.Fatalf("sample %d: L %d != R %d", i/4, l, r)
		}
		peak = max(peak, l, -l)
		if l > 1000 {
			pos++
		} else if l < -1000 {
			neg++
		}
	}
	if peak < 5000 || pos == 0 || neg == 0 {
		t.Fatalf("no tone: peak %d, %d positive, %d negative samples", peak, pos, neg)
	}
}

func TestTakeAudio(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	e.RunFrames(4)
	if b := e.TakeAudio(1003); len(b) != 1000 {
		t.Fatalf("TakeAudio(1003) = %d bytes, want 1000", len(b))
	}
	if b := e.TakeAudio(0); len(b) != 4*BytesPerAudioFrame-1000 {
		t.Fatalf("TakeAudio(0) = %d bytes", len(b))
	}
	if b := e.TakeAudio(0); len(b) != 0 {
		t.Fatalf("drained TakeAudio = %d bytes", len(b))
	}
}

func TestAudioBoundedAndPartialReads(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	e.RunFrames(AudioBufferFrames + 40)
	if got, want := e.AudioBuffered(), AudioBufferFrames*BytesPerAudioFrame; got != want {
		t.Fatalf("AudioBuffered = %d, want cap %d", got, want)
	}
	// the kept audio is the newest: the last frame's samples end the ring
	all := make([]byte, AudioBufferFrames*BytesPerAudioFrame)
	small := make([]byte, 1001) // odd size: reads round down to whole samples
	var got []byte
	for {
		k := e.ReadAudio(small)
		if k%4 != 0 {
			t.Fatalf("ReadAudio returned %d, not a multiple of 4", k)
		}
		if k == 0 {
			break
		}
		got = append(got, small[:k]...)
	}
	if len(got) != len(all) {
		t.Fatalf("drained %d bytes, want %d", len(got), len(all))
	}
	e.mu.Lock()
	l, r := e.m.FrameAudio()
	e.mu.Unlock()
	last := make([]byte, 0, BytesPerAudioFrame)
	for i := range l {
		last = binary.LittleEndian.AppendUint16(last, uint16(pcm(l[i])))
		last = binary.LittleEndian.AppendUint16(last, uint16(pcm(r[i])))
	}
	if string(got[len(got)-BytesPerAudioFrame:]) != string(last) {
		t.Fatal("ring does not end with the last frame's audio")
	}
	// wrap-around: push and read across the ring end several times
	for i := 0; i < 7; i++ {
		e.RunFrames(3)
		if k := e.ReadAudio(all); k != 3*BytesPerAudioFrame {
			t.Fatalf("round %d: ReadAudio = %d", i, k)
		}
	}
}

func pcm(v float64) int16 {
	v *= audioGain
	switch {
	case v >= 32767:
		return 32767
	case v <= -32768:
		return -32768
	}
	return int16(v)
}

// settle is enough frames for the built-in program to fill the screen
// (about 3.4 frames) and reach its main loop.
const settle = 6

func TestKeyboardVisibleToProgram(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	e.RunFrames(settle)
	if v := e.Peek(BuiltinKeyAddr); v&0x1F != 0x1F {
		t.Fatalf("no key down: key byte %02X", v)
	}
	e.SetKey(1, 2, true) // D: half-row 1, bit 2
	e.RunFrame()
	if v := e.Peek(BuiltinKeyAddr); v&0x1F != 0x1F&^4 {
		t.Fatalf("D down: key byte %02X, want bit 2 clear", v)
	}
	e.SetKey(7, 0, true) // SPACE: bit 0
	e.RunFrame()
	if v := e.Peek(BuiltinKeyAddr); v&0x1F != 0x1F&^5 {
		t.Fatalf("D+SPACE down: key byte %02X", v)
	}
	e.ReleaseKeys()
	e.RunFrame()
	if v := e.Peek(BuiltinKeyAddr); v&0x1F != 0x1F {
		t.Fatalf("released: key byte %02X", v)
	}
	e.SetExtendedKeys(ExtLeft) // CAPS SHIFT + 5
	e.RunFrame()
	if v := e.Peek(BuiltinKeyAddr); v&0x1F == 0x1F {
		t.Fatalf("extended key not seen: %02X", v)
	}
	e.SetKey(9, 0, true) // ignored
	e.SetKey(0, -1, true)
}

func TestDebugReads(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	e.RunFrames(settle)
	r := e.Registers()
	if r.PC < 0x801D || r.PC > 0x8033 || r.SP != 0xBFFE || r.Iff1 != 0 || r.SpeedMul != 1 {
		t.Fatalf("registers %+v", *r)
	}
	if r.Mmu2 != 10 || r.Mmu4 != 4 {
		t.Fatalf("MMU %+v", *r)
	}
	mem := e.ReadMemory(BuiltinOrigin, len(builtinProgram))
	if string(mem) != string(builtinProgram) {
		t.Fatalf("ReadMemory = % X", mem)
	}
	if len(e.ReadMemory(0xFFFF, 2)) != 2 || len(e.ReadMemory(0, -5)) != 0 {
		t.Fatal("ReadMemory bounds")
	}
	d := e.Disassemble(BuiltinOrigin, 3)
	lines := strings.Split(strings.TrimSpace(d), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], "DI") || !strings.HasPrefix(lines[1], "8001") ||
		!strings.Contains(lines[2], "LD HL") {
		t.Fatalf("Disassemble:\n%s", d)
	}
	// the loop as documented in builtin.go
	if d := e.Disassemble(0x8032, 1); !strings.Contains(d, "801D") {
		t.Fatalf("JR target: %s", d)
	}
	if e.NextReg(0x50+2) != 10 {
		t.Fatalf("NextReg MMU2 = %d", e.NextReg(0x52))
	}
	if s := e.RegistersText(); !strings.HasPrefix(s, "PC=80") {
		t.Fatalf("RegistersText %q", s)
	}
	if hz := e.FrameRateHz(); hz < 49 || hz > 50 {
		t.Fatalf("FrameRateHz %v", hz)
	}
}

func TestResetAndLoadErrors(t *testing.T) {
	e := NewNext()
	if err := e.LoadFile("x.tap", []byte{1}); err == nil {
		t.Fatal("unsupported extension accepted")
	}
	if err := e.LoadFile("noext", []byte{1}); err == nil {
		t.Fatal("missing extension accepted")
	}
	if err := e.LoadFile("bad.nex", []byte("junk")); err == nil {
		t.Fatal("bad nex accepted")
	}
	if err := e.LoadFile("bad.SNA", make([]byte, 10)); err == nil {
		t.Fatal("short sna accepted")
	}
	if err := e.LoadROM(make([]byte, 100)); err == nil {
		t.Fatal("short rom accepted")
	}
	if err := e.Reset(); err != nil {
		t.Fatal(err)
	}
	e.LoadBuiltinTest()
	e.RunFrames(5)
	e.SetKey(0, 1, true)
	if err := e.Reset(); err != nil {
		t.Fatal(err)
	}
	if e.FramesRun() != 0 || e.AudioBuffered() != 0 || e.Program() != "builtin" {
		t.Fatalf("after Reset: frames %d audio %d program %q", e.FramesRun(), e.AudioBuffered(), e.Program())
	}
	e.RunFrames(settle)
	if v := e.Peek(BuiltinKeyAddr); v&0x1F != 0x1F {
		t.Fatalf("key survived Reset: %02X", v)
	}
	// a failed load keeps the running program
	_ = e.LoadFile("bad.nex", []byte("junk"))
	if e.Program() != "builtin" || e.FramesRun() != settle {
		t.Fatal("failed load replaced the machine")
	}
	if !strings.HasPrefix(e.Model(), "Next vga50") {
		t.Fatalf("Model %q", e.Model())
	}
}

// A minimal .sna (48K layout, loaded as .snx): PC from the stack.
func TestLoadSNA(t *testing.T) {
	b := make([]byte, 27+3*0x4000)
	sp := uint16(0xBFF0)
	binary.LittleEndian.PutUint16(b[23:], sp)
	b[25] = 1 // IM 1
	// the program at $8000: JR $ (a tight loop); PC $8000 on the stack
	b[27+0x4000] = 0x18
	b[27+0x4000+1] = 0xFE
	binary.LittleEndian.PutUint16(b[27+int(sp)-0x4000:], 0x8000)
	e := NewNext()
	if err := e.LoadFile("t.sna", b); err != nil {
		t.Fatal(err)
	}
	e.RunFrame()
	if r := e.Registers(); r.PC != 0x8000 {
		t.Fatalf("PC %04X", r.PC)
	}
	if e.Program() != "snx" {
		t.Fatalf("Program %q", e.Program())
	}
}

func BenchmarkRunFrameBuiltin(b *testing.B) {
	e := NewNext()
	e.LoadBuiltinTest()
	for b.Loop() {
		e.RunFrame()
	}
}

func BenchmarkCopyFrameRGBA(b *testing.B) {
	e := NewNext()
	e.LoadBuiltinTest()
	e.RunFrame()
	dst := make([]byte, e.FrameWidth()*e.FrameHeight()*4)
	for b.Loop() {
		e.CopyFrameRGBA(dst)
	}
}

func TestBootSDCardMissingImage(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	if err := e.BootSDCard(filepath.Join(t.TempDir(), "none.img")); err == nil {
		t.Fatal("a missing card image booted")
	}
	if e.Program() != "builtin" {
		t.Fatalf("the running program changed: %q", e.Program())
	}
}

func TestWideFrame(t *testing.T) {
	e := NewNext()
	e.LoadBuiltinTest()
	if e.WideFrameWidth() != 640 {
		t.Fatalf("WideFrameWidth = %d", e.WideFrameWidth())
	}
	e.SetWideOutput(true)
	e.RunFrame()
	if e.WideActive() {
		t.Fatal("WideActive with no 640-wide source")
	}
	w, h := e.WideFrameWidth(), e.FrameHeight()
	wide := make([]byte, w*h*4)
	if n := e.CopyWideFrame(wide); n != len(wide) {
		t.Fatalf("CopyWideFrame copied %d, want %d", n, len(wide))
	}
	fb := e.FrameRGBA()
	for i := 0; i < len(fb); i += 4 {
		for _, o := range []int{2 * i, 2*i + 4} {
			if string(wide[o:o+4]) != string(fb[i:i+4]) {
				t.Fatalf("pixel %d: not doubled", i/4)
			}
		}
	}
	// an 80x32 text tilemap with map and glyphs in bank 7: glyph 0 = %10101010
	p := e.m.Page(14)
	for i := 0; i < 8; i++ {
		p[i] = 0xAA
	}
	e.m.SetNextReg(0x6F, 0x80) // tile definitions: bank 7, offset 0
	e.m.SetNextReg(0x6E, 0x81) // map: bank 7, offset $100 (zeros: tile 0, attribute 0)
	e.m.SetNextReg(0x6B, 0xC9) // on, 80x32, text mode, on top
	e.RunFrame()
	if !e.WideActive() {
		t.Fatal("WideActive false with an 80x32 tilemap")
	}
	wide = e.WideFrameRGBA()
	o := (100*w + 64) * 4
	if string(wide[o:o+4]) == string(wide[o+4:o+8]) {
		t.Fatal("the two half-pixels of a %10 glyph pair are equal")
	}
	if err := e.Reset(); err != nil {
		t.Fatal(err)
	}
	if !e.m.WideOutput() {
		t.Fatal("Reset lost the wide output setting")
	}
	e.SetWideOutput(false)
	e.RunFrame()
	if e.WideActive() {
		t.Fatal("WideActive with the wide output off")
	}
}
