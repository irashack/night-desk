package store_test

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/gnewsapi"
	"github.com/irashack/night-desk/internal/store"
)

func TestGNewsFailedReservation(t *testing.T) {
	s, dir := open(t)
	p := scope(t, s, "daily")
	raw, err := sql.Open("sqlite", filepath.Join(dir, "nightdesk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// Fail the second write after the daily counter has been updated.
	if _, err := raw.Exec(`CREATE TRIGGER block_search BEFORE INSERT ON gnews_searches
		BEGIN SELECT RAISE(ABORT, 'write failed'); END`); err != nil {
		t.Fatal(err)
	}
	got, err := s.ReserveGNews(ctx, p, []string{"one"}, 1, time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC))
	if err == nil || got.Search != "" || got.Status == gnewsapi.OK {
		t.Fatal("failed write granted a search")
	}
	var used int
	if err := raw.QueryRow("SELECT used FROM gnews_budget").Scan(&used); err != nil || used != 0 {
		t.Fatal("partial reservation", used, err)
	}
}

func TestGNewsBudgetAcrossPapersAndRestart(t *testing.T) {
	s, dir := open(t)
	papers := []auth.PaperScope{scope(t, s, "first"), scope(t, s, "second")}
	start := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
	reserve := func(p auth.PaperScope, id string, at time.Time, want string) gnewsapi.Result {
		t.Helper()
		got, err := s.ReserveGNews(ctx, p, []string{id}, 101, at)
		if err != nil || got.Status != want {
			t.Fatalf("%s at %v: got %+v, %v, want %s", id, at, got, err, want)
		}
		return got
	}
	reopen := func() {
		t.Helper()
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		db, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		s = db
		if err := s.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a crash after committing and before recording a response.
	reserve(papers[0], "same", start, gnewsapi.OK)
	reopen()
	reserve(papers[1], "same", start.Add(time.Second), gnewsapi.RateLimited)
	next := start.Add(gnewsapi.Timeout + time.Second)
	reserve(papers[0], "same", next, gnewsapi.NotDue)
	reserve(papers[1], "same", next, gnewsapi.OK)
	at := next.Add(gnewsapi.Timeout + time.Second)
	for i := 2; i < 100; i++ {
		reserve(papers[i%2], fmt.Sprint(i), at, gnewsapi.OK)
		if _, err := s.FinishGNews(ctx, at, at, gnewsapi.Unavailable); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Second)
	}
	reopen()
	midnight := start.Add(24 * time.Hour)
	for _, p := range papers {
		got := reserve(p, "new", midnight.Add(-time.Minute).In(time.FixedZone("east", 3600)), gnewsapi.QuotaUsed)
		if got.RetryAt != midnight {
			t.Fatal(got)
		}
	}
	reserve(papers[0], "new", midnight, gnewsapi.OK)
	reserve(papers[1], "new", start, gnewsapi.QuotaUsed)
}

func TestGNewsSearchSchedule(t *testing.T) {
	s, _ := open(t)
	p := scope(t, s, "paper")
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	at := start
	check := func(total int, want, id string, retry time.Time) {
		t.Helper()
		got, err := s.ReserveGNews(ctx, p, []string{"z", "a"}, total, at)
		if err != nil || got.Status != want || got.Search != id || got.RetryAt != retry {
			t.Fatal(at, got, err)
		}
	}
	check(2, gnewsapi.OK, "z", time.Time{})
	at = at.Add(time.Minute)
	check(2, gnewsapi.OK, "a", time.Time{})
	at = start.Add(time.Hour)
	check(2, gnewsapi.NotDue, "", start.Add(2*time.Hour))
	at = start.Add(2 * time.Hour)
	check(50, gnewsapi.NotDue, "", start.Add(12*time.Hour))
	check(2, gnewsapi.OK, "z", time.Time{})
	at = start.Add(24*time.Hour - time.Second)
	check(2, gnewsapi.NotDue, "", start.Add(24*time.Hour))
	at = start.Add(24 * time.Hour)
	check(2, gnewsapi.OK, "a", time.Time{})
}

func TestGNewsConcurrentReservationsAndProviderLimits(t *testing.T) {
	s, _ := open(t)
	papers := []auth.PaperScope{scope(t, s, "a"), scope(t, s, "b")}
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	results := make(chan string, 2)
	for _, p := range papers {
		go func() {
			got, err := s.ReserveGNews(ctx, p, []string{"x"}, 2, start)
			if err != nil {
				t.Error(err)
			}
			results <- got.Status
		}()
	}
	counts := map[string]int{}
	for range papers {
		counts[<-results]++
	}
	if counts[gnewsapi.OK] != 1 || counts[gnewsapi.RateLimited] != 1 {
		t.Fatal(counts)
	}
	until, err := s.FinishGNews(ctx, start, start.Add(2*time.Second), gnewsapi.RateLimited)
	if err != nil || until != start.Add(62*time.Second) {
		t.Fatal(until, err)
	}
	check := func(at time.Time, want string, retry time.Time) {
		t.Helper()
		got, err := s.ReserveGNews(ctx, papers[1], []string{"y"}, 3, at)
		if err != nil || got.Status != want || got.RetryAt != retry {
			t.Fatal(got, err)
		}
	}
	check(until.Add(-1), gnewsapi.RateLimited, until)
	check(until, gnewsapi.OK, time.Time{})
	if _, err := s.FinishGNews(ctx, until, until, gnewsapi.QuotaUsed); err != nil {
		t.Fatal(err)
	}
	check(until.Add(time.Hour), gnewsapi.QuotaUsed, start.Add(24*time.Hour))
}
