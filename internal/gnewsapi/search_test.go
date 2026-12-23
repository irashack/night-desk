package gnewsapi

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type transport func(*http.Request) (*http.Response, error)

func (f transport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestGNewsSearch(t *testing.T) {
	const key = "fictional-key"
	const query = `"high-speed rail" OR transit`
	now := time.Date(2026, 10, 10, 15, 0, 0, 0, time.FixedZone("east", 3*3600))
	calls := 0
	client := Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		calls++
		q := r.URL.Query()
		if r.Method != "GET" || r.URL.Scheme != "https" || r.URL.Host != "gnews.io" || r.URL.Path != "/api/v4/search" || r.Header.Get("X-Api-Key") != key || strings.Contains(r.URL.String(), key) {
			t.Fatal("wrong endpoint or credential handling")
		}
		if len(q) != 5 || q.Get("q") != query || q.Get("max") != "10" || q.Get("sortby") != "publishedAt" || q.Get("from") != "2026-10-08T12:00:00Z" || q.Get("lang") != "fr" {
			t.Fatal("incorrect search parameters")
		}
		const body = `{"articles":[
		{"title":" Trains ","url":"https://paper.example/news","source":{"name":"The Paper"},"publishedAt":"2026-10-10T01:00:00+01:00","content":"fictional-key","description":"ignored"},
		{"title":"Rail","url":"http://local.example/trains","publishedAt":"2026-10-08T12:00:00Z"},
		{"title":"Future","url":"https://paper.example/a","publishedAt":"2026-10-10T12:00:01Z"},
		{"title":"Old","url":"https://paper.example/b","publishedAt":"2026-10-08T11:59:59Z"},
		{"title":"Undated","url":"https://paper.example/c"},
		{"title":"Invalid","url":"file:///local","publishedAt":"2026-10-09T12:00:00Z"},
		{"title":"Userinfo","url":"https://user@paper.example","publishedAt":"2026-10-09T12:00:00Z"},
		{"title":"Leak","url":"https://paper.example/?a=%&b=fictional%252Dkey","publishedAt":"2026-10-09T12:00:00Z"},
		{"title":"fictional-key","url":"https://paper.example/d","publishedAt":"2026-10-09T12:00:00Z"},
		{"title":"Leak","url":"https://paper.example/e","publishedAt":"2026-10-09T12:00:00Z","source":{"name":"%66ictional-key"}}
		]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	got, status := client.Search(t.Context(), key, query, Language("fr-CA"), now)
	if calls != 1 || status != OK || len(got) != 2 || got[0].Title != "Trains" || got[0].URL != "https://paper.example/news" || got[0].Outlet != "The Paper" || got[0].PublishedAt != now.UTC().Add(-12*time.Hour) || got[1].Outlet != "local.example" {
		t.Fatal("incorrect normalization or unsafe hit returned", status, len(got))
	}
	if _, status := client.Search(t.Context(), "", query, "", now); status != NotDue || calls != 1 {
		t.Fatal("disabled search sent")
	}
}

func TestGNewsFailures(t *testing.T) {
	for _, tc := range []struct {
		code       int
		body, want string
	}{
		{0, "", Unavailable},
		{302, "", Unavailable},
		{400, "", Rejected},
		{401, "", Rejected},
		{403, `{"errors":["Your account's email address isn't verified."]}`, Rejected},
		{403, `{"errors":["Daily quota used up"]}`, QuotaUsed},
		{403, "", QuotaUsed},
		{429, "", RateLimited},
		{500, "", Unavailable},
		{200, "{}", Unavailable},
		{200, `{"articles":[{},{},{},{},{},{},{},{},{},{},{}]}`, Unavailable},
		{200, strings.Repeat(" ", 1<<20) + `{"articles":[]}`, Unavailable},
		{200, `{"articles":[]}`, OK},
	} {
		calls := 0
		client := Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			calls++
			if calls > 1 || r.URL.Query().Has("lang") {
				t.Fatal("redirect, retry or unsupported language")
			}
			if tc.code == 0 {
				return nil, errors.New("fictional-key")
			}
			h := http.Header{"Location": {"https://elsewhere.example/fictional-key"}}
			return &http.Response{StatusCode: tc.code, Header: h, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		hits, status := client.Search(t.Context(), "fictional-key", "trains", Language("zz-ZZ"), time.Now())
		if calls != 1 || status != tc.want || len(hits) != 0 {
			t.Fatalf("HTTP %d: got %s, want %s", tc.code, status, tc.want)
		}
	}
}
