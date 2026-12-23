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
// from a delayed source. Items matched by an ordinary feed's copy get none.
func recordStoryTimes(ctx context.Context, tx *sql.Tx, paper, date string, e *edition.Edition) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM edition_story_times WHERE paper_id=? AND date=?", paper, date); err != nil {
		return err
	}
	for _, section := range e.Sections {
		for _, item := range section.Items {
			var origin string
			var published sql.NullString
			err := tx.QueryRowContext(ctx, `SELECT origin,published_at FROM candidates
			 WHERE paper_id=? AND (canonical_url=? OR id IN (SELECT candidate_id FROM candidate_aliases WHERE paper_id=candidates.paper_id AND url=?))
			 ORDER BY (state='ok') DESC,(canonical_url=?) DESC,id LIMIT 1`, paper, item.URL, item.URL, item.URL).Scan(&origin, &published)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if origin != candidate.OriginGNewsAPI || !published.Valid {
				continue
			}
			if _, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO edition_story_times VALUES (?,?,?,?)", paper, date, item.ID, published.String); err != nil {
				return err
			}
		}
	}
	return nil
}

// EditionStoryTimes returns when an edition's delayed stories were published,
// by item ID. Items from ordinary feeds are absent.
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
