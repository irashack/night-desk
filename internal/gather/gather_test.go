package gather

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/api"
	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/fetch"
	"github.com/irashack/night-desk/internal/keys"
	"github.com/irashack/night-desk/internal/store"
	"github.com/irashack/night-desk/internal/testhttp"
)

type extractFunc func(string, []byte) (string, string, error)

func (f extractFunc) Extract(u string, b []byte) (string, string, error) { return f(u, b) }

func TestWorkerEndToEnd(t *testing.T) {
	ctx := context.Background()
	var origin string
	mux := http.NewServeMux()
	mux.HandleFunc("/feed", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("worker key leaked to feed")
		}
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Local Wire</title><link>%s</link><description>News</description>
  <item><title>First</title><link>%s/story?feed=1</link></item>
  <item><title>Copy</title><link>%s/copy</link></item>
  <item><title>Unavailable</title><link>%s/missing</link></item>
  <item><title>Unsafe redirect</title><link>%s/redirect</link></item>
  </channel></rss>`, origin, origin, origin, origin, origin)
	})
	mux.HandleFunc("/story", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("worker key leaked to article")
		}
		fmt.Fprint(w, `<html><head><link rel="canonical" href="/canonical"></head><body><article>Source reporting.</article></body></html>`)
	})
	mux.HandleFunc("/copy", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "copy") })
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.2:12345/blocked", 302)
	})
	site := httptest.NewServer(mux)
	defer site.Close()
	origin = site.URL
	parsed, _ := url.Parse(origin)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, key, err := keys.Issue(ctx, db, "daily", "worker", auth.Read, auth.Gather, auth.Draft)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := auth.Authenticate(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Gather: config.Gather{AllowPrivate: []string{parsed.Host}}, Papers: []config.Paper{{ID: "daily", Sources: []config.Source{{Feed: origin + "/feed"}}, Sections: []config.Section{{Key: "news", Title: "News"}, {Key: "disabled", Title: "Disabled", Sources: []config.Source{}}}, RetentionDays: 14}}}
	if err = db.Publish(ctx, scope, time.Now().Format("2006-01-02"), &edition.Edition{Schema: 1, Sections: []edition.Section{{Key: "news", Items: []edition.Item{{ID: "a", URL: origin + "/canonical"}}}}}, nil); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer((&api.Server{Store: db, Config: func() *config.Config { return cfg }}).Handler())
	defer server.Close()
	w, err := New(server.URL, key, extractFunc(func(_ string, _ []byte) (string, string, error) {
		return "Article title", "Original source reporting.", nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	w.Groups = func(texts []string) [][]int { return [][]int{{0, 1}} }
	result, err := w.RunOnce(ctx)
	if err != nil || result.Candidates != 4 || result.Unavailable != 2 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	list, err := db.Candidates(ctx, scope, "news", time.Time{})
	if err != nil || len(list) != 4 {
		t.Fatalf("%+v %v", list, err)
	}
	pool := map[string]candidate.Candidate{}
	for _, c := range list {
		pool[c.CanonicalURL] = c
	}
	first := pool[origin+"/canonical"]
	if !first.Repeat || first.State != "ok" || first.WireGroup == nil || len(first.Aliases) != 1 || first.Aliases[0] != origin+"/story?feed=1" {
		t.Fatalf("first=%+v", first)
	}
	if pool[origin+"/copy"].Repeat || pool[origin+"/copy"].WireGroup == nil || *first.WireGroup != *pool[origin+"/copy"].WireGroup {
		t.Fatal("wire/repeat metadata incorrect", pool)
	}
	if list, err := db.Candidates(ctx, scope, "disabled", time.Time{}); err != nil || len(list) != 0 {
		t.Fatal(list, err)
	}
	w.Extractor = extractFunc(func(string, []byte) (string, string, error) { return "Changed", "Replacement source text.", nil })
	if _, err = w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if text, ok, err := db.CandidateText(ctx, scope, origin+"/story?feed=1"); err != nil || !ok || text != "Original source reporting." {
		t.Fatal(text, ok, err)
	}
}

func TestWorkerRefusesPrivateFeedWithoutException(t *testing.T) {
	hits := 0
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits++; fmt.Fprint(w, "never") }))
	defer site.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: site.URL + "/feed"}}, Sections: []config.Section{{Key: "news"}}})
	}))
	defer server.Close()
	w, err := New(server.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	result, err := w.RunOnce(context.Background())
	if err == nil || result.FeedFailures != 1 || hits != 0 {
		t.Fatal(result, err, hits)
	}
}

func TestGuardedResolverClient(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("resolver reached private endpoint") }))
	defer site.Close()
	parsed, _ := url.Parse(site.URL)
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"https://jsonfeed.org/version/1.1","title":"Feed","items":[{"id":"1","url":"https://news.google.com/rss/articles/example","title":"Search result"}]}`)
	}))
	defer feed.Close()
	fp, _ := url.Parse(feed.URL)
	var got candidate.Candidate
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: feed.URL}}, Sections: []config.Section{{Key: "news"}}, Gather: config.Gather{AllowPrivate: []string{fp.Host}}})
			return
		}
		var batch struct{ Candidates []candidate.Candidate }
		json.NewDecoder(r.Body).Decode(&batch)
		got = batch.Candidates[0]
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	w, err := New(server.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Resolve = func(ctx context.Context, c *http.Client, _ string) (string, error) {
		resp, err := c.Get("http://" + parsed.Host + "/resolve")
		if resp != nil {
			resp.Body.Close()
		}
		return "", err
	}
	result, err := w.RunOnce(context.Background())
	if err != nil || result.Unavailable != 1 || got.State != "unavailable" {
		t.Fatal(result, err, got)
	}
}

