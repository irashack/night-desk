package gather

import (
	"errors"
	"testing"

	"github.com/irashack/night-desk/internal/fetch"
)

// The reader's fetch on open never reaches a private address or a link that is
// not a plain http(s) URL.
func TestPageTextRefusesPrivateAddresses(t *testing.T) {
	client := fetch.New(nil)
	for _, link := range []string{"http://127.0.0.1:9/story", "http://10.0.0.8/story", "http://[::1]/story", "http://169.254.169.254/latest/meta-data", "file:///etc/passwd", "https://user:pw@example.test/story"} {
		if _, err := PageText(t.Context(), client, link); !errors.Is(err, fetch.ErrRefused) {
			t.Errorf("%s: %v, want refused", link, err)
		}
	}
}
