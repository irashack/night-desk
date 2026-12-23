// Package gnewsapi searches the GNews API. Google News RSS is in internal/gnews.
package gnewsapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/irashack/night-desk/internal/fetch"
)

const (
	Timeout     = 10 * time.Second
	OK          = "ok"
	NotDue      = "not_due"
	QuotaUsed   = "quota_used"
	RateLimited = "rate_limited"
	Rejected    = "rejected"
	Unavailable = "unavailable"
)

// Language follows the Search endpoint's supported languages. An unsupported
// locale leaves the language open, rather than spending a request on a 400.
func Language(locale string) string {
	lang, _, _ := strings.Cut(locale, "-")
	switch lang {
	case "ar", "bn", "zh", "nl", "en", "fr", "de", "el", "he", "hi", "id", "it", "ja", "ml", "mr", "no", "pt", "pa", "ro", "ru", "es", "sv", "ta", "te", "tr", "uk":
		return lang
	}
	return ""
}

// ID ties worker snapshot retention and the server's last start to the same
// search, independent of configuration order or credential changes.
func ID(paper, section, query, lang string) string {
	hash := sha256.Sum256([]byte(strings.Join([]string{paper, section, query, lang}, "\x00")))
	return hex.EncodeToString(hash[:])
}

type Article struct {
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Outlet      string    `json:"outlet"`
	PublishedAt time.Time `json:"published_at"`
}

type Result struct {
	Status   string    `json:"status" enum:"ok,not_due,quota_used,rate_limited,rejected,unavailable"`
	RetryAt  time.Time `json:"retry_at,omitzero"`
	Search   string    `json:"search,omitempty"`
	Section  string    `json:"section,omitempty"`
	Articles []Article `json:"articles" nullable:"false" maxItems:"10"`
}

// Client uses a fresh public-only transport for each reservation. A request
// on a reused connection can be retried automatically by net/http.
type Client struct {
	Transport http.RoundTripper // optional test transport
}

// Search makes at most one request. No upstream error text, response body,
// search URL or header is ever returned to the caller.
func (c Client) Search(ctx context.Context, key, query, lang string, now time.Time) ([]Article, string) {
	if key == "" {
		return nil, NotDue
	}
	if echoesKey(query, key) {
		return nil, Rejected
	}
	from := now.UTC().Add(-48 * time.Hour)
	params := url.Values{"q": {query}, "max": {"10"}, "sortby": {"publishedAt"}, "from": {from.Format(time.RFC3339)}}
	if lang != "" {
		params.Set("lang", lang)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://gnews.io/api/v4/search?"+params.Encode(), nil)
	if err != nil {
		return nil, Unavailable
	}
	req.Close = true
	req.Header.Set("X-Api-Key", key)
	client := fetch.New(nil)
	if c.Transport != nil {
		client.Transport = c.Transport
	}
	defer client.CloseIdleConnections()
	client.Timeout = Timeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return nil, Unavailable
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 400, 401:
		return nil, Rejected
	case 403:
		// The other documented 403 is an unverified account. Treat an
		// unrecognized refusal conservatively until the next UTC day.
		b, err := fetch.ReadBody(res, 8<<10)
		var v struct{ Errors []string }
		if err == nil && json.Unmarshal(b, &v) == nil && len(v.Errors) > 0 && strings.Contains(v.Errors[0], "isn't verified") {
			return nil, Rejected
		}
		return nil, QuotaUsed
	case 429:
		return nil, RateLimited
	case 200:
	default:
		return nil, Unavailable
	}
	b, err := fetch.ReadBody(res, 1<<20)
	var page struct {
		Articles []struct {
			Title, URL, PublishedAt string
			Source                  struct{ Name string }
		}
	}
	if err != nil || json.Unmarshal(b, &page) != nil || page.Articles == nil || len(page.Articles) > 10 {
		return nil, Unavailable
	}
	out := make([]Article, 0, len(page.Articles))
	for _, hit := range page.Articles {
		at, err := time.Parse(time.RFC3339, hit.PublishedAt)
		if err != nil || at.Before(from) || at.After(now) {
			continue
		}
		u, err := url.Parse(hit.URL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || len(hit.URL) > 8192 || strings.ContainsFunc(hit.URL, unicode.IsSpace) {
			continue
		}
		title, outlet := strings.TrimSpace(hit.Title), strings.TrimSpace(hit.Source.Name)
		if title == "" || echoesKey(title, key) || echoesKey(outlet, key) || echoesKey(hit.URL, key) {
			continue
		}
		if outlet == "" {
			outlet = u.Hostname()
		}
		out = append(out, Article{Title: title, URL: hit.URL, Outlet: outlet, PublishedAt: at.UTC()})
	}
	return out, OK
}

var escape = regexp.MustCompile(`%[0-9a-fA-F]{2}`)

// Treat the provider like any other untrusted feed, including redirects
// embedded in publisher URLs. Discard ambiguous deeply escaped fields.
func echoesKey(s, key string) bool {
	for range 4 {
		if strings.Contains(s, key) {
			return true
		}
		// A stray percent sign elsewhere must not mask an encoded key.
		decoded := escape.ReplaceAllStringFunc(s, func(v string) string {
			b, _ := url.PathUnescape(v)
			return b
		})
		if decoded == s {
			return false
		}
		s = decoded
	}
	return true
}
