package reader

import (
	"context"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/push"
)

// A page rendered for one paper writes nothing once its address selects
// another: here the operator declares a second paper before the reader's first
// while a page of the first is open. Both papers have the same section keys,
// date and item ids.
func TestWritesAreBoundToTheRenderedPaper(t *testing.T) {
	f := setup(t)
	f.withAudio(t)
	desk := f.editing(t)
	key, err := push.LoadKey(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.s.Push = key
	f.publish(t, f.a, "2026-11-20", sampleEdition(), nil)
	f.publish(t, f.b, "2026-11-20", sampleEdition(), nil)
	r := f.signIn(t, "")
	r.Body.Close()
	session, token := f.session(t)

	page := body(t, f.get(t, "/sections"))
	if strings.Count(page, `name="paper" value="a"`) < 3 || !strings.Contains(page, `<meta name="paper" content="a">`) {
		t.Fatal("the page does not name its paper", page)
	}

	// Paper b now comes first and names the same reader, so / selects it.
	papers := slices.Clone(f.cfg.Papers)
	next := *f.cfg
	next.Papers = []config.Paper{papers[1], papers[0]}
	next.Papers[0].Readers = slices.Clone(papers[0].Readers)
	f.cfg = &next
	if html := body(t, f.get(t, "/")); !strings.Contains(html, `<meta name="paper" content="b">`) {
		t.Fatal("paper b is not the default")
	}

	sub := `{"endpoint":"https://push.example.net/bound"}`
	writes := map[string]url.Values{
		"/sections":         {"action": {"save"}, "key": {"economy"}, "title": {"Wrong paper"}, "revision": {"0"}},
		"/audio":            {"audio": {"off"}},
		"/feedback":         {"date": {"2026-11-20"}, "item": {"story-a"}, "kind": {"save"}},
		"/push/subscribe":   {"subscription": {sub}},
		"/push/status":      {"subscription": {sub}},
		"/push/unsubscribe": {"subscription": {sub}},
	}
	for path, values := range writes {
		values.Set("csrf", session.CSRF)
		values.Set("paper", "a")
		r := f.post(t, path, values)
		r.Body.Close()
		if r.StatusCode != 409 {
			t.Errorf("%s for paper a on paper b: %d", path, r.StatusCode)
		}
	}
	if revisions(t, desk, f.a) != 0 || revisions(t, desk, f.b) != 0 {
		t.Fatal("a refused edit was saved")
	}
	if _, chosen := desk.AudioChoice("b"); chosen {
		t.Fatal("a refused audio choice was saved")
	}
	scope := f.readerScope(t, token)
	saved, err := f.db.ReaderFeedback(context.Background(), scope, "2026-11-20")
	if err != nil || len(saved) != 0 || f.devices(t, token) != 0 {
		t.Fatal("a refused save or subscription was stored", saved, err)
	}

	// The field naming the selected paper, or none (a page from before it),
	// saves as always.
	for _, paper := range []string{"b", ""} {
		values := url.Values{"csrf": {session.CSRF}, "date": {"2026-11-20"}, "item": {"story-a"}, "kind": {"save"}}
		if paper != "" {
			values.Set("paper", paper)
		}
		r := f.post(t, "/feedback", values)
		r.Body.Close()
		if r.StatusCode != 204 {
			t.Fatalf("paper %q: %d", paper, r.StatusCode)
		}
	}
}

// The field is a guard, never a grant.
func TestPaperFieldGrantsNothing(t *testing.T) {
	f := setup(t)
	desk := f.editing(t)
	f.withShared(t)
	f.p.groups = []string{"family"}
	r := f.signIn(t, "")
	r.Body.Close()
	session, _ := f.session(t)
	for _, paper := range []string{"b", "c"} {
		for _, path := range []string{"/p/" + paper + "/sections", "/p/" + paper + "/audio"} {
			r := f.post(t, path, url.Values{"csrf": {session.CSRF}, "paper": {paper}, "action": {"add"}, "title": {"Mine"}, "audio": {"on"}})
			r.Body.Close()
			if r.StatusCode != 404 {
				t.Errorf("%s: %d", path, r.StatusCode)
			}
		}
		if revisions(t, desk, paperScope(t, f.db, paper)) != 0 {
			t.Fatal("edited paper", paper)
		}
	}
}
