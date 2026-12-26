// Package gather runs the unprivileged, HTTP-only source worker. Untrusted feed
// and article contents are processed as data and never interpreted as commands.
package gather

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/fetch"
	"github.com/irashack/night-desk/internal/gnews"
	"github.com/irashack/night-desk/internal/lean"
	"github.com/irashack/night-desk/internal/store"
	"github.com/irashack/night-desk/internal/wire"
	"github.com/mmcdole/gofeed"
	"github.com/mmcdole/gofeed/rss"
	"golang.org/x/net/html"
)

const (
	MaxFeedBytes    = 2 << 20
	MaxArticleBytes = 5 << 20
	MaxItems        = 500
)

type Extractor interface {
	Extract(url string, page []byte) (title, text string, err error)
}

type Paper struct {
	Sources       []config.Source        `json:"sources"`
	Sections      []config.Section       `json:"sections"`
	Gather        config.Gather          `json:"gather"`
	Filters       *config.Filters        `json:"filters"`
	RetentionDays int                    `json:"retention_days"`
	RecentURLs    []string               `json:"recent_urls"`
	FoundSources  []store.SectionSources `json:"found_sources"`
	// Locale steers news searches; see config.Paper.Locale.
	Locale string `json:"locale"`
	// The drafting schedule: a run starts no new fetches once this worker's
	// drafting window opens.
	AgentRole string  `json:"agent_role"`
	Deadline  *string `json:"deadline"`
	DraftLead string  `json:"draft_lead"`
	Timezone  string  `json:"timezone"`
	// GNewsAPI says the server can run GNews searches for this paper.
	GNewsAPI bool `json:"gnews_api"`
}

// schedule is the paper's drafting schedule.
func (p Paper) schedule() config.Paper {
	return config.Paper{AgentRole: p.AgentRole, Deadline: p.Deadline, DraftLead: p.DraftLead, Timezone: p.Timezone}
}

// NewsLocale is the paper's locale and region for news searches.
func (p Paper) NewsLocale() (string, string) {
	return config.Paper{Locale: p.Locale}.NewsLocale()
}

type Worker struct {
	server string
	key    string
	// APIClient is used only for the configured trusted Night Desk server.
	APIClient *http.Client
	Extractor Extractor
	// Resolve and Groups allow alternate implementations without changing the
	// network boundary: Resolve always receives the guarded client.
	Resolve func(context.Context, *http.Client, string) (string, error)
	Groups  func([]string) [][]int

	// Concurrency bounds how many articles a run fetches at once and PerHost
	// how many of those share a host; zero means DefaultConcurrency and
	// DefaultPerHost.
	Concurrency, PerHost int

	// hosts keeps article hosts' cool-off state across runs of this process.
	hosts map[string]*hostState
	// snapshots are the usable article snapshots this process has stored, by
	// the feed link that led to them; a run keeps those whose item it still saw.
	snapshots map[string]*snapshot

	now   func() time.Time
	sleep func(context.Context, time.Duration) error
}

type Result struct {
	Candidates, Unavailable, FeedFailures int
	// Dropped counts items excluded by ingestion filters, by rule.
	Dropped map[string]int
	// Health counts article fetches by host, sorted by host.
	Health []HostHealth
	// Deferred counts feed items left for the next run because this worker's
	// drafting window opened first.
	Deferred int
	// DraftOpens is when this worker's drafting window next opens, if later
	// than the end of the run; zero when it is open or the worker never drafts.
	DraftOpens time.Time
	// GNews is the outcome of the paper's GNews search, if it has one.
	GNews GNewsSearch
}

func New(server, key string, extractor Extractor) (*Worker, error) {
	u, err := url.Parse(server)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || (u.Scheme != "https" && !(u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()))) {
		return nil, errors.New("server must be an https origin (http allowed on loopback)")
	}
	if key == "" || strings.ContainsFunc(key, unicode.IsSpace) || strings.ContainsFunc(key, unicode.IsControl) {
		return nil, errors.New("key file must contain one non-empty key")
	}
	if extractor == nil {
		extractor = Readability{}
	}
	return &Worker{server: strings.TrimSuffix(server, "/"), key: key, Extractor: extractor, APIClient: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("server redirects are refused") }}, Resolve: gnews.Resolve, Groups: wire.Groups, now: time.Now, sleep: sleepCtx}, nil
}

