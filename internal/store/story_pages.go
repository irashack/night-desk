package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/irashack/night-desk/internal/auth"
)

// PageAttempt is the reader's last fetch of a story's page on first open.
type PageAttempt struct {
	OK        bool
	FetchedAt time.Time
	// RetryAt is when a failed fetch may be tried again; zero means never
	// (until retention prunes the record).
	RetryAt time.Time
}

// StoryPage returns the reader's fetch record for link, if any.
func (s *Store) StoryPage(ctx context.Context, scope auth.PaperScope, link string) (PageAttempt, bool, error) {
	paper, err := scopeID(scope)
	if err != nil {
		return PageAttempt{}, false, err
	}
	var state, fetched string
	var retry sql.NullString
	err = s.db.QueryRowContext(ctx, `SELECT state,fetched_at,retry_at FROM story_pages WHERE paper_id=? AND url=?`, paper, link).Scan(&state, &fetched, &retry)
	if errors.Is(err, sql.ErrNoRows) {
		return PageAttempt{}, false, nil
	}
	if err != nil {
		return PageAttempt{}, false, err
	}
	a := PageAttempt{OK: state == "ok"}
	if a.FetchedAt, err = time.Parse(time.RFC3339Nano, fetched); err != nil {
		return PageAttempt{}, false, err
	}
	if retry.Valid {
		if a.RetryAt, err = time.Parse(time.RFC3339Nano, retry.String); err != nil {
			return PageAttempt{}, false, err
		}
	}
	return a, true, nil
}

// PutStoryPage records the text the reader fetched for link on first open.
// Text beyond the snapshot limit is refused by the table.
func (s *Store) PutStoryPage(ctx context.Context, scope auth.PaperScope, link, text string, at time.Time) error {
	paper, err := scopeID(scope)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO story_pages(paper_id,url,state,text,fetched_at,retry_at) VALUES (?,?,'ok',?,?,NULL)
	 ON CONFLICT(paper_id,url) DO UPDATE SET state='ok',text=excluded.text,fetched_at=excluded.fetched_at,retry_at=NULL`,
		paper, link, text, at.UTC().Format(candidateTime))
	return err
}

// FailStoryPage records a failed fetch of link. A zero retry means the page is
// not tried again; a stored text is never replaced by a failure.
func (s *Store) FailStoryPage(ctx context.Context, scope auth.PaperScope, link string, at, retry time.Time) error {
	paper, err := scopeID(scope)
	if err != nil {
		return err
	}
	var retryAt any
	if !retry.IsZero() {
		retryAt = retry.UTC().Format(candidateTime)
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO story_pages(paper_id,url,state,text,fetched_at,retry_at) VALUES (?,?,'failed','',?,?)
	 ON CONFLICT(paper_id,url) DO UPDATE SET fetched_at=excluded.fetched_at,retry_at=excluded.retry_at WHERE story_pages.state='failed'`,
		paper, link, at.UTC().Format(candidateTime), retryAt)
	return err
}

// UnfetchableLinks reports which of links the reader tried on first open and
// will not try again: a failure with no retry.
func (s *Store) UnfetchableLinks(ctx context.Context, scope auth.PaperScope, links []string) (map[string]bool, error) {
	paper, err := scopeID(scope)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	if len(links) == 0 {
		return out, nil
	}
	list, err := json.Marshal(links)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.url FROM story_pages p JOIN json_each(?) l ON p.url=l.value
	 WHERE p.paper_id=? AND p.state='failed' AND p.retry_at IS NULL`, string(list), paper)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var link string
		if err := rows.Scan(&link); err != nil {
			return nil, err
		}
		out[link] = true
	}
	return out, rows.Err()
}
