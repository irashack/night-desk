package reader

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/editorial"
	"github.com/irashack/night-desk/internal/push"
	"github.com/irashack/night-desk/internal/store"
)

// Each reader has a private daily and both own the weekly. Every edition
// deliberately reuses the same date and item IDs.
func twoOwners(t *testing.T) (*modeFixture, *browser, *browser) {
	t.Helper()
	a := config.Reader{Issuer: config.ProxyIssuer, Subject: "alice"}
	b := config.Reader{Issuer: config.ProxyIssuer, Subject: "bob"}
	paper := func(id string, readers ...config.Reader) config.Paper {
		return config.Paper{ID: id, Masthead: "Paper " + id, Timezone: "UTC", Look: "broadsheet",
			Sections: []config.Section{{Key: "news", Title: "News"}}, Readers: readers}
	}
	f := modeSetup(t, config.Auth{Mode: config.AuthProxy, Proxy: config.ProxyAuth{
		UserHeader: "Remote-User", TrustedProxies: []string{"127.0.0.1/32", "::1/128"},
	}}, paper("a", a), paper("b", b), paper("weekly", a, b))
	for _, p := range f.cfg.Papers {
		ed := apiEditionSample()
		ed.Sections[0].Items[0].Title = "Headline for " + p.ID
		if err := f.db.Publish(t.Context(), paperScope(t, f.db, p.ID), "2026-11-28", ed, nil); err != nil {
			t.Fatal(err)
		}
	}
	first, second := f.browser(t), f.browser(t)
	first.header.Set("Remote-User", a.Subject)
	second.header.Set("Remote-User", b.Subject)
	return f, first, second
}

func appForBrowser(t *testing.T, b *browser) apiClient {
	t.Helper()
	p := newPKCE()
	tok, r := exchange(t, b.f.http.URL, nil, grantCode(t, b.do, p), p.verifier)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("token: %d", r.StatusCode)
	}
	return apiClient{t: t, base: b.f.http.URL, token: tok.AccessToken}
}

func TestOwnPapersAPIAndSaved(t *testing.T) {
	f, first, second := twoOwners(t)
	a, b := appForBrowser(t, first), appForBrowser(t, second)
	const save = `{"date":"2026-11-28","item":"lead-story","kind":"save"}`
	const papers = apiPrefix + "/papers/"
	checkList := func(app apiClient, ids ...string) {
		t.Helper()
		var me apiMe
		app.json("GET", apiPrefix+"/me", "", 200, &me)
		if len(me.Papers) != len(ids) || len(me.SignInAgain) != 0 {
			t.Fatalf("unexpected papers: %+v", me)
		}
		for i, id := range ids {
			p := me.Papers[i]
			if p.ID != id || p.Default != (i == 0) || p.Latest == nil || p.Latest.Lead != "Headline for "+id {
				t.Fatalf("wrong default or preview for %s: %+v", id, p)
			}
		}
	}
	checkList(a, "a", "weekly")
	checkList(b, "b", "weekly")
	checkDenied := func(app apiClient, foreign string) {
		t.Helper()
		app.json("GET", papers+foreign+"/editions/latest", "", 404, nil)
		app.json("GET", papers+foreign+"/search?saved=1", "", 404, nil)
		app.json("POST", papers+foreign+"/feedback", save, 404, nil)
	}

	checkDenied(a, "b")
	checkDenied(b, "a")
	a.json("POST", papers+"weekly/feedback", save, 204, nil)
	checkSaved := func(app apiClient, id string, saved bool) {
		t.Helper()
		var ed apiEdition
		app.json("GET", papers+id+"/editions/latest", "", 200, &ed)
		if ed.Paper.ID != id || ed.Paper.Default != (id != "weekly") || ed.Lead == nil ||
			ed.Lead.Title != "Headline for "+id || ed.Lead.Feedback.Saved != saved {
			t.Fatalf("wrong paper or saved state: %+v %+v", ed.Paper, ed.Lead)
		}
		var search struct{ Results []apiResult }
		app.json("GET", papers+id+"/search?saved=1", "", 200, &search)
		if saved && (len(search.Results) != 1 || search.Results[0].Title != ed.Lead.Title) || !saved && len(search.Results) != 0 {
			t.Fatalf("saved results for %s: %+v", id, search.Results)
		}
	}
	checkSaved(a, "weekly", true)
	checkSaved(a, "a", false)
	checkSaved(b, "weekly", false)
	checkSaved(b, "b", false)
	r, page := first.get("/p/weekly/search?saved=1")
	expect(t, r, page, 200, "Headline for weekly", "/p/weekly/e/2026-11-28#item-lead-story")
	r, page = second.get("/p/weekly/search?saved=1")
	expect(t, r, page, 200)
	if strings.Contains(page, "Headline for weekly") {
		t.Fatal("co-owner saw another reader's Saved list")
	}

	// Access is rechecked even for already issued app tokens and cookies.
	f.cfg.Papers[2].Readers = f.cfg.Papers[2].Readers[1:]
	checkList(a, "a")
	checkDenied(a, "weekly")
	r, page = first.get("/p/weekly/search?saved=1")
	expect(t, r, page, 404)
	checkSaved(b, "weekly", false)
}