type responseError int

func (e responseError) Error() string { return fmt.Sprintf("server returned HTTP %d", e) }

// missingEndpoint reports an older server without an optional endpoint.
func missingEndpoint(err error) bool {
	var status responseError
	return errors.As(err, &status) && (status == http.StatusNotFound || status == http.StatusMethodNotAllowed)
}

func (w *Worker) request(ctx context.Context, method, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, w.server+path, bytes.NewReader(body))
	if err != nil {
		return errors.New("invalid server request")
	}
	req.Header.Set("Authorization", "Bearer "+w.key)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := w.APIClient.Do(req)
	if err != nil {
		return errors.New("server request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return responseError(resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20+1))
	if err != nil || len(b) > 8<<20 {
		return errors.New("server response exceeds limit or could not be read")
	}
	if out != nil && json.Unmarshal(b, out) != nil {
		return errors.New("invalid server response")
	}
	return nil
}

// RunOnce gathers every configured source once. If this worker's drafting
// window opens during the run, it starts no new feed, Google News resolve or
// article fetch after that, so drafting need not wait for the whole pass: what
// it gathered by then is stored as usual, and the rest is counted in
// Result.Deferred for the next run.
func (w *Worker) RunOnce(ctx context.Context) (Result, error) {
	result := Result{Dropped: map[string]int{}}
	var p Paper
	if err := w.request(ctx, "GET", "/api/v1/paper", nil, &p); err != nil {
		return result, err
	}
	stop := draftWindowOpens(p.schedule(), w.now())
	result.DraftOpens = stop
	var ratings struct {
		Outlets []lean.Outlet `json:"outlets"`
	}
	for _, section := range p.Sections {
		if section.Lean {
			if err := w.request(ctx, "GET", "/api/v1/lean/outlets", nil, &ratings); err != nil {
				return result, err
			}
			break
		}
	}
	client := newClient(fetch.Allow(p.Gather.AllowPrivate))
	defer client.CloseIdleConnections()
	recent := map[string]bool{}
	for _, u := range p.RecentURLs {
		recent[normalizeURL(u)] = true
	}
	seen := map[string]bool{}
	filter := newFilter(p.Filters)
	fetcher := w.articles(client, fetch.Allow(p.Gather.AllowPrivate))
	list := []candidate.Candidate{}
	jobs := []*job{}
	// Stored snapshots whose items were seen but left for the next run.
	kept := map[string]*snapshot{}
	attempted := 0
	feedCache := map[string]*gofeed.Feed{}
	// Where each feed was finally served from, after redirects: its items are
	// authorized as coming from there, not from the configured address.
	feedFinal := map[string]string{}
	var failures []error
	// Paper-level sources feed every section that inherits them. Their feeds are
	// read once, so each item is placed in one inheriting section (a candidate
	// belongs to one section); drafting's section-fit pass may move it to
	// another inheriting section.
	inheriting := []config.Section{}
	for _, section := range p.Sections {
		if section.Sources == nil {
			inheriting = append(inheriting, section)
		}
	}
	placed := map[string]int{}
	for _, section := range p.Sections {
		sources := sectionSources(p, section, ratings.Outlets)
		for si, source := range sources {
			// sectionSources lists an inheriting section's paper sources first.
			inherited := section.Sources == nil && si < len(p.Sources)
			feedURL := source.Feed
			if source.GoogleNews != nil {
				locale, region := p.NewsLocale()
				feedURL = gnews.SearchFeedURL(source.GoogleNews.Site, source.GoogleNews.Query, locale, region)
			}
			if feedURL == "" {
				continue
			}
			feed, exists := feedCache[feedURL]
			if !exists && (w.past(stop) || attempted >= MaxItems) {
				continue
			}
			if !exists {
				b, final, err := fetch.Read(ctx, client, feedURL, MaxFeedBytes)
				feedFinal[feedURL] = final
				if err == nil {
					feed, err = parseFeed(b)
				}
				if err != nil {
					result.FeedFailures++
					failures = append(failures, errors.New("source feed could not be fetched or parsed"))
				}
				feedCache[feedURL] = feed
			}
			if feed == nil {
				continue
			}
			for _, item := range feed.Items {
				if attempted >= MaxItems {
					break
				}
				link := normalizeURL(item.Link)
				if !validURL(link) || seen[link] {
					continue
				}
				original := link
				seen[link] = true
				// Filters read only the feed's title and URL, so a dropped item costs no
				// page fetch and never counts toward MaxItems. A Google News link is
				// checked again once it resolves to the publisher's host.
				if rule := filter.drop(plain(item.Title), link, plain(feed.Title)); rule != "" {
					result.Dropped[rule]++
					continue
				}
				if w.past(stop) {
					result.Deferred++
					if s := w.snapshots[link]; s != nil {
						kept[link] = s
					}
					continue
				}
				attempted++
				resolved := true
				parsed, _ := url.Parse(link)
				if isGoogleNews(link) {
					target, err := w.resolve(ctx, client, link)
					if err != nil || !validURL(target) {
						resolved = false
					} else {
						link = normalizeURL(target)
					}
					if rule := filter.drop(plain(item.Title), link, plain(feed.Title)); resolved && rule != "" {
						result.Dropped[rule]++
						continue
					}
					if resolved {
						// The publisher's page may already have come from another
						// feed this run; its host, not news.google.com, names it.
						if seen[link] {
							continue
						}
						seen[link] = true
						parsed, _ = url.Parse(link)
					}
				}
				key := section.Key
				if inherited {
					key = placeInherited(plain(item.Title), inheriting, placed)
				}
				c := candidate.Candidate{Section: key, CanonicalURL: link, Title: plain(item.Title), Outlet: plain(feed.Title), PublishedAt: item.PublishedParsed, FetchedAt: time.Now().UTC(), State: "unavailable"}
				if isGoogleNews(original) {
					// A Google News feed's title names the search ("Science - Google
					// News"), not the outlet: credit the publisher instead.
					outlet, title := googleNewsCredit(item)
					if outlet == "" && resolved {
						outlet = parsed.Hostname()
					}
					if outlet != "" {
						c.Outlet, c.Title = outlet, title
					}
				}
				if c.PublishedAt == nil {
					c.PublishedAt = item.UpdatedParsed
				}
				if c.Title == "" {
					c.Title = parsed.Hostname()
				}
				if c.Outlet == "" {
					c.Outlet = parsed.Hostname()
				}
				if original != link {
					c.Aliases = append(c.Aliases, original)
				}
				// A public feed's item (or a Google News redirect) never reaches an
				// approved private service; that service's own feed may link to it.
				source := feedFinal[feedURL]
				if source == "" {
					source = feedURL
				}
				if resolved && !fetcher.allow.Reached(source, link) {
					resolved = false
				}
				j := &job{c: c, original: original, link: link, feed: feedURL}
				if resolved {
					// A page already stored is not downloaded again.
					if s := w.snapshots[original]; s != nil && s.link == link {
						j.snap = s
					} else {
						j.fetch = true
					}
				}
				jobs = append(jobs, j)
				if inherited {
					placed[key]++
				}
			}
		}
	}
	if p.GNewsAPI && !w.past(stop) {
		found, err := w.gnewsJobs(ctx, gnewsRun{sections: p.Sections, inheriting: inheriting, placed: placed, seen: seen, filter: filter, fetcher: fetcher, feeds: feedCache, result: &result})
		if err != nil {
			failures = append(failures, err)
		}
		jobs = append(jobs, found...)
	}
	// Articles are fetched together, then assembled in feed order, so the
	// result does not depend on which page arrived first.
	deferred := map[*job]bool{}
	for _, j := range fetcher.fetchAll(ctx, jobs, w.Concurrency, stop) {
		deferred[j] = true
		if j.c.Origin == candidate.OriginGNewsAPI {
			// The search is not due again yet, so another pass right away would
			// not find these.
			result.GNews.Hits--
			result.GNews.Skipped++
		} else {
			result.Deferred++
		}
		if s := w.snapshots[j.original]; s != nil {
			kept[j.original] = s
		}
	}
	stored := map[string]*snapshot{}
	for _, j := range jobs {
		if deferred[j] {
			continue
		}
		c, original, link := j.c, j.original, j.link
		if s := j.snap; s != nil {
			if s.final != link {
				c.Aliases = append(c.Aliases, link)
			}
			c.CanonicalURL = s.canonical
			if c.CanonicalURL != s.final {
				c.Aliases = append(c.Aliases, s.final)
			}
			c.FetchedAt = s.fetched
			c.Text = s.text
			if c.Text != "" {
				c.State = "ok"
				if title := plain(s.title); title != "" {
					c.Title = title
				}
			}
			for _, author := range s.byline {
				if author = plain(author); author != "" {
					c.Byline = append(c.Byline, author)
				}
			}
		}
		c.Title = capText(c.Title, 1000)
		c.Outlet = capText(c.Outlet, 200)
		if len(c.Byline) > 32 {
			c.Byline = c.Byline[:32]
		}
		for i := range c.Byline {
			c.Byline[i] = capText(c.Byline[i], 200)
		}
		c.Repeat = recent[c.CanonicalURL] || recent[original] || recent[link]
		for _, alias := range c.Aliases {
			c.Repeat = c.Repeat || recent[alias]
		}
		if len(candidate.Validate(c)) > 0 {
			continue
		}
		if c.State == "unavailable" {
			result.Unavailable++
		} else {
			stored[original] = j.snap
		}
		// A paper has one immutable snapshot per canonical URL, even if several
		// sections monitor the same feed. The first configured section wins.
		duplicate := false
		for i := range list {
			if list[i].CanonicalURL == c.CanonicalURL {
				list[i].Aliases = append(list[i].Aliases, c.Aliases...)
				if original != c.CanonicalURL {
					list[i].Aliases = append(list[i].Aliases, original)
				}
				duplicate = true
				break
			}
		}
		if !duplicate {
			list = append(list, c)
		}
	}
	texts := make([]string, len(list))
	for i := range list {
		texts[i] = list[i].Text
	}
	for _, group := range w.Groups(texts) {
		urls := []string{}
		for _, i := range group {
			if i >= 0 && i < len(list) && list[i].State == "ok" {
				urls = append(urls, list[i].CanonicalURL)
			}
		}
		if len(urls) < 2 {
			continue
		}
		sort.Strings(urls)
		hash := sha256.Sum256([]byte(strings.Join(urls, "\n")))
		id := hex.EncodeToString(hash[:])
		for _, i := range group {
			if i >= 0 && i < len(list) && list[i].State == "ok" {
				list[i].WireGroup = &id
			}
		}
	}
	// Thirty maximum-sized texts fit comfortably within the server's 8 MiB cap.
	for start := 0; start < len(list); {
		end := min(start+30, len(list))
		batch := list[start:end]
		for i := range batch {
			batch[i].Aliases = unique(batch[i].Aliases, batch[i].CanonicalURL)
			if len(batch[i].Aliases) > 100 {
				batch[i].Aliases = batch[i].Aliases[:100]
			}
		}
		body, err := json.Marshal(map[string]any{"candidates": batch})
		if err != nil {
			return result, errors.New("candidate encoding failed")
		}
		for len(body) > 8<<20 && len(batch) > 1 {
			end--
			batch = list[start:end]
			body, err = json.Marshal(map[string]any{"candidates": batch})
			if err != nil {
				return result, errors.New("candidate encoding failed")
			}
		}
		if len(body) > 8<<20 {
			return result, errors.New("candidate exceeds batch limit")
		}
		if err = w.request(ctx, "POST", "/api/v1/candidates", body, nil); err != nil {
			return result, err
		}
		start = end
		result.Candidates += len(batch)
	}
	// Every candidate is stored: remember their snapshots, forgetting items
	// that have left feeds read this run.
	for link, s := range kept {
		stored[link] = s
	}
	for link, s := range w.snapshots {
		if _, ok := stored[link]; !ok && feedCache[s.feed] == nil {
			stored[link] = s
		}
	}
	w.snapshots = stored
	result.DraftOpens = draftWindowOpens(p.schedule(), w.now())
	if len(result.Dropped) > 0 {
		dropped := []map[string]any{}
		for _, rule := range append([]string{"blocked_outlet", "blocked_keyword"}, config.IngestFilters...) {
			if n := result.Dropped[rule]; n > 0 {
				dropped = append(dropped, map[string]any{"rule": rule, "count": min(n, 100000)})
			}
		}
		body, _ := json.Marshal(map[string]any{"dropped": dropped})
		// The candidates are already stored; a server without this endpoint
		// (an older release) must not fail the run.
		if err := w.request(ctx, "POST", "/api/v1/gather/dropped", body, nil); err != nil && !missingEndpoint(err) {
			failures = append(failures, errors.New("filter counts could not be reported"))
		}
	}
	for _, h := range fetcher.health {
		if h.Host != "" {
			result.Health = append(result.Health, *h)
		}
	}
	sort.Slice(result.Health, func(i, j int) bool { return result.Health[i].Host < result.Health[j].Host })
	if len(result.Health) > 0 {
		// The candidates are already stored; a server without this endpoint
		// (an older release) must not fail the run.
		body, _ := json.Marshal(map[string]any{"hosts": result.Health[:min(len(result.Health), MaxHealthHosts)]})
		if err := w.request(ctx, "POST", "/api/v1/gather/health", body, nil); err != nil && !missingEndpoint(err) {
			failures = append(failures, errors.New("fetch health could not be reported"))
		}
	}
	return result, errors.Join(failures...)
}

func normalizeURL(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return raw
	}
	u.Fragment = ""
	return u.String()
}
func validURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Opaque != "" || (u.Scheme != "https" && u.Scheme != "http") || len(raw) > 8192 || strings.HasSuffix(u.Host, ":") || strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return false
		}
	}
	return true
}

