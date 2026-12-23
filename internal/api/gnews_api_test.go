package api_test

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/api"
	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/gnewsapi"
	"github.com/irashack/night-desk/internal/keys"
)

type gnewsTransport func(*http.Request) *http.Response

func (f gnewsTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req), nil
}

func TestGNewsWorkerEndpoint(t *testing.T) {
	a := setup(t, nil)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yaml")
	const example = `server:
  gnews_api: {key_file: search-credential}
  listen: "127.0.0.1:8080"
  public_base_url: https://paper.example
  data_dir: data
papers:
- id: daily
  masthead: Daily
  timezone: UTC
  latitude: 0
  longitude: 0
  look: broadsheet
  sections: [{key: games, title: Games}]
  gnews_api: [{query: chess, section: games}]
- id: other
  masthead: Weekly
  timezone: UTC
  latitude: 0
  longitude: 0
  look: broadsheet
  sections: [{key: arts, title: Arts}]
  locale: de-DE
  gnews_api: [{query: opera}]
`
	for file, data := range map[string]string{path: example, filepath.Join(dir, "search-credential"): t.Name()} {
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	_, other, err := keys.Issue(t.Context(), a.db, "other", "other", auth.Read, auth.Gather)
	if err != nil {
		t.Fatal(err)
	}
	_, read, err := keys.Issue(t.Context(), a.db, "daily", "read", auth.Read)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)
	calls := 0
	transport := gnewsTransport(func(r *http.Request) *http.Response {
		calls++
		q := r.URL.Query()
		body := `{"articles":[]}`
		code := 200
		switch calls {
		case 1:
			if q.Get("q") != "chess" || q.Get("lang") != "en" {
				t.Fatal("wrong search for daily")
			}
			body = `{"articles":[{"url":"https://publisher.example/story","title":"A tournament","publishedAt":"2026-10-02T00:00:00Z"}]}`
		case 2:
			if q.Get("q") != "opera" || q.Get("lang") != "de" {
				t.Fatal("wrong search for other")
			}
		case 3:
			code = http.StatusTooManyRequests
		case 4:
			code, body = 403, `{"errors":["quota used up for `+t.Name()+`"]}`
		default:
			t.Fatal("unexpected search")
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}
	})
	a.handler = (&api.Server{Store: a.db, Config: func() *config.Config { return cfg }, Now: func() time.Time { return now }, GNews: gnewsapi.Client{Transport: transport}}).Handler()
	const endpoint = "/api/v1/gather/gnews"
	check := func(method, path, key, body string, want int) string {
		t.Helper()
		w := a.request(method, path, body, key)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, want)
		}
		raw := w.Body.String()
		for _, forbidden := range []string{t.Name(), "search-credential", "chess", "opera", "quota used up"} {
			if strings.Contains(raw, forbidden) {
				t.Fatal("provider or configuration data exposed")
			}
		}
		return raw
	}
	flag := func(enabled bool) {
		t.Helper()
		raw := check("GET", "/api/v1/paper", a.key, "", 200)
		if strings.Contains(raw, `"gnews_api"`) != enabled || (enabled && !strings.Contains(raw, `"gnews_api":true`)) {
			t.Fatal("incorrect availability")
		}
	}
	post := func(key, want string) gnewsapi.Result {
		t.Helper()
		raw := check("POST", endpoint, key, "", 200)
		var got gnewsapi.Result
		if err := json.Unmarshal([]byte(raw), &got); err != nil || got.Articles == nil || got.Status != want {
			t.Fatalf("want %s, got %s", want, raw)
		}
		if want != gnewsapi.OK && (len(got.Articles) != 0 || got.Search != "" || got.Section != "") {
			t.Fatal("failed search returned data")
		}
		return got
	}
	credential := cfg.Server.GNewsAPI
	cfg.Server.GNewsAPI = nil
	flag(false)
	post(a.key, gnewsapi.NotDue)
	cfg.Server.GNewsAPI = credential
	cfg.Papers[0].Sections[0].Key = "removed"
	flag(false)
	post(a.key, gnewsapi.NotDue)
	cfg.Papers[0].Sections[0].Key = "games"
	flag(true)
	check("POST", endpoint, "", "", 401)
	check("POST", endpoint, read, "", 403)
	for _, raw := range []string{check("POST", endpoint, a.key, `{"paper":"other"}`, 200), check("POST", endpoint+"?q=anything", a.key, "", 200)} {
		if !strings.Contains(raw, `"rejected"`) {
			t.Fatal("accepted caller input")
		}
	}
	if calls != 0 {
		t.Fatal("spent quota before authorized request")
	}
	got := post(a.key, gnewsapi.OK)
	if got.Search != gnewsapi.ID("daily", "games", "chess", "en") || got.Section != "games" || len(got.Articles) != 1 || got.Articles[0].PublishedAt != now.Add(-12*time.Hour) {
		t.Fatal(got)
	}
	post(a.key, gnewsapi.NotDue)
	if got := post(other, gnewsapi.NotDue); got.RetryAt != now.Add(time.Second) {
		t.Fatal(got)
	}
	now = now.Add(time.Second)
	got = post(other, gnewsapi.OK)
	if got.Search != gnewsapi.ID("other", "", "opera", "de") || got.Section != "" || len(got.Articles) != 0 {
		t.Fatal(got)
	}
	now = now.Add(2 * time.Hour)
	if got := post(a.key, gnewsapi.RateLimited); got.RetryAt != now.Add(time.Minute) {
		t.Fatal(got)
	}
	if got := post(other, gnewsapi.NotDue); got.RetryAt != now.Add(time.Minute) {
		t.Fatal(got)
	}
	now = now.Add(time.Minute)
	post(other, gnewsapi.QuotaUsed)
	for _, key := range []string{a.key, other} {
		if got := post(key, gnewsapi.QuotaUsed); got.RetryAt != time.Date(2026, 10, 3, 0, 0, 0, 0, time.UTC) {
			t.Fatal(got)
		}
	}
	if calls != 4 {
		t.Fatal(calls)
	}
}
