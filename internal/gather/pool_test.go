package gather

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/config"
)

// poolSite serves a feed of n items at /a/0.../a/{n-1} and counts each page's
// requests and the most in flight at once. slow holds each page open.
type poolSite struct {
	*httptest.Server
	mu               sync.Mutex
	hits             map[string]int
	inFlight, most   int
	slow             func(path string) time.Duration
	status           func(path string) int
	links            func() []string
	onPage           func(path string)
	feedTitle, title string
}

func newPoolSite(t *testing.T, n int) *poolSite {
	s := &poolSite{hits: map[string]int{}, slow: func(string) time.Duration { return 0 }, status: func(string) int { return 200 }, feedTitle: "Wire"}
	s.links = func() []string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf("%s/a/%d", s.URL, i))
		}
		return out
	}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/feed" {
			fmt.Fprintf(w, `<rss version="2.0"><channel><title>%s</title><link>%s</link><description>News</description>`, s.feedTitle, s.URL)
			for i, link := range s.links() {
				fmt.Fprintf(w, `<item><title>Item %d</title><link>%s</link></item>`, i, link)
			}
			fmt.Fprint(w, `</channel></rss>`)
			return
		}
		s.mu.Lock()
		s.hits[r.URL.Path]++
		s.inFlight++
		s.most = max(s.most, s.inFlight)
		s.mu.Unlock()
		time.Sleep(s.slow(r.URL.Path))
		if s.onPage != nil {
			s.onPage(r.URL.Path)
		}
		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()
		if code := s.status(r.URL.Path); code != 200 {
			w.WriteHeader(code)
			return
		}
		fmt.Fprintf(w, "Reporting for %s. %s", r.URL.Path, long)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *poolSite) hitsOf(path string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hits[path]
}

// poolServer is a Night Desk API that serves a paper reading site's feed and
// records each posted candidate. fail makes candidate posts fail.
type poolServer struct {
	*httptest.Server
	mu     sync.Mutex
	posted [][]candidate.Candidate
	fail   atomic.Bool
	// schedule is the paper's drafting schedule.
	schedule Paper
}

func newPoolServer(t *testing.T, site *poolSite) *poolServer {
	u, _ := url.Parse(site.URL)
	s := &poolServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			p := s.schedule
			p.Sources, p.Sections, p.Gather = []config.Source{{Feed: site.URL + "/feed"}}, []config.Section{{Key: "news"}}, config.Gather{AllowPrivate: []string{u.Host}}
			json.NewEncoder(w).Encode(p)
			return
		}
		if r.URL.Path != "/api/v1/candidates" {
			fmt.Fprint(w, `{}`)
			return
		}
		if s.fail.Load() {
			w.WriteHeader(500)
			return
		}
		var batch struct{ Candidates []candidate.Candidate }
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
		}
		s.mu.Lock()
		s.posted[len(s.posted)-1] = append(s.posted[len(s.posted)-1], batch.Candidates...)
		s.mu.Unlock()
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(s.Close)
	return s
}

// run starts a new run's record and runs the worker once.
func (s *poolServer) run(t *testing.T, w *Worker) (Result, []candidate.Candidate, error) {
	t.Helper()
	s.mu.Lock()
	s.posted = append(s.posted, nil)
	s.mu.Unlock()
	result, err := w.RunOnce(context.Background())
	s.mu.Lock()
	defer s.mu.Unlock()
	return result, s.posted[len(s.posted)-1], err
}

func poolWorker(t *testing.T, server *poolServer) *Worker {
	t.Helper()
	w, err := New(server.URL, "test-key", extractFunc(func(_ string, page []byte) (string, string, error) { return "", string(page), nil }))
	if err != nil {
		t.Fatal(err)
	}
	w.Groups = func([]string) [][]int { return nil }
	return w
}

func paths(list []candidate.Candidate) string {
	var out []string
	for _, c := range list {
		u, _ := url.Parse(c.CanonicalURL)
		out = append(out, u.Path)
	}
	return strings.Join(out, " ")
}

