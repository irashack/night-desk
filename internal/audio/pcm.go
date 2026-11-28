package audio

import (
	"encoding/binary"
	"errors"
	"math"
)

// ParseWAV reads 16-bit PCM mono (or the first channel of stereo) from a
// RIFF/WAVE body. A data chunk whose size is unknown (streaming servers
// write 0 or 0xFFFFFFFF) runs to the end of the body.
func ParseWAV(b []byte) (samples []int16, rate int, err error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, 0, errors.New("not a WAV file")
	}
	channels, bits := 0, 0
	for p := 12; p+8 <= len(b); {
		id, size := string(b[p:p+4]), int(binary.LittleEndian.Uint32(b[p+4:p+8]))
		body := p + 8
		switch id {
		case "fmt ":
			if size < 16 || body+16 > len(b) {
				return nil, 0, errors.New("WAV: short fmt chunk")
			}
			format := binary.LittleEndian.Uint16(b[body:])
			channels = int(binary.LittleEndian.Uint16(b[body+2:]))
			rate = int(binary.LittleEndian.Uint32(b[body+4:]))
			bits = int(binary.LittleEndian.Uint16(b[body+14:]))
			if (format != 1 && format != 0xFFFE) || bits != 16 || channels < 1 || channels > 2 || rate < 8000 || rate > 96000 {
				return nil, 0, errors.New("WAV: need 16-bit PCM, mono or stereo")
			}
		case "data":
			if channels == 0 {
				return nil, 0, errors.New("WAV: data before fmt")
			}
			end := body + size
			if size == 0 || size == 0xFFFFFFFF || end > len(b) || end < body {
				end = len(b)
			}
			frame := 2 * channels
			n := (end - body) / frame
			samples = make([]int16, n)
			for i := 0; i < n; i++ {
				samples[i] = int16(binary.LittleEndian.Uint16(b[body+i*frame:]))
			}
			return samples, rate, nil
		}
		p = body + size + size%2
		if size < 0 || p < body {
			break
		}
	}
	return nil, 0, errors.New("WAV: no data chunk")
}

// Trim cuts the speech engine's own leading and trailing silence, keeping
// 30 ms around the voice. Kokoro pads every clip with about 0.36 s, which
// made the first samples plod.
func Trim(a []float64, rate int) []float64 {
	const threshold = 250.0 / 32768
	first, last := -1, -1
	for i, x := range a {
		if math.Abs(x) > threshold {
			if first < 0 {
				first = i
			}
			last = i
		}
	}
	if first < 0 {
		return a[:0]
	}
	keep := rate * 30 / 1000
	return a[max(0, first-keep):min(len(a), last+keep+1)]
}

// Level scales a clip to a common RMS so every voice sits at one loudness
// before the whole is normalised.
func Level(a []float64) {
	const target = 3000.0 / 32768
	var sum float64
	for _, x := range a {
		sum += x * x
	}
	if len(a) == 0 || sum == 0 {
		return
	}
	g := target / math.Sqrt(sum/float64(len(a)))
	for i := range a {
		a[i] *= g
	}
}

// Loudness measures integrated loudness in LUFS (ITU-R BS.1770-4: K-weighting,
// 400 ms blocks with 75% overlap, absolute gate at -70 LUFS and relative
// gate 10 LU below). It returns -inf for silence.
func Loudness(a []float64, rate int) float64 {
	k := kWeight(a, float64(rate))
	block, step := int(0.4*float64(rate)), int(0.1*float64(rate))
	if block == 0 || len(k) < block {
		block, step = len(k), len(k)
	}
	var powers []float64
	for s := 0; s+block <= len(k) && block > 0; s += step {
		var sum float64
		for _, x := range k[s : s+block] {
			sum += x * x
		}
		powers = append(powers, sum/float64(block))
	}
	lufs := func(p float64) float64 { return -0.691 + 10*math.Log10(p) }
	gate := func(min float64) float64 {
		var sum float64
		n := 0
		for _, p := range powers {
			if lufs(p) > min {
				sum += p
				n++
			}
		}
		if n == 0 {
			return 0
		}
		return sum / float64(n)
	}
	abs := gate(-70)
	if abs == 0 {
		return math.Inf(-1)
	}
	rel := gate(lufs(abs) - 10)
	if rel == 0 {
		return math.Inf(-1)
	}
	return lufs(rel)
}

// kWeight applies BS.1770's two pre-filters, designed for the sample rate
// from their analogue parameters (as pyloudnorm does).
func kWeight(a []float64, fs float64) []float64 {
	out := make([]float64, len(a))
	copy(out, a)
	// Stage 1: high shelf, +4 dB above ~1.7 kHz.
	{
		f0, gain, q := 1681.974450955533, 3.999843853973347, 0.7071752369554196
		k := math.Tan(math.Pi * f0 / fs)
		vh := math.Pow(10, gain/20)
		vb := math.Pow(vh, 0.4996667741545416)
		a0 := 1 + k/q + k*k
		b := [3]float64{(vh + vb*k/q + k*k) / a0, 2 * (k*k - vh) / a0, (vh - vb*k/q + k*k) / a0}
		c := [2]float64{2 * (k*k - 1) / a0, (1 - k/q + k*k) / a0}
		biquad(out, b, c)
	}
	// Stage 2: high pass at ~38 Hz.
	{
		f0, q := 38.13547087602444, 0.5003270373238773
		k := math.Tan(math.Pi * f0 / fs)
		a0 := 1 + k/q + k*k
		b := [3]float64{1, -2, 1}
		c := [2]float64{2 * (k*k - 1) / a0, (1 - k/q + k*k) / a0}
		biquad(out, b, c)
	}
	return out
}

func biquad(x []float64, b [3]float64, a [2]float64) {
	var x1, x2, y1, y2 float64
	for i, v := range x {
		y := b[0]*v + b[1]*x1 + b[2]*x2 - a[0]*y1 - a[1]*y2
		x2, x1 = x1, v
		y2, y1 = y1, y
		x[i] = y
	}
}

// Normalize sets integrated loudness to target LUFS, then softly limits
// peaks to ceiling dBFS so nothing clips.
func Normalize(a []float64, rate int, target, ceiling float64) {
	l := Loudness(a, rate)
	if math.IsInf(l, 0) || math.IsNaN(l) {
		return
	}
	g := math.Pow(10, (target-l)/20)
	limit := math.Pow(10, ceiling/20)
	knee := 0.8 * limit
	for i, x := range a {
		y := x * g
		if m := math.Abs(y); m > knee {
			m = knee + (limit-knee)*math.Tanh((m-knee)/(limit-knee))
			y = math.Copysign(m, y)
		}
		a[i] = y
	}
}

// ToInt16 converts float samples (full scale ±1) to 16-bit PCM.
func ToInt16(a []float64) []int16 {
	out := make([]int16, len(a))
	for i, x := range a {
		v := math.Round(x * 32767)
		out[i] = int16(max(-32768, min(32767, v)))
	}
	return out
}

// ToFloat converts 16-bit PCM to float samples.
func ToFloat(a []int16) []float64 {
	out := make([]float64, len(a))
	for i, x := range a {
		out[i] = float64(x) / 32768
	}
	return out
}
