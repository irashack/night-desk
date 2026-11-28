package audio

import (
	"bytes"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func testSignal(n, rate int) []int16 {
	out := make([]int16, n)
	for i := range out {
		t := float64(i) / float64(rate)
		v := 0.3*math.Sin(2*math.Pi*220*t) + 0.1*math.Sin(2*math.Pi*1330*t+1) + 0.02*math.Sin(float64(i*i%977))
		if i > n/3 && i < n/2 {
			v = 0 // a silent stretch: constant subframes
		}
		out[i] = int16(v * 32767)
	}
	return out
}

// TestFLACDecodes round-trips through ffmpeg when it is installed (CI
// runners and the dev pod have it); the encoder is lossless, so every sample
// must come back.
func TestFLACDecodes(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	in := testSignal(24000*3+123, 24000)
	var buf bytes.Buffer
	if err := EncodeFLAC(&buf, in, 24000); err != nil {
		t.Fatal(err)
	}
	if buf.Len() >= 2*len(in) {
		t.Errorf("no compression: %d bytes for %d samples", buf.Len(), len(in))
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "a.flac")
	if err := os.WriteFile(src, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(ffmpeg, "-v", "error", "-xerror", "-i", src, "-f", "s16le", "-").Output()
	if err != nil {
		t.Fatalf("ffmpeg: %v", err)
	}
	if len(out) != 2*len(in) {
		t.Fatalf("decoded %d samples, want %d", len(out)/2, len(in))
	}
	for i, s := range in {
		if got := int16(uint16(out[2*i]) | uint16(out[2*i+1])<<8); got != s {
			t.Fatalf("sample %d = %d, want %d", i, got, s)
		}
	}
}

func TestLoudnessAndNormalize(t *testing.T) {
	rate := 24000
	a := ToFloat(testSignal(rate*5, rate))
	Normalize(a, rate, -16, -1.5)
	if l := Loudness(a, rate); math.Abs(l+16) > 0.6 {
		t.Errorf("loudness %.2f LUFS, want -16", l)
	}
	for _, x := range a {
		if math.Abs(float64(x)) > math.Pow(10, -1.5/20)+1e-6 {
			t.Fatalf("peak %.3f over the ceiling", x)
		}
	}
}