func plain(s string) string {
	if strings.Contains(s, "<") {
		var b strings.Builder
		z := html.NewTokenizer(strings.NewReader(s))
		for {
			tt := z.Next()
			if tt == html.ErrorToken {
				break
			}
			if tt == html.TextToken {
				b.WriteString(z.Token().Data)
			} else {
				b.WriteByte(' ')
			}
		}
		s = b.String()
	}
	s = strings.ReplaceAll(s, "](", "] (")
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)), " ")
}

// plainText is plain for extracted article text: it keeps paragraph breaks so
// the reading view can set the story in paragraphs. Paragraphs are split on
// blank lines, or on single line breaks when the text has no blank lines, and
// joined with one blank line.
func plainText(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n"))
	parts := blankLine.Split(s, -1)
	if len(parts) == 1 {
		parts = strings.Split(s, "\n")
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = plain(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}

var blankLine = regexp.MustCompile(`\n[ \t\r]*\n`)

func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return strings.TrimSpace(s)
}
func unique(values []string, except string) []string {
	out := []string{}
	seen := map[string]bool{except: true}
	for _, v := range values {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}
func canonicalURL(final string, page []byte) string {
	base, _ := url.Parse(final)
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return final
		case html.StartTagToken, html.SelfClosingTagToken:
			token := z.Token()
			if token.Data != "link" {
				continue
			}
			rel, href := "", ""
			for _, a := range token.Attr {
				if a.Key == "rel" {
					rel = a.Val
				}
				if a.Key == "href" {
					href = a.Val
				}
			}
			for _, r := range strings.Fields(strings.ToLower(rel)) {
				if r != "canonical" {
					continue
				}
				u, err := url.Parse(href)
				if err == nil {
					u = base.ResolveReference(u)
					u.Fragment = ""
					if validURL(u.String()) && strings.EqualFold(u.Hostname(), base.Hostname()) {
						return u.String()
					}
				}
			}
		}
	}
}

