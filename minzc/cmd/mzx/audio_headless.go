//go:build mzx_headless

package main

import (
	"encoding/binary"
	"math"
	"os"

	"github.com/minz/minzc/pkg/spectrum"
)

// headlessAudio accumulates the AY output of a headless run for --wav.
type headlessAudio struct {
	l, r []float64
}

// drain moves the samples every chip rendered this frame into the buffer,
// mixing the chips (each chip's output is divided by the number of chips).
func (a *headlessAudio) drain(chips []*spectrum.AYChip) {
	n, k := 0, 0
	for _, ay := range chips {
		if ay != nil {
			k++
			if v := ay.Available(); n == 0 || v < n {
				n = v
			}
		}
	}
	if n == 0 {
		return
	}
	l := make([]float64, n)
	r := make([]float64, n)
	tl := make([]float64, n)
	tr := make([]float64, n)
	for _, ay := range chips {
		if ay == nil {
			continue
		}
		got := ay.ReadFrameSamples(tl, tr)
		for i := 0; i < got; i++ {
			l[i] += tl[i] / float64(k)
			r[i] += tr[i] / float64(k)
		}
	}
	a.l = append(a.l, l...)
	a.r = append(a.r, r...)
}

// drainAY discards rendered samples so the chips' ring buffers do not fill.
func drainAY(chips []*spectrum.AYChip) {
	var buf [2048]float64
	for _, ay := range chips {
		for ay != nil && ay.Available() > 0 {
			if ay.ReadFrameSamples(buf[:1024], buf[1024:]) == 0 {
				break
			}
		}
	}
}

// writeWAV writes 16-bit stereo PCM at the beeper sample rate, normalised so
// the peak is at 90% of full scale.
func (a *headlessAudio) writeWAV(path string) error {
	peak := 1e-9
	for i := range a.l {
		peak = math.Max(peak, math.Max(math.Abs(a.l[i]), math.Abs(a.r[i])))
	}
	g := 0.9 * 32767 / peak
	n := len(a.l)
	rate := uint32(spectrum.BeeperSampleRate)
	b := make([]byte, 44+n*4)
	copy(b[0:], "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+n*4))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 2)
	binary.LittleEndian.PutUint32(b[24:], rate)
	binary.LittleEndian.PutUint32(b[28:], rate*4)
	binary.LittleEndian.PutUint16(b[32:], 4)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(n*4))
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(b[44+i*4:], uint16(int16(a.l[i]*g)))
		binary.LittleEndian.PutUint16(b[46+i*4:], uint16(int16(a.r[i]*g)))
	}
	return os.WriteFile(path, b, 0o644)
}
