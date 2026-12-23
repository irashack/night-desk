package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/gnewsapi"
)

const dailySearches = 100

func nextUTC(t time.Time) time.Time {
	return t.UTC().Truncate(24 * time.Hour).Add(24 * time.Hour)
}

// ReserveGNews selects the paper's least recently started search. A committed
// reservation spends one request, even on timeout or process death. The caller
// starts the timeout before reserving and never holds a transaction over HTTP.
func (s *Store) ReserveGNews(ctx context.Context, scope auth.PaperScope, ids []string, total int, start time.Time) (gnewsapi.Result, error) {
	var result gnewsapi.Result
	paper, err := scopeID(scope)
	if err != nil {
		return result, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	var day string
	var used int
	var blocked int64
	if err := tx.QueryRowContext(ctx, "SELECT utc_day,used,blocked_until FROM gnews_budget WHERE id=1").Scan(&day, &used, &blocked); err != nil {
		return result, err
	}
	today := start.UTC().Format(time.DateOnly)
	if today > day {
		used = 0
	}
	if today < day || used >= dailySearches {
		return gnewsapi.Result{Status: gnewsapi.QuotaUsed, RetryAt: nextUTC(start)}, nil
	}

	// Untried searches sort first, then oldest start, then declaration order.
	encoded, err := json.Marshal(ids)
	if err != nil {
		return result, err
	}
	var last sql.NullInt64
	var id string
	err = tx.QueryRowContext(ctx, `SELECT j.value,s.started_at FROM json_each(?) j
		LEFT JOIN gnews_searches s ON s.paper_id=? AND s.search_id=j.value
		ORDER BY s.started_at,j.key LIMIT 1`, string(encoded), paper).Scan(&id, &last)
	if err != nil {
		return result, err
	}
	interval := max(2*time.Hour, time.Duration(total)*(24*time.Hour/dailySearches))
	if due := time.Unix(0, last.Int64).UTC().Add(interval); last.Valid && start.Before(due) {
		return gnewsapi.Result{Status: gnewsapi.NotDue, RetryAt: due}, nil
	}
	if start.UnixNano() < blocked {
		// Only the request that received a provider 429 reports rate_limited.
		return gnewsapi.Result{Status: gnewsapi.NotDue, RetryAt: time.Unix(0, blocked).UTC()}, nil
	}
	// Leave room for the whole attempt plus the spacing between requests,
	// even if the server goes down before it can record completion.
	until := start.Add(gnewsapi.Timeout + time.Second)
	if until.After(nextUTC(start)) {
		return gnewsapi.Result{Status: gnewsapi.NotDue, RetryAt: nextUTC(start)}, nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE gnews_budget SET utc_day=?,used=?,last_start=?,blocked_until=? WHERE id=1`,
		today, used+1, start.UnixNano(), until.UnixNano()); err != nil {
		return result, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO gnews_searches VALUES (?,?,?)
		ON CONFLICT(paper_id,search_id) DO UPDATE SET started_at=excluded.started_at`, paper, id, start.UnixNano()); err != nil {
		return result, err
	}
	if err := tx.Commit(); err != nil {
		return result, err
	}
	return gnewsapi.Result{Status: gnewsapi.OK, Search: id}, nil
}

// FinishGNews spaces requests from completion. A late completion cannot
// shorten a newer reservation. A provider quota refusal ends this UTC day.
func (s *Store) FinishGNews(ctx context.Context, start, end time.Time, status string) (time.Time, error) {
	var retry time.Time
	if status == gnewsapi.QuotaUsed {
		_, err := s.db.ExecContext(ctx, "UPDATE gnews_budget SET used=? WHERE utc_day=?", dailySearches, start.UTC().Format(time.DateOnly))
		return nextUTC(start), err
	}
	until := end.UTC().Add(time.Second)
	if status == gnewsapi.RateLimited {
		until = end.UTC().Add(time.Minute)
		retry = until
	}
	_, err := s.db.ExecContext(ctx, "UPDATE gnews_budget SET blocked_until=? WHERE id=1 AND last_start=?", until.UnixNano(), start.UnixNano())
	return retry, err
}
