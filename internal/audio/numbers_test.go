package audio

import (
	"net/url"
	"reflect"
	"testing"
	"time"
)

func TestNumbers(t *testing.T) {
	for _, tt := range []struct {
		in   string
		want []string
	}{
		{"Saturday, November twenty-eighth", []string{"28"}},
		{"twenty twenty-six", []string{"2026"}},
		{"two thousand and twenty-six", []string{"2026"}},
		{"four point five percent", []string{"4.5"}},
		{"one hundred and twelve people, 3,400 more", []string{"3400", "112"}},
		{"two-factor turned on", nil},
		{"Wait, four requests? That's it? Five.", []string{"4", "5"}},
		{"two, three", []string{"2", "3"}},
		{"a hundred million", []string{"100000000"}},
		{"Oh, and a test server", nil},
		{"version 2.1.", []string{"2.1"}},
	} {
		if got := Numbers(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Numbers(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSignedURL(t *testing.T) {
	s := NewSigner(make([]byte, 32))
	now := time.Date(2026, 11, 28, 6, 10, 0, 0, time.UTC)
	exp := Expiry(now)
	if exp != Expiry(now.Add(40*time.Minute)) || exp.Sub(now) < URLLifetime || exp.Sub(now) > URLLifetime+time.Hour {
		t.Fatal("expiry not stable within the hour", exp)
	}
	u, _ := url.Parse(s.URL("daily", "2026-11-28", "0123456789abcdef", exp))
	q := u.Query()
	if !s.Check("daily", "2026-11-28", "0123456789abcdef", q.Get("exp"), q.Get("sig"), now) {
		t.Fatal("valid URL refused")
	}
	if s.Check("daily", "2026-11-28", "0123456789abcdef", q.Get("exp"), q.Get("sig"), exp.Add(time.Second)) ||
		s.Check("other", "2026-11-28", "0123456789abcdef", q.Get("exp"), q.Get("sig"), now) ||
		s.Check("daily", "2026-11-27", "0123456789abcdef", q.Get("exp"), q.Get("sig"), now) {
		t.Fatal("URL accepted where it must not be")
	}
	far := now.Add(48 * time.Hour)
	fu, _ := url.Parse(s.URL("daily", "2026-11-28", "0123456789abcdef", far))
	if s.Check("daily", "2026-11-28", "0123456789abcdef", fu.Query().Get("exp"), fu.Query().Get("sig"), now) {
		t.Fatal("URL beyond the lifetime accepted")
	}
}

func TestShortClipLoudness(t *testing.T) {
	a := make([]float32, 1200) // 50 ms at 24 kHz
	for i := range a {
		a[i] = 0.1
		if i%2 == 1 {
			a[i] = -0.1
		}
	}
	if l := Loudness(a, 24000); l < -40 || l > 0 {
		t.Fatalf("short clip measured %.1f LUFS", l)
	}
}
