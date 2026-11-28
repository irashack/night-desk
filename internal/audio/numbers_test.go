package audio

import (
	"reflect"
	"testing"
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