func TestArticlesFetchConcurrentlyWithinLimits(t *testing.T) {
	site := newPoolSite(t, 8)
	// Earlier items answer last, so arrival order is the reverse of feed order.
	site.slow = func(path string) time.Duration {
		var i int
		fmt.Sscanf(path, "/a/%d", &i)
		return time.Duration(8-i) * 15 * time.Millisecond
	}
	server := newPoolServer(t, site)
	for _, tc := range []struct{ concurrency, perHost, want int }{{0, 0, DefaultPerHost}, {8, 3, 3}, {2, 8, 2}} {
		site.mu.Lock()
		site.most = 0
		site.mu.Unlock()
		w := poolWorker(t, server)
		w.Concurrency, w.PerHost = tc.concurrency, tc.perHost
		result, posted, err := server.run(t, w)
		if err != nil || result.Candidates != 8 || result.Deferred != 0 {
			t.Fatalf("%+v: %+v %v", tc, result, err)
		}
		site.mu.Lock()
		most := site.most
		site.mu.Unlock()
		if most != tc.want {
			t.Errorf("concurrency %d per host %d: %d pages in flight at most, want %d", tc.concurrency, tc.perHost, most, tc.want)
		}
		// Candidates keep feed order whatever order the pages arrived in.
		if got := paths(posted); got != "/a/0 /a/1 /a/2 /a/3 /a/4 /a/5 /a/6 /a/7" {
			t.Errorf("posted in %s", got)
		}
		for _, c := range posted {
			if c.State != "ok" || !strings.Contains(c.Text, "Reporting for") {
				t.Errorf("%s: %+v", c.CanonicalURL, c)
			}
		}
	}
}

func TestStoredSnapshotsAreNotFetchedAgain(t *testing.T) {
	site := newPoolSite(t, 3)
	// /a/2 fails until it is fixed; a failed page is tried again next run.
	var fixed atomic.Bool
	site.status = func(path string) int {
		if path == "/a/2" && !fixed.Load() {
			return 404
		}
		return 200
	}
	server := newPoolServer(t, site)
	w := poolWorker(t, server)
	result, first, err := server.run(t, w)
	if err != nil || result.Candidates != 3 || result.Unavailable != 1 {
		t.Fatalf("%+v %v", result, err)
	}
	fixed.Store(true)
	result, second, err := server.run(t, w)
	if err != nil || result.Candidates != 3 || result.Unavailable != 0 {
		t.Fatalf("%+v %v", result, err)
	}
	for path, want := range map[string]int{"/a/0": 1, "/a/1": 1, "/a/2": 2} {
		if got := site.hitsOf(path); got != want {
			t.Errorf("%s fetched %d times, want %d", path, got, want)
		}
	}
	// A stored page is posted again from the worker's copy, unchanged, so the
	// server can still group it and refresh its aliases.
	if second[0].Text != first[0].Text || second[0].State != "ok" || !second[0].FetchedAt.Equal(first[0].FetchedAt) {
		t.Errorf("stored copy changed: %+v", second[0])
	}
	if result.Health == nil || len(result.Health) != 1 || result.Health[0].OK != 1 {
		t.Errorf("only the refetched page counts toward health: %+v", result.Health)
	}
	// An item that leaves the feed is forgotten; if it comes back it is fetched.
	all := site.links
	site.links = func() []string { return all()[1:] }
	if _, _, err := server.run(t, w); err != nil {
		t.Fatal(err)
	}
	site.links = all
	if _, _, err := server.run(t, w); err != nil {
		t.Fatal(err)
	}
	if got := site.hitsOf("/a/0"); got != 2 {
		t.Errorf("a returning item was fetched %d times in all, want 2", got)
	}
	if got := site.hitsOf("/a/1"); got != 1 {
		t.Errorf("an item that stayed was fetched %d times, want 1", got)
	}
	// Nothing is remembered from a run whose candidates were not stored.
	server.fail.Store(true)
	w2 := poolWorker(t, server)
	if _, _, err := server.run(t, w2); err == nil {
		t.Fatal("failed post must fail the run")
	}
	server.fail.Store(false)
	if _, _, err := server.run(t, w2); err != nil {
		t.Fatal(err)
	}
	if got := site.hitsOf("/a/1"); got != 3 {
		t.Errorf("after a failed post the page was fetched %d times in all, want 3", got)
	}
}

func TestStoredGoogleNewsSnapshotsSkipTheResolve(t *testing.T) {
	site := newPoolSite(t, 0)
	site.links = func() []string { return []string{"https://news.google.com/rss/articles/one"} }
	server := newPoolServer(t, site)
	w := poolWorker(t, server)
	var resolves atomic.Int32
	w.Resolve = func(context.Context, *http.Client, string) (string, error) {
		resolves.Add(1)
		return site.URL + "/a/0", nil
	}
	for range 2 {
		result, posted, err := server.run(t, w)
		if err != nil || result.Candidates != 1 || posted[0].State != "ok" || paths(posted) != "/a/0" {
			t.Fatalf("%+v %+v %v", result, posted, err)
		}
		if len(posted[0].Aliases) != 1 || posted[0].Aliases[0] != "https://news.google.com/rss/articles/one" {
			t.Errorf("aliases %v", posted[0].Aliases)
		}
	}
	if resolves.Load() != 1 || site.hitsOf("/a/0") != 1 {
		t.Errorf("resolved %d times, fetched %d times; want once each", resolves.Load(), site.hitsOf("/a/0"))
	}
}

