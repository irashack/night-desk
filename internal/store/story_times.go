package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/edition"
)

// recordStoryTimes keeps the publication time of each item whose own link came
// from a delayed source; items matched by an ordinary feed's copy get none. A
// time is recorded once and kept: an item ID always names the same story in an
// edition (checkItemIdentities), and a later correction may find the candidate
// already pruned.
func recordStoryTimes(ctx context.Context, tx *sql.Tx, paper, date string, e *edition.Edition) error {
	for _, section := range e.Sections {
		for _, item := range section.Items {
			published, err := delayedTime(ctx, tx, paper, item.URL)
			if err != nil {
				return err
			}
			if published == "" {
				continue
			}
			if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO edition_story_times(paper_id,date,item_id,published_at) VALUES (?,?,?,?)", paper, date, item.ID, published); err != nil {
				return err
			}
		}
	}
	return nil
}

// delayedTimeQuery finds the candidate a link names, by its own address or an
// alias. Each branch has an index on (paper_id, url).
const delayedTimeQuery = `SELECT origin,published_at FROM candidates WHERE id IN (
	 SELECT id FROM candidates WHERE paper_id=?1 AND canonical_url=?2
	 UNION SELECT candidate_id FROM candidate_aliases WHERE paper_id=?1 AND url=?2)
	 ORDER BY (state='ok') DESC,(canonical_url=?2) DESC,id LIMIT 1`

// delayedTime is when the story at link was published if it came from a delayed
// source, or empty.
func delayedTime(ctx context.Context, tx *sql.Tx, paper, link string) (string, error) {
	var origin string
	var published sql.NullString
	err := tx.QueryRowContext(ctx, delayedTimeQuery, paper, link).Scan(&origin, &published)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil || origin != candidate.OriginGNewsAPI {
		return "", err
	}
	return published.String, nil
}

// EditionStoryTimes returns when an edition's delayed stories were published,
// by item ID. Items from ordinary feeds are absent; an item a correction removed
// may still be listed.
func (s *Store) EditionStoryTimes(ctx context.Context, scope auth.PaperScope, date string) (map[string]time.Time, error) {
	paper, err := scopeID(scope)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT item_id,published_at FROM edition_story_times WHERE paper_id=? AND date=?", paper, date)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var id, published string
		if err = rows.Scan(&id, &published); err != nil {
			return nil, err
		}
		if out[id], err = time.Parse(time.RFC3339Nano, published); err != nil {
			return nil, err
		}
	}
	return out, rows.Err()
}