func TestOwnPapersNotifications(t *testing.T) {
	f, first, second := twoOwners(t)
	key, err := push.CreateKey(filepath.Join(f.dir, push.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	f.s.Push = key
	// Even the same device endpoint is scoped by reader and paper.
	sub := subscriptionJSON("https://push.example.com/device")
	csrf := regexp.MustCompile(`<meta name="csrf" content="([^"]+)">`)
	post := func(b *browser, path string, status int, contains ...string) *http.Response {
		t.Helper()
		_, home := b.get("/")
		match := csrf.FindStringSubmatch(home)
		if match == nil {
			t.Fatal("missing CSRF token")
		}
		r, page := b.post(path, url.Values{"csrf": {match[1]}, "subscription": {sub}})
		expect(t, r, page, status, contains...)
		return r
	}
	post(first, "/p/weekly/push/subscribe", 204)
	post(first, "/p/weekly/push/status", 200, `"on":true`)
	post(first, "/push/status", 200, `"on":false`)
	post(second, "/p/weekly/push/status", 200, `"on":false`)
	post(second, "/p/a/push/subscribe", 404)
	open := func(b *browser, want string) {
		t.Helper()
		r, page := b.get("/push/open")
		expect(t, r, page, 303)
		if got := r.Header.Get("Location"); got != want {
			t.Fatalf("notification opened %q, want %q", got, want)
		}
	}
	open(first, "/p/weekly/")
	open(second, "/")
	post(first, "/push/subscribe", 204)
	r := post(first, "/push/unsubscribe", 204)
	if r.Header.Get("X-Push-Remaining") != "1" {
		t.Fatal("unsubscribing the default paper should keep the device")
	}
	post(first, "/p/weekly/push/status", 200, `"on":true`)
	f.cfg.Papers[2].Readers = f.cfg.Papers[2].Readers[1:]
	open(first, "/")
	post(first, "/p/weekly/push/status", 404)
}

// The schema is unchanged. Start with a local installation, stop it, then
// reopen its database and use the original cookie and app token throughout.
func TestOwnPapersOnePaperUpgrade(t *testing.T) {
	ctx := t.Context()
	f := modeSetup(t, config.Auth{Mode: config.AuthLocal})
	f.cfg.Papers[0].Readers = []config.Reader{{Issuer: config.LocalIssuer, Subject: "alice"}}
	b := f.browser(t)
	b.setup("alice", "correct horse battery")
	app := appForBrowser(t, b)
	scope := paperScope(t, f.db, "a")
	if err := f.db.Publish(ctx, scope, "2026-11-28", apiEditionSample(), nil); err != nil {
		t.Fatal(err)
	}
	app.json("POST", apiPrefix+"/papers/a/feedback", `{"date":"2026-11-28","item":"lead-story","kind":"save"}`, 204, nil)
	base := func() *config.Config { return f.cfg }
	desk, err := editorial.Open(ctx, f.db, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.s.Config, f.s.Editorial = desk.Config, desk
	if err := desk.SetAudio(ctx, scope, true); err != nil {
		t.Fatal(err)
	}
	key, err := push.CreateKey(filepath.Join(f.dir, push.KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	f.s.Push = key
	csrf := csrfOf(t, b)
	r, page := b.post("/sections", url.Values{"csrf": {csrf}, "revision": {"0"}, "action": {"save"}, "key": {"news"}, "title": {"Local news"}})
	expect(t, r, page, 303)
	sub := url.Values{"csrf": {csrf}, "subscription": {subscriptionJSON("https://push.example.com/device")}}
	r, page = b.post("/push/subscribe", sub)
	expect(t, r, page, 204)

	f.http.Close()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	desk, err = editorial.Open(ctx, db, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(ctx, db, desk.Config, "")
	if err != nil {
		t.Fatal(err)
	}
	s.Editorial, s.Push = desk, key
	f.http = httptest.NewServer(s.Handler())
	t.Cleanup(f.http.Close)
	f.cfg.Server.PublicBaseURL = f.http.URL
	app.base = f.http.URL

	checkOriginal := func(count int) {
		t.Helper()
		var me apiMe
		app.json("GET", apiPrefix+"/me", "", 200, &me)
		if len(me.Papers) != count || !me.Papers[0].Default || me.Papers[0].ID != "a" {
			t.Fatalf("original default changed: %+v", me)
		}
		r, page := b.get("/")
		expect(t, r, page, 200, "Bridge reopens downtown", `href="/sections"`)
		if strings.Contains(page, `class="papers"`) != (count > 1) {
			t.Fatal("unexpected paper switcher")
		}
		r, page = b.get("/sections")
		expect(t, r, page, 200, `value="Local news"`, `name="revision" value="1"`)
		r, page = b.get("/search?saved=1")
		expect(t, r, page, 200, "Bridge reopens downtown")
		r, page = b.post("/push/status", sub)
		expect(t, r, page, 200, `"on":true`)
		if on, chosen := desk.AudioChoice("a"); !chosen || !on {
			t.Fatal("lost audio preference")
		}
	}
	checkOriginal(1)

	next := *f.cfg
	weekly := next.Papers[0]
	weekly.ID, weekly.Masthead = "weekly", "The Weekly"
	next.Papers = []config.Paper{next.Papers[0], weekly}
	f.cfg = &next
	checkOriginal(2)
	r, page = b.post("/p/weekly/push/status", sub)
	expect(t, r, page, 200, `"on":false`)
	if _, chosen := desk.AudioChoice("weekly"); chosen {
		t.Fatal("new paper inherited the original audio preference")
	}
	if p, rev, ok := desk.Current("weekly"); !ok || rev != 0 || len(p.Sections) != 1 || p.Sections[0].Title != "News" {
		t.Fatal("new paper did not start with its declared sections")
	}
}
