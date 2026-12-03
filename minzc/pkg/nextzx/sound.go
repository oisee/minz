package nextzx

import (
	"encoding/binary"
	"io"
	"math"
)

// sound renders one frame (SampleRate/50 samples) of the three AY chips,
// mixed, into the machine's audio buffer. PSG capture, when enabled on a
// chip, records the frame's register writes.
func (m *Machine) sound() {
	n := SampleRate / 50
	l := make([]float64, n)
	r := make([]float64, n)
	tl := make([]float64, n)
	tr := make([]float64, n)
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
	buf := make([]byte, n*4)
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(buf[i*4:], uint16(int16(m.audioL[i]*k)))
		binary.LittleEndian.PutUint16(buf[i*4+2:], uint16(int16(m.audioR[i]*k)))
	}
	_, err := w.Write(buf)
	return err
}
