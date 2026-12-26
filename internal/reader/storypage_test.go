package reader

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/fetch"
)

// pageStub stands in for the guarded fetch: what each link returns, and how
// often each was fetched.
type pageStub struct {
	mu    sync.Mutex
	calls map[string]int
	reply map[string]func() (string, error)
}

func (p *pageStub) fetch(_ context.Context, link string) (string, error) {
	p.mu.Lock()
	p.calls[link]++
	reply := p.reply[link]
	p.mu.Unlock()
	if reply == nil {
		return "", errors.New("unexpected fetch of " + link)
	}
	return reply()
}

func (p *pageStub) count(link string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls[link]
}

func TestFetchOnOpen(t *testing.T) {
	f := modeSetup(t, config.Auth{Mode: config.AuthNone})
	var clock sync.Mutex
	offset := time.Duration(0)
	f.s.now = func() time.Time { clock.Lock(); defer clock.Unlock(); return time.Now().Add(offset) }
	text := "The bridge reopened at dawn.\n\n" + strings.TrimSpace(strings.Repeat("Crews finished the deck overnight. ", 90))
	stub := &pageStub{calls: map[string]int{}, reply: map[string]func() (string, error){
		"https://example.test/bridge":  func() (string, error) { return text, nil },
		"https://example.test/library": func() (string, error) { return "", &fetch.StatusError{Code: 404} },
		"https://example.test/busy":    func() (string, error) { return "", fetch.ErrRequest },
	}}
	f.s.FetchPage = stub.fetch
	scope := paperScope(t, f.db, "a")
	ed := apiEditionSample()
	ed.Sections[0].Items = append(ed.Sections[0].Items, edition.Item{ID: "busy", Kind: "brief", Title: "Market opens late", Summary: "Stalls open at ten.", Source: "Local", URL: "https://example.test/busy"})
	const date = "2026-11-28"
	if err := f.db.Publish(t.Context(), scope, date, ed, nil); err != nil {
		t.Fatal(err)
	}
	b := f.browser(t)
	p := newPKCE()
	tok, r := exchange(t, f.http.URL, nil, grantCode(t, b.do, p), p.verifier)
	if r.StatusCode != http.StatusOK {
		t.Fatalf("token: %d", r.StatusCode)
	}
	api := apiClient{t: t, base: f.http.URL, token: tok.AccessToken}

	// Every story offers the reading view, saying the text is fetched on
	// open; nothing is fetched yet.
	_, page := b.do("GET", "/e/"+date, nil)
	for _, id := range []string{"lead-story", "second", "busy"} {
		if !strings.Contains(page, `<a href="/read/`+date+`/`+id+`" class="read-here">Fetch and read ›</a>`) {
			t.Fatalf("edition offers no reading view for %s:\n%s", id, page)
		}
	}
	// Apps see that the text is not held yet, so their offline saving does
	// not fetch every page; only an open with fetch=1 does.
	var edAPI apiEdition
	api.json("GET", apiPrefix+"/papers/a/editions/"+date, "", http.StatusOK, &edAPI)
	for _, it := range edAPI.Sections[0].Items {
		if it.Readable || !it.Fetchable {
			t.Fatalf("API item before any open: %+v", it)
		}
	}
	var story apiStory
	api.json("GET", apiPrefix+"/papers/a/editions/"+date+"/items/lead-story", "", http.StatusOK, &story)
	if story.Paragraphs != nil || stub.count("https://example.test/bridge") != 0 {
		t.Fatalf("an API read without fetch=1 fetched: %+v", story)
	}
	api.json("GET", apiPrefix+"/papers/a/editions/"+date+"/items/lead-story?fetch=2", "", http.StatusBadRequest, nil)
	api.json("GET", apiPrefix+"/papers/a/editions/"+date+"/items/lead-story?fetch=1", "", http.StatusOK, &story)
	if len(story.Paragraphs) < 2 || story.Paragraphs[0] != "The bridge reopened at dawn." || !story.Opened || story.Gathered == nil || stub.count("https://example.test/bridge") != 1 {
		t.Fatalf("API open with fetch=1: %+v", story)
	}

	// The page is kept: the web reading view shows it without fetching again.
	r, page = b.do("GET", "/read/"+date+"/lead-story", nil)
	if r.StatusCode != 200 || !strings.Contains(page, "<p>The bridge reopened at dawn.</p>") || !strings.Contains(page, "fetched when the story was first opened") || stub.count("https://example.test/bridge") != 1 {
		t.Fatalf("second open: %d, %d fetches:\n%s", r.StatusCode, stub.count("https://example.test/bridge"), page)
	}
	edAPI = apiEdition{}
	api.json("GET", apiPrefix+"/papers/a/editions/"+date, "", http.StatusOK, &edAPI)
	if it := edAPI.Sections[0].Items[0]; !it.Readable || it.Fetchable {
		t.Fatalf("API item after the open: %+v", it)
	}
	if _, page = b.do("GET", "/e/"+date, nil); !strings.Contains(page, `<a href="/read/`+date+`/lead-story" class="read-here">Read here ›</a>`) {
		t.Fatalf("a fetched story still says Fetch and read:\n%s", page)
	}

	// A page the site refused is not tried again, and the edition stops
	// offering a reading view for it.
	_, page = b.do("GET", "/read/"+date+"/second", nil)
	if !strings.Contains(page, "Night Desk tried to fetch this page on") || strings.Contains(page, "tries again") {
		t.Fatalf("refused page:\n%s", page)
	}
	b.do("GET", "/read/"+date+"/second", nil)
	if n := stub.count("https://example.test/library"); n != 1 {
		t.Fatalf("refused page fetched %d times", n)
	}
	_, page = b.do("GET", "/e/"+date, nil)
	if strings.Contains(page, "/read/"+date+"/second") || !strings.Contains(page, `<a href="https://example.test/library" target="_blank" rel="noopener noreferrer">Read the piece ›</a>`) {
		t.Fatalf("edition still offers a refused page:\n%s", page)
	}

	// A fetch that got no response is tried again after an hour, not before.
	_, page = b.do("GET", "/read/"+date+"/busy", nil)
	if !strings.Contains(page, "It tries again the next time the story is opened.") {
		t.Fatalf("unreachable page:\n%s", page)
	}
	b.do("GET", "/read/"+date+"/busy", nil)
	if n := stub.count("https://example.test/busy"); n != 1 {
		t.Fatalf("retried within the hour: %d fetches", n)
	}
	clock.Lock()
	offset = 2 * time.Hour
	clock.Unlock()
	stub.mu.Lock()
	stub.reply["https://example.test/busy"] = func() (string, error) { return "Stalls open at ten on weekdays.", nil }
	stub.mu.Unlock()
	_, page = b.do("GET", "/read/"+date+"/busy", nil)
	if n := stub.count("https://example.test/busy"); n != 2 || !strings.Contains(page, "<p>Stalls open at ten on weekdays.</p>") || !strings.Contains(page, `class="story-note"`) {
		t.Fatalf("retry after the hour: %d fetches:\n%s", n, page)
	}

	// Another paper never sees this paper's fetched page.
	if _, ok, err := f.db.ReadableSnapshot(t.Context(), paperScope(t, f.db, "b"), "https://example.test/bridge"); err != nil || ok {
		t.Fatalf("other paper sees the page: %v %v", ok, err)
	}
}

