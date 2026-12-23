package gather

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/mmcdole/gofeed"

	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/config"
)

const (
	// maxGNewsHits is what one GNews search returns at most.
	maxGNewsHits = 10
	// gnewsSource stands for where GNews hits come from when a link's host is
	// authorized: a public source, which never reaches an approved private
	// service.
	gnewsSource = "https://gnews.io/"
)

// GNewsSearch is the outcome of the server's GNews search in a run. Status is
// empty when the paper has none; RetryAt is zero when the server gave no time.
type GNewsSearch struct {
	Status  string
	RetryAt time.Time
	// Hits counts the results used as candidates; Skipped those the drafting
	// window cut off. A later search may return them again.
	Hits, Skipped int
}

// Notice explains a search that could not run, or is empty: a search that
// worked or was not due needs no line in the log.
func (g GNewsSearch) Notice() string {
	text := ""
	switch g.Status {
	case "quota_used":
		text = "GNews: today's requests are used up"
	case "rate_limited":
		text = "GNews: asked to slow down"
	case "rejected":
		text = "GNews: the key, account or search was refused"
	case "unavailable":
		text = "GNews: search unavailable"
	default:
		return ""
	}
	if !g.RetryAt.IsZero() {
		text += "; next search after " + g.RetryAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	return text
}

type gnewsResponse struct {
	Status   string     `json:"status"`
	RetryAt  *time.Time `json:"retry_at"`
	Search   string     `json:"search"`
	Section  string     `json:"section"`
	Articles []struct {
		Title       string    `json:"title"`
		URL         string    `json:"url"`
		Outlet      string    `json:"outlet"`
		PublishedAt time.Time `json:"published_at"`
	} `json:"articles"`
}

// gnewsRun is the part of a run's state that GNews hits share with feed items.
type gnewsRun struct {
	sections, inheriting []config.Section
	placed               map[string]int
	seen                 map[string]bool
	filter               filter
	fetcher              *articles
	feeds                map[string]*gofeed.Feed
	result               *Result
}

// gnewsJobs asks the server for the paper's next due GNews search and queues
// its hits. The server holds the key and the quota; the worker only learns the
// outcome. It runs after the feeds, so a story found in both keeps the feed's
// copy.
func (w *Worker) gnewsJobs(ctx context.Context, run gnewsRun) ([]*job, error) {
	var found gnewsResponse
	if err := w.request(ctx, "POST", "/api/v1/gather/gnews", nil, &found); err != nil {
		if missingEndpoint(err) {
			return nil, nil
		}
		return nil, errors.New("GNews search could not be requested")
	}
	run.result.GNews.Status = found.Status
	if found.RetryAt != nil {
		run.result.GNews.RetryAt = *found.RetryAt
	}
	if found.Status != "ok" {
		return nil, nil
	}
	// A search that ran counts as a feed that was read: snapshots of stories it
	// no longer returns are forgotten.
	feed := "gnews_api:" + found.Search
	run.feeds[feed] = &gofeed.Feed{}
	known := false
	for _, section := range run.sections {
		known = known || section.Key == found.Section
	}
	if (found.Section != "" && !known) || (found.Section == "" && len(run.inheriting) == 0) {
		return nil, nil
	}
	now := w.now()
	jobs := []*job{}
	for _, hit := range found.Articles[:min(len(found.Articles), maxGNewsHits)] {
		link := normalizeURL(hit.URL)
		// Without a real, past publication time a late story would pass for a
		// new one.
		if !validURL(link) || isGoogleNews(link) || run.seen[link] || hit.PublishedAt.IsZero() || hit.PublishedAt.After(now) {
			continue
		}
		run.seen[link] = true
		title, outlet := plain(hit.Title), plain(hit.Outlet)
		if rule := run.filter.drop(title, link, outlet); rule != "" {
			run.result.Dropped[rule]++
			continue
		}
		parsed, _ := url.Parse(link)
		if title == "" {
			title = parsed.Hostname()
		}
		if outlet == "" {
			outlet = parsed.Hostname()
		}
		key := found.Section
		if key == "" {
			key = placeInherited(title, run.inheriting, run.placed)
			run.placed[key]++
		}
		published := hit.PublishedAt.UTC()
		j := &job{original: link, link: link, feed: feed, c: candidate.Candidate{
			Section: key, CanonicalURL: link, Title: title, Outlet: outlet, Origin: candidate.OriginGNewsAPI,
			PublishedAt: &published, FetchedAt: now.UTC(), State: "unavailable",
		}}
		if run.fetcher.allow.Reached(gnewsSource, link) {
			if s := w.snapshots[link]; s != nil && s.link == link {
				j.snap = s
			} else {
				j.fetch = true
			}
		}
		jobs = append(jobs, j)
		run.result.GNews.Hits++
	}
	return jobs, nil
}
