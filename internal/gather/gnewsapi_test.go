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
	"sync"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/fetch"
)

type gnewsDesk struct {
	w        *Worker
	now      *time.Time
	paper    Paper
	reply    string // the endpoint's JSON
	status   int
	searches int
	posted   []candidate.Candidate
	pages    map[string]int
	onSearch func()
}

// newGNewsDesk is a worker with an invented server and invented publishers:
// every host resolves to one local site.
func newGNewsDesk(t *testing.T) *gnewsDesk {
	t.Helper()
	d := &gnewsDesk{pages: map[string]int{}, status: 200}
	var mu sync.Mutex // pages are fetched in parallel
	w, site, _, now := testWorker(t, http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Error("a credential reached a publisher")
		}
		mu.Lock()
		d.pages[r.Host+r.URL.Path]++
		mu.Unlock()
		if r.URL.Path == "/feed" {
			fmt.Fprint(rw, `<rss version="2.0"><channel><title>Feed Wire</title><item><title>Shared story</title><link>http://daily.example/shared</link></item></channel></rss>`)
			return
		}
		fmt.Fprint(rw, long)
	}))
	d.w, d.now = w, now
	w.Groups = func([]string) [][]int { return nil }
	siteURL, _ := url.Parse(site.URL)
	saved := newClient
	t.Cleanup(func() { newClient = saved })
	newClient = func(allow fetch.Allow) *http.Client {
		c := fetch.New(allow)
		c.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, siteURL.Host)
		}}
		return c
	}
	d.paper = Paper{GNewsAPI: true, Sources: []config.Source{{Feed: "http://wire.example/feed"}}, Sections: []config.Section{
		{Key: "own", Title: "Own", Sources: []config.Source{}}, {Key: "news", Title: "News"}, {Key: "games", Title: "Games"},
	}}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/paper":
			json.NewEncoder(rw).Encode(d.paper)
		case "/api/v1/gather/gnews":
			d.searches++
			if r.Method != "POST" || r.ContentLength > 0 {
				t.Errorf("search request: %s with %d bytes", r.Method, r.ContentLength)
			}
			if d.onSearch != nil {
				d.onSearch()
			}
			rw.WriteHeader(d.status)
			fmt.Fprint(rw, d.reply)
		case "/api/v1/candidates":
			var batch struct{ Candidates []candidate.Candidate }
			if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
			d.posted = append(d.posted, batch.Candidates...)
			fmt.Fprint(rw, `{}`)
		default:
			fmt.Fprint(rw, `{}`)
		}
	}))
	t.Cleanup(server.Close)
	w.server = server.URL
	return d
}