func TestReadabilityAndCanonical(t *testing.T) {
	page := []byte(`<html><head><title>A useful report</title></head><body><article><h1>A useful report</h1><p>` + strings.Repeat("Reporters measured the river level and confirmed the result with the local authority. ", 20) + `</p></article></body></html>`)
	title, text, err := (Readability{}).Extract("https://example.com/report", page)
	if err != nil || title != "A useful report" || !strings.Contains(text, "river level") {
		t.Fatal(title, text, err)
	}
	for _, tc := range []struct{ page, want string }{{`<link rel="canonical" href="/real#x">`, "https://example.com/real"}, {`<link rel="canonical" href="http://127.0.0.1/poison">`, "https://example.com/report"}, {`<link rel="canonical" href="https://other.example/report">`, "https://example.com/report"}} {
		if got := canonicalURL("https://example.com/report", []byte(tc.page)); got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
	if got := capText(strings.Repeat("界", 100), 200); !strings.HasSuffix(got, "界") || len(got) > 200 {
		t.Fatal("invalid truncation")
	}
}

func TestServerValidationAndRedirectCredentials(t *testing.T) {
	for _, server := range []string{"http://example.com", "https://user:pass@example.com", "https://example.com/path", "https://example.com?key=value"} {
		if _, err := New(server, "key", nil); err == nil {
			t.Fatal("accepted", server)
		}
	}
	for _, key := range []string{"", "one two", "one\n"} {
		if _, err := New("https://example.com", key, nil); err == nil {
			t.Fatal("accepted key")
		}
	}
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("followed API redirect") }))
	defer destination.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, destination.URL, 302) }))
	defer server.Close()
	worker, err := New(server.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = worker.RunOnce(context.Background()); err == nil {
		t.Fatal("followed redirect")
	}
}

func TestWorkerAttemptLimitAndInvalidLinks(t *testing.T) {
	var hits atomic.Int32
	var origin string
	mux := http.NewServeMux()
	mux.HandleFunc("/feed", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>News</title><link>%s</link><description>News</description><item><title>Bad</title><link>http://example.com:99999/bad</link></item>`, origin)
		for i := 0; i < MaxItems+10; i++ {
			fmt.Fprintf(w, `<item><title>Copy</title><link>%s/item?n=%d</link></item>`, origin, i)
		}
		fmt.Fprint(w, `</channel></rss>`)
	})
	mux.HandleFunc("/unused", func(http.ResponseWriter, *http.Request) { t.Error("read a feed after the article budget ran out") })
	mux.HandleFunc("/item", func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `<link rel="canonical" href="/same"><p>Source</p>`)
	})
	site := httptest.NewServer(mux)
	defer site.Close()
	origin = site.URL
	u, _ := url.Parse(site.URL)
	var posted []candidate.Candidate
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: origin + "/feed"}, {Feed: origin + "/unused"}}, Sections: []config.Section{{Key: "news"}}, Gather: config.Gather{AllowPrivate: []string{u.Host}}})
			return
		}
		var batch struct{ Candidates []candidate.Candidate }
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
		}
		posted = append(posted, batch.Candidates...)
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	worker, err := New(server.URL, "test-key", extractFunc(func(string, []byte) (string, string, error) { return "Title", "Text", nil }))
	if err != nil {
		t.Fatal(err)
	}
	result, err := worker.RunOnce(context.Background())
	if err != nil || result.Candidates != 1 || hits.Load() != MaxItems || len(posted) != 1 || len(posted[0].Aliases) != 100 {
		t.Fatal(result, err, hits.Load(), len(posted))
	}
	if problems := candidate.Validate(posted[0]); len(problems) > 0 {
		t.Fatal(problems)
	}
}

