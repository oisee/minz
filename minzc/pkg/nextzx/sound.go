package nextzx

import (
	"encoding/binary"
	"io"
	"math"
)

// sound renders one frame (SampleRate/50 samples) of the three AY chips,
// mixed, into the frame buffers that FrameAudio returns, and appends them to
// the accumulated audio when KeepAudio is on. PSG capture, when enabled on a
// chip, records the frame's register writes.
func (m *Machine) sound() {
	n := SampleRate / 50
	if len(m.frameL) != n {
		m.frameL, m.frameR = make([]float64, n), make([]float64, n)
		m.chipL, m.chipR = make([]float64, n), make([]float64, n)
	}
	l, r, tl, tr := m.frameL, m.frameR, m.chipL, m.chipR
	clear(l)
	clear(r)
	for _, ay := range m.AY {
		ay.PSGEndFrame()
		ay.RenderSamples(tl, tr, n)
		for i := 0; i < n; i++ {
			l[i] += tl[i] / 3
			r[i] += tr[i] / 3
		}
	}
	if m.keepAudio {
		m.audioL = append(m.audioL, l...)
		m.audioR = append(m.audioR, r...)
	}
}

// FrameAudio returns the mixed stereo samples of the last frame run
// (SampleRate/50 each, nil before the first frame). The slices are reused by
// the next frame; this is how a live player drains the audio without
// KeepAudio accumulating it.
func (m *Machine) FrameAudio() (l, r []float64) { return m.frameL, m.frameR }

// AppendPCM16 appends the mixed samples l, r as interleaved 16-bit
// little-endian stereo PCM, each sample multiplied by k and clamped to the
// int16 range. WriteWAV and live playback both convert through it.
func AppendPCM16(dst []byte, l, r []float64, k float64) []byte {
	for i := range l {
		dst = binary.LittleEndian.AppendUint16(dst, uint16(pcm16(l[i]*k)))
		dst = binary.LittleEndian.AppendUint16(dst, uint16(pcm16(r[i]*k)))
	}
	return dst
}

func pcm16(v float64) int16 {
	switch {
	case v >= 32767:
		return 32767
	case v <= -32768:
		return -32768
	}
	return int16(v)
}

// KeepAudio makes the machine accumulate all rendered audio for WriteWAV.
func (m *Machine) KeepAudio(on bool) { m.keepAudio = on }

// CapturePSG starts PSG recording on every chip (first write starts it).
func (m *Machine) CapturePSG() {
	for _, ay := range m.AY {
		ay.SetPSGAutoCapture(true)
	}
}

// PSG returns the PSG file recorded for chip i (nil if it never wrote).
func (m *Machine) PSG(i int) []byte { return m.AY[i].PSGStop() }

// WriteWAV writes the accumulated audio as 16-bit stereo PCM, normalised so
// the peak sits at gain (0 < gain <= 1) of full scale.
func (m *Machine) WriteWAV(w io.Writer, gain float64) error {
	peak := 1e-9
	for i := range m.audioL {
		peak = math.Max(peak, math.Max(math.Abs(m.audioL[i]), math.Abs(m.audioR[i])))
	}
	k := gain * 32767 / peak
	n := len(m.audioL)
	hdr := make([]byte, 44)
	copy(hdr[0:], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:], uint32(36+n*4))
	copy(hdr[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(hdr[16:], 16)
	binary.LittleEndian.PutUint16(hdr[20:], 1)
	binary.LittleEndian.PutUint16(hdr[22:], 2)
	binary.LittleEndian.PutUint32(hdr[24:], SampleRate)
	binary.LittleEndian.PutUint32(hdr[28:], SampleRate*4)
	binary.LittleEndian.PutUint16(hdr[32:], 4)
	binary.LittleEndian.PutUint16(hdr[34:], 16)
	copy(hdr[36:], "data")
	binary.LittleEndian.PutUint32(hdr[40:], uint32(n*4))
	if _, err := w.Write(hdr); err != nil {
		return err
	}
	buf := AppendPCM16(make([]byte, 0, n*4), m.audioL, m.audioR, k)
	_, err := w.Write(buf)
	return err
}