func (d *gnewsDesk) run(t *testing.T) Result {
	t.Helper()
	d.posted = nil
	result, err := d.w.RunOnce(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func (d *gnewsDesk) links(origin string) string {
	out := []string{}
	for _, c := range d.posted {
		if c.Origin == origin {
			out = append(out, c.CanonicalURL)
		}
	}
	return strings.Join(out, " ")
}

func hit(title, link, at string) string {
	return fmt.Sprintf(`{"title":%q,"url":%q,"outlet":"Daily","published_at":%q}`, title, link, at)
}

func okReply(search, section string, hits ...string) string {
	return fmt.Sprintf(`{"status":"ok","search":%q,"section":%q,"articles":[%s]}`, search, section, strings.Join(hits, ","))
}

const late = "2026-11-01T23:30:00Z" // 12.5 hours before the test clock

func TestGNewsOffMakesNoRequest(t *testing.T) {
	d := newGNewsDesk(t)
	d.paper.GNewsAPI = false
	result := d.run(t)
	if d.searches != 0 || result.GNews != (GNewsSearch{}) || result.GNews.Notice() != "" {
		t.Fatalf("searches=%d result=%+v", d.searches, result.GNews)
	}
	body, _ := json.Marshal(d.posted)
	if len(d.posted) != 1 || strings.Contains(string(body), "origin") {
		t.Fatalf("ordinary candidates changed: %s", body)
	}
}

func TestGNewsHitsKeepTheirRealTime(t *testing.T) {
	d := newGNewsDesk(t)
	d.paper.Filters = &config.Filters{BlockedOutlets: []string{"blocked.example"}}
	d.reply = okReply("s1", "games",
		hit("Chess final decided", "http://daily.example/chess", late),
		hit("Shared story", "http://daily.example/shared", late),
		hit("From tomorrow", "http://daily.example/future", "2026-11-03T00:00:00Z"),
		hit("Blocked", "http://blocked.example/a", late),
		hit("Bad link", "javascript:alert(1)", late),
		`{"title":"No time","url":"http://daily.example/undated","outlet":"Daily"}`)
	result := d.run(t)
	if d.links(candidate.OriginGNewsAPI) != "http://daily.example/chess" || d.links("") != "http://daily.example/shared" {
		t.Fatalf("posted %+v", d.posted)
	}
	if result.GNews.Hits != 1 || result.Dropped["blocked_outlet"] != 1 {
		t.Fatalf("result %+v", result)
	}
	for _, c := range d.posted {
		if c.Origin == "" {
			continue
		}
		if c.Section != "games" || c.State != "ok" || c.Outlet != "Daily" || c.PublishedAt.Format(time.RFC3339) != late || !c.FetchedAt.After(*c.PublishedAt) {
			t.Fatalf("hit %+v", c)
		}
	}
	if d.pages["daily.example/shared"] != 1 {
		t.Fatal("a story found twice was fetched twice")
	}
}

func TestGNewsSections(t *testing.T) {
	for _, tc := range []struct {
		name, section, want string
		sections            []config.Section
	}{
		{name: "placed among inheriting sections", want: "games"},
		{name: "named section with its own sources", section: "own", want: "own"},
		{name: "section since removed", section: "gone"},
		{name: "nothing inherits", sections: []config.Section{{Key: "own", Title: "Own", Sources: []config.Source{}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newGNewsDesk(t)
			if tc.sections != nil {
				d.paper.Sections = tc.sections
			}
			d.reply = okReply("s1", tc.section, hit("Games open today", "http://daily.example/a", late))
			d.run(t)
			got := ""
			for _, c := range d.posted {
				if c.Origin != "" {
					got = c.Section
					if c.SectionFixed != (tc.section != "") {
						t.Errorf("section_fixed = %v", c.SectionFixed)
					}
				}
			}
			if got != tc.want {
				t.Fatalf("section %q, want %q", got, tc.want)
			}
		})
	}
}

func TestGNewsNeverReachesAnApprovedPrivateService(t *testing.T) {
	d := newGNewsDesk(t)
	d.paper.Gather.AllowPrivate = []string{"service.example:80", "gnews.io:443"}
	d.reply = okReply("s1", "news", hit("Inside", "http://service.example/private", late), hit("Provider", "https://gnews.io/private", late))
	result := d.run(t)
	if d.pages["service.example/private"] != 0 || result.Unavailable != 2 || len(result.Health) != 1 {
		t.Fatal("a GNews link reached an approved private service")
	}
}

func TestGNewsRefusalsLeaveThePaperAlone(t *testing.T) {
	for _, tc := range []struct{ reply, notice string }{
		{`{"status":"not_due","retry_at":"2026-11-02T14:00:00Z","articles":[]}`, ""},
		{`{"status":"quota_used","retry_at":"2026-11-03T00:00:00Z","articles":[]}`, "GNews: today's requests are used up; next search after 2026-11-03 00:00 UTC"},
		{`{"status":"rate_limited","articles":[]}`, "GNews: asked to slow down"},
		{`{"status":"rejected","articles":[]}`, "GNews: the key, account or search was refused"},
		{`{"status":"unavailable","articles":[]}`, "GNews: search unavailable"},
	} {
		d := newGNewsDesk(t)
		d.reply = tc.reply
		result := d.run(t)
		if got := result.GNews.Notice(); got != tc.notice {
			t.Errorf("notice %q, want %q", got, tc.notice)
		}
		if result.Candidates != 1 || result.FeedFailures != 0 {
			t.Errorf("feeds affected: %+v", result)
		}
	}
	// An older server has no such endpoint; that is not an error.
	d := newGNewsDesk(t)
	d.status = http.StatusNotFound
	if result := d.run(t); result.Candidates != 1 {
		t.Fatalf("%+v", result)
	}
	// Any other failure is reported, and the feeds' candidates are stored.
	d = newGNewsDesk(t)
	d.status = http.StatusInternalServerError
	result, err := d.w.RunOnce(context.Background())
	if err == nil || err.Error() != "GNews search could not be requested" || result.Candidates != 1 {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestGNewsHitsCutOffByDraftingDoNotForceAnotherPass(t *testing.T) {
	d := newGNewsDesk(t)
	deadline := "07:00"
	d.paper.AgentRole, d.paper.Deadline, d.paper.DraftLead, d.paper.Timezone = "none", &deadline, "1h", "UTC"
	*d.now = time.Date(2026, 11, 2, 5, 59, 0, 0, time.UTC)
	d.paper.Sources = nil
	d.reply = okReply("s1", "news", hit("Late hit", "http://daily.example/late", "2026-11-01T12:00:00Z"))
	d.onSearch = func() { *d.now = time.Date(2026, 11, 2, 6, 0, 0, 0, time.UTC) }
	result := d.run(t)
	if result.Deferred != 0 || result.GNews.Skipped != 1 || result.GNews.Hits != 0 || len(d.posted) != 0 {
		t.Fatalf("%+v posted=%+v", result, d.posted)
	}
}

func TestGNewsSnapshotsAreReusedThenForgotten(t *testing.T) {
	d := newGNewsDesk(t)
	d.paper.Sources = nil
	first := hit("A", "http://daily.example/a", late)
	d.reply = okReply("s1", "news", first)
	d.run(t)
	d.reply = `{"status":"not_due","articles":[]}`
	d.run(t)
	if len(d.w.snapshots) != 1 {
		t.Fatal("a search that did not run dropped its stories")
	}
	d.reply = okReply("s1", "news", first)
	d.run(t)
	if d.pages["daily.example/a"] != 1 {
		t.Fatal("a stored page was fetched again")
	}
	d.reply = okReply("s1", "news")
	d.run(t)
	if len(d.w.snapshots) != 0 {
		t.Fatal("stories the search no longer returns stay in memory")
	}
}

func TestOnlyUnnamedGNewsSearchesOfferOtherSections(t *testing.T) {
	now := time.Date(2026, 11, 2, 12, 0, 0, 0, time.UTC)
	at := now.Add(-13 * time.Hour)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		list := []candidate.Candidate{}
		if r.URL.Query().Get("section") == "games" {
			for i, fixed := range []bool{true, false} {
				list = append(list, candidate.Candidate{ID: int64(i + 1), Section: "games", CanonicalURL: fmt.Sprintf("https://daily.example/%d", i), Outlet: "Daily", Title: "Story", Text: long, State: "ok", FetchedAt: now, PublishedAt: &at, Origin: candidate.OriginGNewsAPI, SectionFixed: fixed})
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"candidates": list})
	}))
	defer api.Close()
	w, _ := New(api.URL, "key", nil)
	w.now = func() time.Time { return now }
	got, err := w.draftCandidates(context.Background(), config.Paper{Sections: []config.Section{{Key: "games"}, {Key: "arts"}}}, false)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for _, c := range got {
		if fixed := c.ID == "1"; (len(c.Sections) == 0) != fixed {
			t.Errorf("candidate %s offers %v", c.ID, c.Sections)
		}
	}
}