func TestPlainTextKeepsParagraphs(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"First  para\nwraps.\n\n  Second <b>para</b>.\r\n\r\nThird.", "First para wraps.\n\nSecond para .\n\nThird."},
		{"One line\nAnother line\n\n", "One line\n\nAnother line"},
		{"Only one paragraph.", "Only one paragraph."},
		{"Bell\x07 rings\n \t\nnext", "Bell rings\n\nnext"},
		{"\n\n \n", ""},
	} {
		got := plainText(tc.in)
		if got != tc.want {
			t.Errorf("plainText(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if got != "" {
			if problems := candidate.Validate(candidate.Candidate{Section: "news", CanonicalURL: "https://example.com/a", Title: "T", Outlet: "O", FetchedAt: time.Now(), State: "ok", Text: got}); len(problems) != 0 {
				t.Errorf("plainText(%q) fails validation: %v", tc.in, problems)
			}
		}
	}
	_, text, err := (Readability{}).Extract("https://example.com/report", []byte(`<html><body><article><p>`+strings.Repeat("The first paragraph reports the river level. ", 8)+`</p><p>`+strings.Repeat("The second paragraph quotes the authority. ", 8)+`</p></article></body></html>`))
	if err != nil || strings.Count(plainText(text), "\n\n") != 1 {
		t.Fatalf("Readability paragraphs lost: %q %v", plainText(text), err)
	}
}

// Feeds and pages on one approved private service may not send the worker to
// another: only the service's own feed and pages reach it.
func TestApprovedServiceOnlyReachedFromItself(t *testing.T) {
	var serviceHits atomic.Int32
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serviceHits.Add(1)
		fmt.Fprint(w, `<p>Private service page</p>`)
	}))
	defer service.Close()
	var origin string
	mux := http.NewServeMux()
	mux.HandleFunc("/feed", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Feed</title><link>%s</link><description>News</description><item><title>Into the service</title><link>%s/secret</link></item><item><title>Own story</title><link>%s/story</link></item></channel></rss>`, origin, service.URL, origin)
	})
	mux.HandleFunc("/story", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<html><head><link rel="amphtml" href="%s/amp"></head><body><p>Short.</p></body></html>`, service.URL)
	})
	site := httptest.NewServer(mux)
	defer site.Close()
	origin = site.URL
	s, _ := url.Parse(service.URL)
	o, _ := url.Parse(site.URL)
	var posted []candidate.Candidate
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: origin + "/feed"}}, Sections: []config.Section{{Key: "news"}}, Gather: config.Gather{AllowPrivate: []string{o.Host, s.Host}}})
			return
		}
		var batch struct{ Candidates []candidate.Candidate }
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
		}
		posted = append(posted, batch.Candidates...)
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	worker, err := New(server.URL, "test-key", extractFunc(func(string, []byte) (string, string, error) { return "Title", "Short.", nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := worker.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if serviceHits.Load() != 0 {
		t.Fatalf("worker reached the other approved service %d times", serviceHits.Load())
	}
	if len(posted) != 2 {
		t.Fatalf("posted %+v", posted)
	}
	for _, c := range posted {
		if strings.HasPrefix(c.CanonicalURL, service.URL) && c.State != "unavailable" {
			t.Fatalf("service link stored as %s", c.State)
		}
	}
}

// Paper-level sources feed every section that inherits them, not only the
// first (issue 29); a section with its own sources keeps exactly those.
func TestInheritedSourcesFeedEveryInheritingSection(t *testing.T) {
	ctx := context.Background()
	var origin string
	mux := http.NewServeMux()
	mux.HandleFunc("/paper-feed", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Paper Wire</title>
  <item><title>Council passes budget</title><link>%[1]s/a1</link></item>
  <item><title>Sports: home team wins final</title><link>%[1]s/a2</link></item>
  <item><title>Storm closes roads</title><link>%[1]s/a3</link></item>
  <item><title>Market opens higher</title><link>%[1]s/a4</link></item>
  <item><title>School board meets</title><link>%[1]s/a5</link></item>
  </channel></rss>`, origin)
	})
	mux.HandleFunc("/own-feed", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Own Wire</title>
  <item><title>Own story</title><link>%[1]s/own</link></item>
  <item><title>Shared story</title><link>%[1]s/a3</link></item>
  </channel></rss>`, origin)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "page") })
	site := httptest.NewServer(mux)
	defer site.Close()
	origin = site.URL
	parsed, _ := url.Parse(origin)
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, key, err := keys.Issue(ctx, db, "daily", "worker", auth.Read, auth.Gather)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := auth.Authenticate(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Gather: config.Gather{AllowPrivate: []string{parsed.Host}}, Papers: []config.Paper{{ID: "daily", Sources: []config.Source{{Feed: origin + "/paper-feed"}}, Sections: []config.Section{
		{Key: "own", Title: "Own", Sources: []config.Source{{Feed: origin + "/own-feed"}}},
		{Key: "news", Title: "News", Required: true},
		{Key: "sports", Title: "Sports", Required: true},
		{Key: "weather", Title: "Weather"},
	}, RetentionDays: 14}}}
	server := httptest.NewServer((&api.Server{Store: db, Config: func() *config.Config { return cfg }}).Handler())
	defer server.Close()
	w, err := New(server.URL, key, extractFunc(func(_ string, _ []byte) (string, string, error) { return "", "Source reporting.", nil }))
	if err != nil {
		t.Fatal(err)
	}
	result, err := w.RunOnce(ctx)
	if err != nil || result.Candidates != 6 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	sections := map[string][]string{}
	for _, key := range []string{"own", "news", "sports", "weather"} {
		list, err := db.Candidates(ctx, scope, key, time.Time{})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list {
			sections[key] = append(sections[key], strings.TrimPrefix(c.CanonicalURL, origin))
		}
	}
	// The section with its own sources is gathered first and keeps what it saw.
	if got := strings.Join(sections["own"], ","); !strings.Contains(got, "/own") || !strings.Contains(got, "/a3") || len(sections["own"]) != 2 {
		t.Fatalf("own = %v", sections["own"])
	}
	for _, key := range []string{"news", "sports", "weather"} {
		if len(sections[key]) == 0 {
			t.Errorf("inheriting section %s has no candidates: %v", key, sections)
		}
	}
	if !strings.Contains(strings.Join(sections["sports"], ","), "/a2") {
		t.Errorf("a headline naming a section goes to it: %v", sections)
	}
}

