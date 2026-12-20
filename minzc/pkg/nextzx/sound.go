package nextzx

import (
	"encoding/binary"
	"io"
	"math"
)

// sound renders one frame (SampleRate/50 samples) of the three AY chips and
// the beeper, mixed, into the frame buffers that FrameAudio returns, and
// appends them to the accumulated audio when KeepAudio is on. frameT is the
// length in CPU T-states of the frame just run. PSG capture, when enabled
// on a chip, records the frame's register writes.
func (m *Machine) sound(frameT int) {
	n := SampleRate / 50
	if len(m.frameL) != n {
		m.frameL, m.frameR = make([]float64, n), make([]float64, n)
		m.chipL, m.chipR = make([]float64, n), make([]float64, n)
	}
	l, r, tl, tr := m.frameL, m.frameR, m.chipL, m.chipR
	clear(l)
	clear(r)
	ts := m.Regs[0x08]&0x02 != 0 // TurboSound enable
	for c, ay := range m.AY {
		ay.PSGEndFrame()
		ay.RenderSamples(tl, tr, n)
		if !ts && c != m.ayCur {
			// turbosound.vhd: with turbosound_en_i = 0 only the selected
			// chip's output passes; the others keep running, silent.
			// UNVERIFIED in time: the enable is sampled at the frame end.
			continue
		}
		for i := 0; i < n; i++ {
			l[i] += tl[i] / 3
			r[i] += tr[i] / 3
		}
	}
	m.beeperMix(l, r, frameT)
	if m.keepAudio {
		m.audioL = append(m.audioL, l...)
		m.audioR = append(m.audioR, r...)
	}
}

// Beeper (port $FE bits 4 and 3 on write). zxnext.vhd: port_fe_ear <=
// port_fe_reg(4), port_fe_mic <= port_fe_reg(3), and audio_mixer.vhd adds
// ear_volume 512 when EAR is 1 and mic_volume 128 when MIC is 1 to the
// TurboSound sum (each AY channel 0-255, all three chips 0-2295), both
// channels alike, unless exc_i is set: beep_spkr_excl = NextReg $06 bit 6
// ("divert BEEP only to internal speaker") and $08 bit 4 (internal speaker
// enable, hard reset 1). The MIC term is beep_mic_final = i_AUDIO_EAR xor
// (MIC and $08 bit 0 issue 2) xor MIC; UNVERIFIED: the EAR jack input
// i_AUDIO_EAR is taken as 0 (nothing connected), so MIC sounds unless the
// issue 2 keyboard bit is set.
//
// Here one AY channel at full volume is 1/3 (each chip's output in [-1, 1]
// over three channels, divided by 3 in sound), so the hardware levels map
// to 512/255/3 and 128/255/3. out records every change of the level with
// its CPU T-state in the frame; beeperMix renders the frame as the mean
// level over each sample's share of the frame (a box filter), then removes
// the DC offset with a one-pole high-pass filter (about 20 Hz) as the AY
// chips' own DC filter does, so a speaker left high is silent. A program
// that never writes a 1 to bits 3-4 adds nothing: its output is unchanged.
const (
	beepEarLevel = 512.0 / 255 / 3
	beepMicLevel = 128.0 / 255 / 3
	beepHP       = 1 - 2*math.Pi*20/SampleRate // high-pass pole
)

type beepEdge struct {
	t  int     // CPU T-state from the frame start
	lv float64 // level from t on
}

type beeperState struct {
	lv     float64    // current level (last write)
	start  float64    // level at the start of the frame being run
	edges  []beepEdge // changes in this frame (and after its end, see beeperMix)
	x, y   float64    // high-pass filter input and output of the last sample
	spkOff bool       // NextReg $08 bit 4 written 0 (internal speaker disabled)
	port   byte       // last value written to port $FE
	n      uint64     // level changes so far (BeeperEdges)
}

// beeperWrite handles a port $FE write.
func (m *Machine) beeperWrite(v byte) {
	b := &m.beep
	if m.unm != nil && (v^b.port)&0x18 != 0 {
		m.unm.beepBits++ // bits 3-4 changed, whether or not the mix hears it
	}
	b.port = v
	lv := 0.0
	if m.Regs[0x06]&0x40 == 0 || b.spkOff { // exc_i = 0
		if v&0x10 != 0 {
			lv += beepEarLevel
		}
		if v&0x08 != 0 && m.Regs[0x08]&1 == 0 {
			lv += beepMicLevel
		}
	}
	if lv == b.lv {
		return
	}
	b.lv = lv
	b.n++
	b.edges = append(b.edges, beepEdge{m.CPU.Tstates, lv})
}

// BeeperEdges returns how many times the beeper level has changed.
func (m *Machine) BeeperEdges() uint64 { return m.beep.n }

// beeperMix adds the beeper to the frame's samples l, r (frameT CPU
// T-states long). Changes recorded at or after frameT (an instruction that
// ended past the frame end) move to the next frame.
func (m *Machine) beeperMix(l, r []float64, frameT int) {
	b := &m.beep
	if len(b.edges) == 0 && b.start == 0 && b.x == 0 && b.y == 0 {
		return
	}
	n := len(l)
	lv, e := b.start, 0
	step := float64(frameT) / float64(n)
	for i := 0; i < n; i++ {
		t0, t1 := float64(i)*step, float64(i+1)*step
		acc, t := 0.0, t0
		for e < len(b.edges) && float64(b.edges[e].t) < t1 {
			if et := float64(b.edges[e].t); et > t {
				acc += lv * (et - t)
				t = et
			}
			lv = b.edges[e].lv
			e++
		}
		acc += lv * (t1 - t)
		x := acc / step
		y := x - b.x + beepHP*b.y
		if x == 0 && math.Abs(y) < 1e-9 {
			y = 0
		}
		b.x, b.y = x, y
		l[i] += y
		r[i] += y
	}
	rest := b.edges[:0]
	for _, ed := range b.edges[e:] {
		rest = append(rest, beepEdge{ed.t - frameT, ed.lv})
	}
	b.edges, b.start = rest, lv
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
