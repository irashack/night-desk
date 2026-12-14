package gather

import (
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/irashack/night-desk/internal/byline"
	"github.com/irashack/night-desk/internal/candidate"
)

// Article fetching runs on a bounded pool: at most DefaultConcurrency articles
// at once, and at most DefaultPerHost of them on one host, so a run is not as
// slow as the sum of its pages and no publisher sees more than a couple of
// requests from it at a time.
const (
	DefaultConcurrency = 8
	DefaultPerHost     = 2
)

// snapshot is what one successful article fetch produced. The server keeps the
// first usable snapshot of a page and never replaces it, so the worker keeps
// the ones it stored and does not download them again while their item stays
// in a feed.
type snapshot struct {
	// link is the page the feed item led to (after any Google News resolve);
	// final is where the fetch ended up, after redirects.
	link, final, canonical, title, text string
	byline                              []string
	fetched                             time.Time
	// feed is the feed whose item led here: while that feed goes unread (it
	// failed, or the run stopped first) the snapshot is kept.
	feed string
}

// job is one feed item queued for its article. c is the candidate as the feed
// describes it; the fetch fills in the rest.
type job struct {
	c                    candidate.Candidate
	original, link, feed string
	// fetch says the page is to be read this run; snap is set by a fetch, or
	// from the worker's stored snapshots when the page is already stored.
	fetch bool
	snap  *snapshot
}

// past reports whether a run asked to stop at stop has reached it.
func (w *Worker) past(stop time.Time) bool {
	return !stop.IsZero() && !w.now().Before(stop)
}

// resolve resolves a Google News link, or reuses where it led last time when
// that page is already stored.
func (w *Worker) resolve(ctx context.Context, client *http.Client, link string) (string, error) {
	if s := w.snapshots[link]; s != nil {
		return s.link, nil
	}
	return w.Resolve(ctx, client, link)
}

// fetchAll reads and extracts the queued articles on the pool. A job that has
// not started when stop passes is left unread and reported as deferred.
func (a *articles) fetchAll(ctx context.Context, jobs []*job, workers int, stop time.Time) (deferred []*job) {
	if workers <= 0 {
		workers = DefaultConcurrency
	}
	var mu sync.Mutex
	next := 0
	// take hands out the next job to fetch. Stop is checked as a worker picks
	// a job up, so drafting waits at most for the fetches already under way.
	take := func() *job {
		mu.Lock()
		defer mu.Unlock()
		for next < len(jobs) {
			j := jobs[next]
			next++
			if !j.fetch {
				continue
			}
			if a.w.past(stop) {
				deferred = append(deferred, j)
				continue
			}
			return j
		}
		return nil
	}
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for j := take(); j != nil; j = take() {
				a.fetch(ctx, j)
			}
		})
	}
	wg.Wait()
	return deferred
}

func (a *articles) fetch(ctx context.Context, j *job) {
	page, final, err := a.read(ctx, j.link)
	if err != nil {
		return
	}
	final = normalizeURL(final)
	title, text := a.extract(ctx, final, page)
	j.snap = &snapshot{link: j.link, final: final, canonical: canonicalURL(final, page), title: title, text: capText(plainText(text), 200*1024), byline: byline.FromHTML(page), fetched: time.Now().UTC(), feed: j.feed}
}

// acquire waits for one of host's per-run slots.
func (a *articles) acquire(ctx context.Context, host string) (release func(), err error) {
	a.mu.Lock()
	slot := a.slots[host]
	if slot == nil {
		slot = make(chan struct{}, a.perHost)
		a.slots[host] = slot
	}
	a.mu.Unlock()
	select {
	case slot <- struct{}{}:
		return func() { <-slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
