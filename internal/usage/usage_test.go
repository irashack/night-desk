package usage

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/irashack/night-desk/internal/config"
)

func TestCounters(t *testing.T) {
	var none *Counters
	none.Open("a", Edition, Web) // a nil counter counts nothing and never panics
	c := New()
	c.Open("ira", Edition, Web)
	c.Open("ira", Edition, Web)
	c.Open("ira", Story, App)
	c.Feedback("ira", "save")
	c.Play("ira")
	cfg := &config.Config{Server: config.Server{Audio: &config.Audio{}}, Papers: []config.Paper{{ID: "ira", Audio: true}, {ID: "daily"}}}
	var b strings.Builder
	if err := c.Write(&b, cfg, false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"# TYPE nightdesk_reader_opens_total counter",
		`nightdesk_reader_opens_total{paper="ira",what="edition",via="web"} 2`,
		`nightdesk_reader_opens_total{paper="ira",what="story",via="app"} 1`,
		`nightdesk_reader_feedback_total{paper="ira",kind="save"} 1`,
		`nightdesk_audio_plays_total{paper="ira"} 1`,
		`nightdesk_paper_audio{paper="ira"} 1`,
		`nightdesk_paper_audio{paper="daily"} 0`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %s in\n%s", want, b.String())
		}
	}
	rec := httptest.NewRecorder()
	c.Handler(func() *config.Config { return cfg }, func() bool { return true }).ServeHTTP(rec, httptest.NewRequest("GET", "/metrics", nil))
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "ira") || !strings.Contains(rec.Body.String(), `paper="`+Label("ira", true)+`"`) {
		t.Fatalf("hashed: %d %s", rec.Code, rec.Body.String())
	}
	if l := Label("ira", true); len(l) != 10 || !strings.HasPrefix(l, "p-") {
		t.Fatal(l)
	}
}
