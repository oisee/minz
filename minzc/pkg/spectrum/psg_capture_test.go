package spectrum

import (
	"bytes"
	"testing"
)

// TestPSGCaptureLongWaitUsesFENConvention: in a PSG1 file "0xFE n" waits
// 4*n frames and 0xFF one frame. A long silence must be written that way;
// the capture used to write 0xFE followed by a 4-byte frame count.
func TestPSGCaptureLongWaitUsesFENConvention(t *testing.T) {
	for _, tc := range []struct {
		silent int
		want   []byte
	}{
		{3, []byte{0xFF, 0xFF, 0xFF}},
		{4, []byte{0xFE, 0x01}},
		{10, []byte{0xFE, 0x02, 0xFF, 0xFF}},
		{1021, []byte{0xFE, 0xFF, 0xFF}},                   // 4*255 + 1
		{1030, []byte{0xFE, 0xFF, 0xFE, 0x02, 0xFF, 0xFF}}, // 4*255 + 4*2 + 2
	} {
		ay := NewAYChip(false, 1773400, 44100)
		ay.SetPSGAutoCapture(true)
		ay.WriteRegister(7, 0x38)
		ay.PSGEndFrame() // frame with data
		for i := 0; i < tc.silent; i++ {
			ay.PSGEndFrame()
		}
		ay.WriteRegister(8, 0x0F)
		data := ay.PSGStop()
		body := data[16:]
		want := append([]byte{7, 0x38, 0xFF}, tc.want...)
		want = append(want, 8, 0x0F, 0xFF, 0xFD)
		if !bytes.Equal(body, want) {
			t.Errorf("%d silent frames: got % X, want % X", tc.silent, body, want)
		}
		if got := psgFrames(body); got != 1+tc.silent+1 {
			t.Errorf("%d silent frames: stream plays %d frames, want %d", tc.silent, got, tc.silent+2)
		}
	}
}

// psgFrames counts the frames a PSG1 body plays, read the way PSG players
// read it.
func psgFrames(b []byte) int {
	frames := 0
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case 0xFD:
			return frames
		case 0xFF:
			frames++
		case 0xFE:
			i++
			frames += 4 * int(b[i])
		default:
			i++ // register, value
		}
	}
	return frames
}