func TestRunStopsStartingFetchesWhenDraftingOpens(t *testing.T) {
	site := newPoolSite(t, 4)
	server := newPoolServer(t, site)
	// A 06:00 Chicago deadline with a two-hour lead: drafting opens 10:00 UTC.
	deadline := "06:00"
	server.schedule = Paper{AgentRole: "none", Deadline: &deadline, DraftLead: "2h", Timezone: "America/Chicago"}
	opens := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	w := poolWorker(t, server)
	w.Concurrency = 1
	var clock atomic.Int64
	clock.Store(opens.Add(-time.Minute).UnixNano())
	w.now = func() time.Time { return time.Unix(0, clock.Load()).UTC() }
	// The window opens while the second page is being read.
	site.onPage = func(path string) {
		if path == "/a/1" {
			clock.Store(opens.UnixNano())
		}
	}
	result, posted, err := server.run(t, w)
	if err != nil || result.Candidates != 2 || result.Deferred != 2 || paths(posted) != "/a/0 /a/1" || !result.DraftOpens.IsZero() {
		t.Fatalf("%+v posted %s %v", result, paths(posted), err)
	}
	if site.hitsOf("/a/2")+site.hitsOf("/a/3") != 0 {
		t.Fatal("a page was fetched after drafting opened")
	}
	// The next pass, inside the window, gathers the rest without fetching the
	// first two again.
	result, posted, err = server.run(t, w)
	if err != nil || result.Candidates != 4 || result.Deferred != 0 || paths(posted) != "/a/0 /a/1 /a/2 /a/3" {
		t.Fatalf("%+v posted %s %v", result, paths(posted), err)
	}
	for i := range 4 {
		if got := site.hitsOf(fmt.Sprintf("/a/%d", i)); got != 1 {
			t.Errorf("/a/%d fetched %d times", i, got)
		}
	}
	// A run that starts just as drafting opens reads no feed at all, and
	// forgets none of that feed's stored pages.
	clock.Store(opens.Add(-time.Minute).UnixNano())
	site.onPage = nil
	w.now = func() time.Time {
		// The paper read sees the window ahead; every later check sees it open.
		now := time.Unix(0, clock.Load()).UTC()
		clock.Store(opens.UnixNano())
		return now
	}
	result, posted, err = server.run(t, w)
	if err != nil || result.Candidates != 0 || len(posted) != 0 {
		t.Fatalf("%+v %v %v", result, posted, err)
	}
	if _, _, err = server.run(t, w); err != nil {
		t.Fatal(err)
	}
	for i := range 4 {
		if got := site.hitsOf(fmt.Sprintf("/a/%d", i)); got != 1 {
			t.Errorf("/a/%d fetched %d times after an unread feed", i, got)
		}
	}
	// Before the window, the result says when it opens.
	w.now = func() time.Time { return opens.Add(-3 * time.Hour) }
	if result, _, err = server.run(t, w); err != nil || !result.DraftOpens.Equal(opens) || result.Deferred != 0 {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestDraftWindowOpens(t *testing.T) {
	deadline := "06:00"
	paper := func(role string) config.Paper {
		return config.Paper{AgentRole: role, Deadline: &deadline, DraftLead: "2h", Timezone: "America/Chicago"}
	}
	// 06:00 deadline with a two-hour lead in Chicago: drafting opens 04:00 CST.
	opens := time.Date(2026, 11, 2, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		paper config.Paper
		now   time.Time
		want  time.Time
	}{
		{"before the window", paper("none"), opens.Add(-time.Hour), opens},
		{"a reviewed paper", paper("reviewer"), opens.Add(-time.Hour), opens},
		{"inside the window", paper("none"), opens.Add(time.Minute), time.Time{}},
		{"an agent writes the paper", paper("author"), opens.Add(-time.Hour), time.Time{}},
		{"no deadline", config.Paper{AgentRole: "none", Timezone: "America/Chicago"}, opens.Add(-time.Hour), time.Time{}},
	} {
		if got := draftWindowOpens(tc.paper, tc.now); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
}
