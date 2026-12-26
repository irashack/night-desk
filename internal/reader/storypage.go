package reader

import (
	"context"
	"errors"
	"net/url"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/fetch"
)

// Fetch on first open: when the gathering worker kept no snapshot of a story,
// the reader fetches its page once, the first time a reader opens the reading
// view, through the guarded client (public addresses only), and keeps the
// text with the paper's snapshots for its retention_days.
const (
	// pageFetches bounds the reader's concurrent page fetches.
	pageFetches = 4
	// pageDeadline bounds one fetch, an AMP fallback included. The fetch
	// finishes and is kept even if the reader leaves first.
	pageDeadline = 25 * time.Second
	// pageRetry is how long a fetch that may work later (no complete response, 429,
	// 5xx) waits before the next open tries again. Other failures are final.
	pageRetry = time.Hour
)

// fetchable reports whether link is a page the reader may fetch on open.
func (s *Server) fetchable(link string) bool {
	if s.FetchPage == nil || !s.Config().Server.FetchesOnOpen() {
		return false
	}
	u, err := url.Parse(link)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != "" && u.User == nil
}

// openPage fetches link for the paper on its first open, unless the reader has
// already tried and may not try again yet. Concurrent opens of one page share
// one fetch. It returns when the fetch ends or ctx does.
func (s *Server) openPage(ctx context.Context, scope auth.PaperScope, link string) error {
	if !s.fetchable(link) {
		return nil
	}
	attempt, tried, err := s.Store.StoryPage(ctx, scope, link)
	if err != nil {
		return err
	}
	if tried && (attempt.OK || attempt.RetryAt.IsZero() || s.now().Before(attempt.RetryAt)) {
		return nil
	}
	key := scope.PaperID() + "\x00" + link
	s.mu.Lock()
	if s.opening == nil {
		s.opening = map[string]chan struct{}{}
	}
	if s.pageSlots == nil {
		s.pageSlots = make(chan struct{}, pageFetches)
	}
	done, busy := s.opening[key]
	if !busy {
		done = make(chan struct{})
		s.opening[key] = done
		go s.fetchPage(scope, link, key, done)
	}
	s.mu.Unlock()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// fetchPage runs one fetch detached from the request that started it.
func (s *Server) fetchPage(scope auth.PaperScope, link, key string, done chan struct{}) {
	defer func() {
		s.mu.Lock()
		delete(s.opening, key)
		s.mu.Unlock()
		close(done)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), pageDeadline)
	defer cancel()
	select {
	case s.pageSlots <- struct{}{}:
		defer func() { <-s.pageSlots }()
	case <-ctx.Done():
		return
	}
	text, err := s.FetchPage(ctx, link)
	now := s.now()
	host := ""
	if u, perr := url.Parse(link); perr == nil {
		host = u.Hostname()
	}
	if err == nil {
		err = s.Store.PutStoryPage(ctx, scope, link, text, now)
		if err != nil && s.Log != nil {
			s.Log.Warn("story page not kept", "paper", scope.PaperID(), "host", host, "error", err)
		}
		return
	}
	retry := time.Time{}
	var status *fetch.StatusError
	if errors.Is(err, fetch.ErrRequest) || errors.Is(err, fetch.ErrRead) || errors.As(err, &status) && (status.Code == 429 || status.Code >= 500) {
		retry = now.Add(pageRetry)
	}
	if s.Log != nil {
		s.Log.Info("story page fetch on open failed", "paper", scope.PaperID(), "host", host, "error", err, "retry", !retry.IsZero())
	}
	if ferr := s.Store.FailStoryPage(ctx, scope, link, now, retry); ferr != nil && s.Log != nil {
		s.Log.Warn("story page failure not kept", "paper", scope.PaperID(), "host", host, "error", ferr)
	}
}