// placeInherited chooses the inheriting section for an item from a paper-level
// source: the section whose title words its headline names most, then the
// section holding the fewest such items so far, then the first configured. With
// no headline match this deals items out in turn, so every inheriting section
// gets candidates even when no model is configured.
func placeInherited(title string, sections []config.Section, placed map[string]int) string {
	words := map[string]bool{}
	for _, w := range titleWords(title) {
		words[w] = true
	}
	best, bestScore := "", -1
	for _, section := range sections {
		score := 0
		for _, term := range titleWords(section.Title) {
			if words[term] || words[term+"s"] || (strings.HasSuffix(term, "s") && words[strings.TrimSuffix(term, "s")]) {
				score++
			}
		}
		if score > bestScore || (score == bestScore && placed[section.Key] < placed[best]) {
			best, bestScore = section.Key, score
		}
	}
	return best
}

// titleWords returns the lower-case words of at least three letters or digits.
func titleWords(s string) []string {
	out := []string{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if utf8.RuneCountInString(w) >= 3 {
			out = append(out, w)
		}
	}
	return out
}

// newClient builds the run's guarded client; tests swap its transport.
var newClient = fetch.New

// parseFeed parses an RSS, Atom or JSON feed, keeping each RSS item's
// <source> element in its Custom map under sourceKey.
func parseFeed(b []byte) (*gofeed.Feed, error) {
	p := gofeed.NewParser()
	p.RSSTranslator = sourceTranslator{}
	return p.Parse(bytes.NewReader(b))
}

