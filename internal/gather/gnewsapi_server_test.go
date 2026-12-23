package gather

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/api"
	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/fetch"
	"github.com/irashack/night-desk/internal/gnewsapi"
	"github.com/irashack/night-desk/internal/keys"
	"github.com/irashack/night-desk/internal/model"
	"github.com/irashack/night-desk/internal/store"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The worker and the server together, with an invented GNews and publisher:
// two papers share one key, and a hit reaches the right paper with its time.
func TestGNewsWorkerAndServerTogether(t *testing.T) {
	ctx := context.Background()
	const credential = "invented-gnews-credential"
	publisher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "" || strings.Contains(r.URL.String(), credential) {
			t.Error("the GNews key reached a publisher")
		}
		io.WriteString(w, long)
	}))
	defer publisher.Close()
	target, _ := url.Parse(publisher.URL)
	saved := newClient
	t.Cleanup(func() { newClient = saved })
	newClient = func(allow fetch.Allow) *http.Client {
		c := fetch.New(allow)
		c.Transport = &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, target.Host)
		}}
		return c
	}

	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yaml")
	const yaml = `server:
  listen: "127.0.0.1:8080"
  public_base_url: https://paper.example
  data_dir: data
  gnews_api: {key_file: gnews-key}
papers:
- {id: daily, masthead: Daily, timezone: UTC, latitude: 0, longitude: 0, look: broadsheet, sections: [{key: games, title: Games}], gnews_api: [{query: chess, section: games}]}
- {id: other, masthead: Other, timezone: UTC, latitude: 0, longitude: 0, look: broadsheet, sections: [{key: arts, title: Arts}], gnews_api: [{query: opera}]}
`
	for name, data := range map[string]string{path: yaml, filepath.Join(dir, "gnews-key"): credential} {
		if err = os.WriteFile(name, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if now.Hour() == 23 {
		now = now.Add(-2 * time.Hour) // stay clear of the daily reset
	}
	published := now.Add(-13 * time.Hour)
	searches := []string{}
	gnews := transportFunc(func(r *http.Request) (*http.Response, error) {
		searches = append(searches, r.URL.Query().Get("q"))
		q := r.URL.Query().Get("q")
		page := `{"totalArticles":1,"articles":[{"title":"About ` + q + `","description":"d","content":"c","url":"http://publisher.example/` + q + `","publishedAt":"` + published.Format(time.RFC3339) + `","source":{"name":"Publisher","url":"http://publisher.example"}}]}`
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(page))}, nil
	})
	server := httptest.NewServer((&api.Server{Store: db, Config: func() *config.Config { return cfg }, GNews: gnewsapi.Client{Transport: gnews}, Now: func() time.Time { return now }}).Handler())
	defer server.Close()

	run := func(paper string) (*Worker, func() Result, auth.PaperScope) {
		_, key, err := keys.Issue(ctx, db, paper, "worker", auth.Read, auth.Gather, auth.Draft)
		if err != nil {
			t.Fatal(err)
		}
		scope, err := auth.Authenticate(ctx, db, key)
		if err != nil {
			t.Fatal(err)
		}
		w, err := New(server.URL, key, extractFunc(func(_ string, page []byte) (string, string, error) { return "", string(page), nil }))
		if err != nil {
			t.Fatal(err)
		}
		w.now = func() time.Time { return now }
		return w, func() Result {
			result, err := w.RunOnce(ctx)
			if err != nil {
				t.Fatal(paper, err)
			}
			return result
		}, scope
	}
	daily, runDaily, dailyScope := run("daily")
	_, runOther, otherScope := run("other")
	if result := runDaily(); result.GNews.Status != "ok" || result.Candidates != 1 {
		t.Fatalf("daily %+v", result)
	}
	// The other paper asks in the same second: it waits, without a warning.
	if result := runOther(); result.GNews.Status == "ok" || result.GNews.Notice() != "" {
		t.Errorf("same second: %+v, notice %q", result.GNews, result.GNews.Notice())
	}
	now = now.Add(time.Minute)
	if result := runOther(); result.GNews.Status != "ok" || result.Candidates != 1 {
		t.Fatalf("other %+v", result)
	}
	if result := runDaily(); result.GNews.Status != "not_due" || len(searches) != 2 {
		t.Fatalf("again %+v after %v", result.GNews, searches)
	}
	for _, tc := range []struct {
		scope      auth.PaperScope
		section, q string
	}{{dailyScope, "games", "chess"}, {otherScope, "arts", "opera"}} {
		list, err := db.Candidates(ctx, tc.scope, "", time.Time{})
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
		c := list[0]
		if c.Section != tc.section || c.CanonicalURL != "http://publisher.example/"+tc.q || c.Outlet != "Publisher" || c.State != "ok" || c.Origin != candidate.OriginGNewsAPI || !c.PublishedAt.Equal(published) {
			t.Fatalf("candidate %+v", c)
		}
	}
	// The drafting pass reads the same paper response.
	if _, err = daily.DraftOnce(ctx, DraftConfig{}, model.Options{}, now); err != nil {
		t.Fatal(err)
	}
}