func TestResolvedGoogleNewsLinkNamesThePublisher(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"https://jsonfeed.org/version/1.1","title":"","items":[{"id":"2","url":"https://news.google.com/rss/articles/example","title":"Via search"}]}`)
	}))
	defer feed.Close()
	fp, _ := url.Parse(feed.URL)
	var got []candidate.Candidate
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: feed.URL}}, Sections: []config.Section{{Key: "news"}}, Gather: config.Gather{AllowPrivate: []string{fp.Host}}})
			return
		}
		var batch struct{ Candidates []candidate.Candidate }
		json.NewDecoder(r.Body).Decode(&batch)
		got = append(got, batch.Candidates...)
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	w, err := New(server.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Resolve = func(context.Context, *http.Client, string) (string, error) {
		return "https://publisher.invalid/story", nil
	}
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].CanonicalURL != "https://publisher.invalid/story" || got[0].Outlet != "publisher.invalid" {
		t.Fatalf("%+v", got)
	}
}

func TestRedirectedFeedItemsAreAuthorizedFromWhereTheyCameFrom(t *testing.T) {
	network := testhttp.New()
	var secretHits atomic.Int32
	// Names, not IP literals, so the guard checks them as hosts; the test
	// transport maps them onto the in-memory servers.
	const serviceURL, publicURL = "http://service.test", "http://public.test"
	// The approved private service redirects its feed to a public site, whose
	// items must not reach back into the service.
	service := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/feed":
			http.Redirect(w, r, publicURL+"/feed", http.StatusFound)
		default:
			secretHits.Add(1)
			fmt.Fprint(w, `<p>Private service page</p>`)
		}
	}))
	defer service.Close()
	public := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><channel><title>Public</title><link>%s</link><description>News</description><item><title>Into the service</title><link>%s/secret</link></item></channel></rss>`, publicURL, serviceURL)
	}))
	defer public.Close()
	hosts := map[string]string{"service.test:80": service.Listener.Addr().String(), "public.test:80": public.Listener.Addr().String()}
	base := network.Transport()
	dial := base.DialContext
	base.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		if mapped, ok := hosts[address]; ok {
			address = mapped
		}
		return dial(ctx, network, address)
	}
	saved := newClient
	t.Cleanup(func() { newClient = saved })
	newClient = func(allow fetch.Allow) *http.Client {
		c := fetch.New(allow)
		c.Transport = base
		return c
	}
	var posted []candidate.Candidate
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: serviceURL + "/feed"}}, Sections: []config.Section{{Key: "news"}}, Gather: config.Gather{AllowPrivate: []string{"service.test:80"}}})
			return
		}
		var batch struct{ Candidates []candidate.Candidate }
		json.NewDecoder(r.Body).Decode(&batch)
		posted = append(posted, batch.Candidates...)
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	w, err := New(server.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if secretHits.Load() != 0 || len(posted) != 1 || posted[0].State != "unavailable" {
		t.Fatalf("hits=%d posted=%+v", secretHits.Load(), posted)
	}
}