// sourceKey is the Custom key holding an RSS item's <source> title. The
// universal feed type drops <source>, which names the publisher of an item
// that came from another channel, such as a Google News search result.
const sourceKey = "night-desk:source"

type sourceTranslator struct{ gofeed.DefaultRSSTranslator }

func (t sourceTranslator) Translate(feed interface{}) (*gofeed.Feed, error) {
	out, err := t.DefaultRSSTranslator.Translate(feed)
	in, ok := feed.(*rss.Feed)
	if err != nil || !ok || len(in.Items) != len(out.Items) {
		return out, err
	}
	for i, item := range in.Items {
		if item.Source == nil || strings.TrimSpace(item.Source.Title) == "" {
			continue
		}
		if out.Items[i].Custom == nil {
			out.Items[i].Custom = map[string]string{}
		}
		out.Items[i].Custom[sourceKey] = item.Source.Title
	}
	return out, nil
}

func isGoogleNews(link string) bool {
	u, err := url.Parse(link)
	return err == nil && strings.EqualFold(u.Hostname(), "news.google.com")
}

// googleNewsCredit names the publisher of a Google News item from its
// <source> element or, failing that, the " - Publisher" suffix Google News
// adds to every headline. It returns the headline without that suffix, or an
// empty outlet when neither names one.
func googleNewsCredit(item *gofeed.Item) (outlet, title string) {
	title = plain(item.Title)
	outlet = plain(item.Custom[sourceKey])
	i := strings.LastIndex(title, " - ")
	if i <= 0 {
		return outlet, title
	}
	suffix := strings.TrimSpace(title[i+len(" - "):])
	if outlet == "" && suffix != "" && utf8.RuneCountInString(suffix) <= 80 {
		outlet = suffix
	}
	if outlet != "" && strings.EqualFold(suffix, outlet) {
		title = strings.TrimSpace(title[:i])
	}
	return outlet, title
}
