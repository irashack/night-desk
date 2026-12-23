package reader

import (
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/irashack/night-desk/internal/config"
)

// ownsBoth names reader-a on paper b too, beside its reader-b.
func (f *fixture) ownsBoth() {
	f.cfg.Papers[1].Readers = append(slices.Clone(f.cfg.Papers[1].Readers), config.Reader{Issuer: f.p.server.URL, Subject: "reader-a"})
}

// A reader's second paper is edited at its own address, and only there: both
// papers have an "economy" section and start at the same revision.
func TestEditingASecondOwnPaper(t *testing.T) {
	f := setup(t)
	f.ownsBoth()
	desk := f.editing(t)
	f.withShared(t)
	f.publish(t, f.a, "2026-11-20", sampleEdition(), nil)
	f.publish(t, f.b, "2026-11-20", sampleEdition(), nil)
	f.p.groups = []string{"family"}
	r := f.signIn(t, "")
	r.Body.Close()
	session, _ := f.session(t)

	// Own papers come first, then the group paper; only own ones offer Sections.
	html := body(t, f.get(t, "/"))
	a, b, c := strings.Index(html, `<a href="/" aria-current="page">The A Gazette</a>`), strings.Index(html, `<a href="/p/b/">The B Gazette</a>`), strings.Index(html, `<a href="/p/c/">The C Daily</a>`)
	if a < 0 || b < a || c < b || !strings.Contains(html, `<a href="/sections">Sections</a>`) {
		t.Fatal("switcher or Sections link", a, b, c)
	}
	html = body(t, f.get(t, "/p/b/"))
	if !strings.Contains(html, `<a href="/p/b/sections">Sections</a>`) || strings.Contains(html, `"/sections"`) {
		t.Fatal("the second paper's Sections link")
	}
	if html = body(t, f.get(t, "/p/c/")); strings.Contains(html, `/sections"`) {
		t.Fatal("a group paper offers Sections")
	}

	// Every link and form of the second paper's page stays on it.
	r = f.get(t, "/p/b/sections")
	html = body(t, r)
	if r.StatusCode != 200 || !strings.Contains(html, `<h1 class="mast-name">The B Gazette</h1>`) || strings.Contains(html, `"/sections"`) || strings.Count(html, `action="/p/b/sections"`) != 2 || strings.Count(html, `name="paper" value="b"`) != 2 {
		t.Fatalf("sections page: %d %s", r.StatusCode, html)
	}
	post := func(path string, values url.Values, status int, location string) string {
		t.Helper()
		values.Set("csrf", session.CSRF)
		r := f.post(t, path, values)
		text := body(t, r)
		if r.StatusCode != status || r.Header.Get("Location") != location {
			t.Fatalf("%s %s: %d %q %s", path, values.Get("action"), r.StatusCode, r.Header.Get("Location"), text)
		}
		return text
	}
	post("/p/b/sections", url.Values{"paper": {"b"}, "revision": {"0"}, "action": {"add"}, "title": {"Chess"}}, 303, "/p/b/sections?done=added")
	post("/p/b/sections", url.Values{"paper": {"b"}, "action": {"up"}, "key": {"economy"}}, 303, "/p/b/sections")
	html = post("/p/b/sections", url.Values{"paper": {"b"}, "action": {"remove"}, "key": {"economy"}}, 200, "")
	if !strings.Contains(html, `<a href="/p/b/sections">Keep it</a>`) || strings.Contains(html, `"/sections"`) {
		t.Fatal("confirmation leaves the paper")
	}
	html = post("/p/b/sections", url.Values{"paper": {"b"}, "revision": {"0"}, "action": {"save"}, "key": {"economy"}, "title": {"Late"}}, 409, "")
	if strings.Contains(html, `"/sections"`) {
		t.Fatal("conflict page leaves the paper")
	}
	html = post("/p/b/sections", url.Values{"paper": {"b"}, "action": {"add"}, "title": {" "}}, 422, "")
	if strings.Contains(html, `"/sections"`) {
		t.Fatal("problem page leaves the paper")
	}
	// A form of one paper posted to the other's address changes neither.
	post("/sections", url.Values{"paper": {"b"}, "action": {"add"}, "title": {"Stray"}}, 409, "")
	post("/p/b/sections", url.Values{"paper": {"a"}, "action": {"add"}, "title": {"Stray"}}, 409, "")
	if got := sectionKeys(f.sectionsOf(t, "b")); got != "economy,chess" || revisions(t, desk, f.b) != 1 {
		t.Fatal("paper b", got, revisions(t, desk, f.b))
	}
	if got := sectionKeys(f.sectionsOf(t, "a")); got != "economy,faith" || revisions(t, desk, f.a) != 0 {
		t.Fatal("paper a changed", got)
	}
	post("/p/c/sections", url.Values{"action": {"add"}, "title": {"Mine"}}, 404, "")

	// The other reader of paper b still reads and edits only that one, at /.
	f.newBrowser()
	f.p.subject, f.p.groups = "reader-b", nil
	r = f.signIn(t, "")
	r.Body.Close()
	html = body(t, f.get(t, "/"))
	if !strings.Contains(html, "The B Gazette") || strings.Contains(html, "The A Gazette") || strings.Contains(html, `class="papers"`) {
		t.Fatal("reader-b sees another paper")
	}
	for _, path := range []string{"/p/a/", "/p/a/sections", "/p/a/archive", "/p/a/e/2026-11-20", "/p/c/"} {
		r := f.get(t, path)
		r.Body.Close()
		if r.StatusCode == 200 || r.StatusCode == 303 {
			t.Errorf("reader-b opened %s: %d", path, r.StatusCode)
		}
	}
	if html = body(t, f.get(t, "/sections")); !strings.Contains(html, `value="Chess"`) {
		t.Fatal("reader-b does not see their paper's sections")
	}
}

// Each own paper has its own audio switch.
func TestAudioChoicePerOwnPaper(t *testing.T) {
	f := setup(t)
	f.withAudio(t)
	f.cfg.Papers[0].Audio = false
	f.ownsBoth()
	desk := f.editing(t)
	f.publish(t, f.b, "2026-10-27", sampleEdition(), nil)
	r := f.signIn(t, "")
	r.Body.Close()
	session, _ := f.session(t)
	html := body(t, f.get(t, "/p/b/"))
	if strings.Count(html, `action="/p/b/audio"`) != 2 || strings.Contains(html, `action="/audio"`) {
		t.Fatal("the second paper's audio forms", html)
	}
	r = f.post(t, "/p/b/audio", url.Values{"csrf": {session.CSRF}, "paper": {"b"}, "audio": {"on"}})
	r.Body.Close()
	if r.StatusCode != 303 || r.Header.Get("Location") != "/p/b/?audio=on" {
		t.Fatal("choice", r.StatusCode, r.Header.Get("Location"))
	}
	if on, chosen := desk.AudioChoice("b"); !on || !chosen {
		t.Fatal("paper b's choice was not kept")
	}
	if _, chosen := desk.AudioChoice("a"); chosen {
		t.Fatal("paper a's audio changed")
	}
	if html = body(t, f.get(t, "/")); !strings.Contains(html, `aria-checked="false" name="audio" value="on"`) {
		t.Fatal("paper a's switch", html)
	}
}
