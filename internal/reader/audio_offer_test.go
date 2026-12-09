package reader

import (
	"net/url"
	"strings"
	"testing"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/usage"
)

func TestAudioOffer(t *testing.T) {
	f := setup(t)
	f.withAudio(t)
	f.cfg.Papers[0].Audio = false
	f.editing(t)
	f.s.Usage = usage.New()
	r := f.signIn(t, "")
	r.Body.Close()
	session, _ := f.session(t)

	html := body(t, f.get(t, "/"))
	if !strings.Contains(html, "Listen to your paper") || !strings.Contains(html, `name="audio" value="on"`) || audioSrc.MatchString(html) {
		t.Fatal("offer missing or player shown:", html)
	}
	if !strings.Contains(html, `role="switch" aria-checked="false" name="audio" value="on"`) {
		t.Fatal("Menu switch missing:", html)
	}
	// An older edition's page never offers.
	if strings.Contains(body(t, f.get(t, "/e/2026-10-27")), "Listen to your paper") {
		t.Fatal("offer on a dated page")
	}

	// A forged post changes nothing.
	r = f.post(t, "/audio", url.Values{"audio": {"on"}, "csrf": {"wrong"}})
	r.Body.Close()
	if r.StatusCode != 403 {
		t.Fatal("csrf:", r.StatusCode)
	}

	r = f.post(t, "/audio", url.Values{"audio": {"on"}, "csrf": {session.CSRF}})
	r.Body.Close()
	if r.StatusCode != 303 || r.Header.Get("Location") != "/?audio=on" {
		t.Fatal("choice:", r.StatusCode, r.Header.Get("Location"))
	}
	html = body(t, f.get(t, "/?audio=on"))
	if !strings.Contains(html, audioOnNote) || strings.Contains(html, "Listen to your paper") || !audioSrc.MatchString(html) {
		t.Fatal("after on:", html)
	}
	html = body(t, f.get(t, "/"))
	if strings.Contains(html, "Listen to your paper") || !strings.Contains(html, `aria-checked="true" name="audio" value="off"`) {
		t.Fatal("offer returned or switch wrong:", html)
	}
	if p, _ := f.s.Config().Paper("a"); !f.s.Config().AudioOn(p) {
		t.Fatal("effective config ignores the choice")
	}

	r = f.post(t, "/audio", url.Values{"audio": {"off"}, "csrf": {session.CSRF}})
	r.Body.Close()
	html = body(t, f.get(t, "/"))
	if strings.Contains(html, "Listen to your paper") || audioSrc.MatchString(html) {
		t.Fatal("after off:", html)
	}

	var out strings.Builder
	if err := f.s.Usage.Write(&out, f.s.Config(), false); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`nightdesk_audio_choices_total{paper="a",choice="on"} 1`,
		`nightdesk_audio_choices_total{paper="a",choice="off"} 1`,
		`nightdesk_reader_opens_total{paper="a",what="edition",via="web"} 5`,
		`nightdesk_paper_audio{paper="a"} 0`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("metrics lack %s:\n%s", want, out.String())
		}
	}

	// An install that turns the offer off keeps the operator's switch.
	// (A reload brings a new configuration, which the desk does not cache.)
	off, cfg, a := false, *f.cfg, *f.cfg.Server.Audio
	a.Offer = &off
	cfg.Server.Audio = &a
	cfg.Papers = append([]config.Paper(nil), f.cfg.Papers...)
	cfg.Papers[0].Audio = true
	f.cfg = &cfg
	if p, _ := f.s.Config().Paper("a"); !f.s.Config().AudioOn(p) {
		t.Fatal("offer off: the reader's old choice still wins")
	}
	if html := body(t, f.get(t, "/")); strings.Contains(html, `name="audio"`) {
		t.Fatal("offer off: choice still shown")
	}
	r = f.post(t, "/audio", url.Values{"audio": {"on"}, "csrf": {session.CSRF}})
	r.Body.Close()
	if r.StatusCode != 404 {
		t.Fatal("offer off: post", r.StatusCode)
	}
}