func TestFetchOnOpenSharesOneFetch(t *testing.T) {
	f := modeSetup(t, config.Auth{Mode: config.AuthNone})
	scope := paperScope(t, f.db, "a")
	release := make(chan struct{})
	started := make(chan struct{}, 4)
	stub := &pageStub{calls: map[string]int{}, reply: map[string]func() (string, error){
		"https://example.test/slow": func() (string, error) { started <- struct{}{}; <-release; return "Slow page text.", nil },
	}}
	f.s.FetchPage = stub.fetch
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- f.s.openPage(context.Background(), scope, "https://example.test/slow")
		}()
	}
	<-started
	// A reader who leaves does not stop the fetch; it is kept for later.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := f.s.openPage(ctx, scope, "https://example.test/slow"); !errors.Is(err, context.Canceled) {
		t.Fatalf("left reader: %v", err)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if n := stub.count("https://example.test/slow"); n != 1 {
		t.Fatalf("%d fetches for concurrent opens", n)
	}
	if snap, ok, err := f.db.ReadableSnapshot(t.Context(), scope, "https://example.test/slow"); err != nil || !ok || !snap.Opened || snap.Text != "Slow page text." {
		t.Fatalf("kept page: %+v %v %v", snap, ok, err)
	}
	// Turned off, nothing is fetched or offered.
	off := false
	f.cfg.Server.FetchOnOpen = &off
	if f.s.fetchable("https://example.test/other") {
		t.Fatal("fetchable with fetch_on_open off")
	}
}

// A page whose body ended early may work later, unlike a refusal.
func TestInterruptedPageIsRetriedLater(t *testing.T) {
	f := modeSetup(t, config.Auth{Mode: config.AuthNone})
	scope := paperScope(t, f.db, "a")
	const link = "https://example.test/cut-short"
	f.s.FetchPage = (&pageStub{calls: map[string]int{}, reply: map[string]func() (string, error){
		link: func() (string, error) { return "", fetch.ErrRead },
	}}).fetch
	if err := f.s.openPage(t.Context(), scope, link); err != nil {
		t.Fatal(err)
	}
	if attempt, tried, err := f.db.StoryPage(t.Context(), scope, link); err != nil || !tried || attempt.OK || attempt.RetryAt.IsZero() {
		t.Fatalf("interrupted page is final: %+v %v %v", attempt, tried, err)
	}
}