func TestOlderServerWithoutReportingEndpoints(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"version":"https://jsonfeed.org/version/1.1","title":"Feed","items":[{"id":"1","url":"https://publisher.invalid/story","title":"Story"},{"id":"2","url":"https://publisher.invalid/dropped","title":"Sponsored: drop me"}]}`)
	}))
	defer feed.Close()
	fp, _ := url.Parse(feed.URL)
	reported := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET":
			json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: feed.URL}}, Sections: []config.Section{{Key: "news"}}, Gather: config.Gather{AllowPrivate: []string{fp.Host}}, Filters: &config.Filters{BlockedKeywords: []string{"Sponsored"}}})
		case strings.HasPrefix(r.URL.Path, "/api/v1/gather/"):
			reported++
			http.NotFound(w, r)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer server.Close()
	w, err := New(server.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.RunOnce(context.Background()); err != nil || reported == 0 {
		t.Fatal(err, reported)
	}
}

func TestGoogleNewsItemsCreditThePublisherNotTheFeed(t *testing.T) {
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>Science - Google News</title>
<item><title>Comet lights up the sky - The Daily Planet</title><link>https://news.google.com/rss/articles/a</link><source url="https://planet.invalid">The Daily Planet</source></item>
<item><title>Rover finds water - Mars - Red Gazette</title><link>https://news.google.com/rss/articles/b</link></item>
<item><title>Untitled find</title><link>https://news.google.com/rss/articles/c</link></item>
</channel></rss>`)
	}))
	defer feed.Close()
	fp, _ := url.Parse(feed.URL)
	var got []candidate.Candidate
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			json.NewEncoder(w).Encode(Paper{Sources: []config.Source{{Feed: feed.URL}}, Sections: []config.Section{{Key: "news"}}, Gather: config.Gather{AllowPrivate: []string{fp.Host}}})
			return
		}
		var batch struct{ Candidates []candidate.Candidate }
		json.NewDecoder(r.Body).Decode(&batch)
		got = append(got, batch.Candidates...)
		fmt.Fprint(w, `{}`)
	}))
	defer server.Close()
	w, err := New(server.URL, "test-key", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.Resolve = func(_ context.Context, _ *http.Client, link string) (string, error) {
		return "https://publisher-" + link[len(link)-1:] + ".invalid/story", nil
	}
	if _, err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"https://publisher-a.invalid/story": {"The Daily Planet", "Comet lights up the sky"},
		"https://publisher-b.invalid/story": {"Red Gazette", "Rover finds water - Mars"},
		"https://publisher-c.invalid/story": {"publisher-c.invalid", "Untitled find"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d candidates: %+v", len(got), got)
	}
	for _, c := range got {
		w, ok := want[c.CanonicalURL]
		if !ok || c.Outlet != w[0] || c.Title != w[1] {
			t.Errorf("%s: outlet %q title %q, want %q %q", c.CanonicalURL, c.Outlet, c.Title, w[0], w[1])
		}
	}
}

func TestParseFeedKeepsTheRSSSourceElement(t *testing.T) {
	f, err := parseFeed([]byte(`<rss version="2.0"><channel><title>My Blog</title><item><title>A - B</title><link>https://blog.invalid/a</link><source url="https://x.invalid">Elsewhere</source></item></channel></rss>`))
	if err != nil {
		t.Fatal(err)
	}
	if got := f.Items[0].Custom[sourceKey]; got != "Elsewhere" {
		t.Fatalf("source = %q", got)
	}
	if isGoogleNews(f.Items[0].Link) {
		t.Fatal("a publisher's own link is not a Google News item")
	}
}
