package store_test

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/store"
)

func TestEditionStoryTimesOutliveCandidates(t *testing.T) {
	s, dir := open(t)
	a, b := scope(t, s, "a"), scope(t, s, "b")
	now := time.Now().UTC()
	published := now.Add(-13 * time.Hour)
	delayed := exampleCandidate()
	delayed.CanonicalURL, delayed.Aliases = "https://late.example/story", []string{"https://late.example/alias"}
	delayed.Origin, delayed.PublishedAt, delayed.WireGroup, delayed.SectionFixed = candidate.OriginGNewsAPI, &published, nil, true
	ordinary := exampleCandidate()
	if err := s.UpsertCandidates(ctx, a, []candidate.Candidate{delayed, ordinary}); err != nil {
		t.Fatal(err)
	}
	pool, err := s.Candidates(ctx, a, "", time.Time{})
	page, pageErr := s.CandidatePage(ctx, a, "", time.Time{}, time.Time{}, 0, 10)
	if err != nil || pageErr != nil {
		t.Fatal(err, pageErr)
	}
	for _, list := range [][]candidate.Candidate{pool, page} {
		origins := map[string]string{}
		for _, c := range list {
			origins[c.CanonicalURL] = c.Origin
			if c.SectionFixed != (c.Origin != "") {
				t.Fatalf("section_fixed lost: %+v", c)
			}
		}
		if len(origins) != 2 || origins[delayed.CanonicalURL] != candidate.OriginGNewsAPI || origins[ordinary.CanonicalURL] != "" {
			t.Fatalf("origins %v", origins)
		}
	}
	ed := &edition.Edition{Schema: 1, Sections: []edition.Section{{Key: "news", Items: []edition.Item{
		{ID: "late", URL: "https://late.example/story"}, {ID: "alias", URL: "https://late.example/alias"},
		{ID: "plain", URL: ordinary.CanonicalURL}, {ID: "unknown", URL: "https://unknown.example/a"},
	}}}}
	date := now.Format("2006-01-02")
	if err = s.Publish(ctx, a, date, ed, nil); err != nil {
		t.Fatal(err)
	}
	if err = s.Publish(ctx, b, date, ed, nil); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "nightdesk.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec("DELETE FROM candidates"); err != nil {
		t.Fatal(err)
	}
	// A retry of the same edition changes nothing, even with candidates gone.
	if err = s.Publish(ctx, a, date, ed, nil); err != nil {
		t.Fatal(err)
	}
	got, err := s.EditionStoryTimes(ctx, a, date)
	if err != nil || len(got) != 2 || !got["late"].Equal(published) || !got["alias"].Equal(published) {
		t.Fatalf("times %v %v", got, err)
	}
	if got, err = s.EditionStoryTimes(ctx, b, date); err != nil || len(got) != 0 {
		t.Fatalf("paper isolation: %v %v", got, err)
	}
	// Corrections keep the times, though the candidates are gone: of another
	// item, and of a delayed item's own link when it still names that story.
	ed.Sections[0].Items[2].Title = "Corrected"
	ed.Sections[0].Items[0].URL += "?utm_source=example"
	if err = s.Publish(ctx, a, date, ed, nil); err != nil {
		t.Fatal(err)
	}
	if got, err = s.EditionStoryTimes(ctx, a, date); err != nil || len(got) != 2 || !got["late"].Equal(published) || !got["alias"].Equal(published) {
		t.Fatalf("corrected edition: %v %v", got, err)
	}
	// A time cannot pass to another story: its item ID cannot either.
	ed.Sections[0].Items[0].URL = "https://elsewhere.example/a"
	var identity *store.ItemIdentityError
	if err = s.Publish(ctx, a, date, ed, nil); !errors.As(err, &identity) {
		t.Fatal("an item ID moved to another story", err)
	}
}

func TestLaterCandidatesJudgeDelayedStoriesByPublication(t *testing.T) {
	s, _ := open(t)
	a := scope(t, s, "a")
	now := time.Now().UTC()
	since := now.Add(-6 * time.Hour)
	batch := []candidate.Candidate{}
	for link, age := range map[string]time.Duration{"https://late.example/old": 13 * time.Hour, "https://late.example/new": time.Hour} {
		at := now.Add(-age)
		c := exampleCandidate()
		c.CanonicalURL, c.Aliases, c.WireGroup, c.PublishedAt, c.Origin = link, nil, nil, &at, candidate.OriginGNewsAPI
		batch = append(batch, c)
	}
	if err := s.UpsertCandidates(ctx, a, batch); err != nil {
		t.Fatal(err)
	}
	got, err := s.LaterCandidates(ctx, a, since, nil, 10)
	if err != nil || len(got) != 1 || got[0].CanonicalURL != "https://late.example/new" || got[0].PublishedAt == nil {
		t.Fatalf("%+v %v", got, err)
	}
}
