package reader

import (
	"strings"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/candidate"
)

func TestDelayedStoriesShowWhenTheyWerePublished(t *testing.T) {
	f := setup(t)
	published := time.Date(2026, 10, 30, 3, 15, 0, 0, time.UTC) // 10:15 pm on the 29th in Chicago
	ed := sampleEdition()
	c := candidate.Candidate{Section: "economy", CanonicalURL: "https://example.test/story", Outlet: "Wire", Title: "Late", PublishedAt: &published, FetchedAt: published.Add(13 * time.Hour), Text: "Text.", State: "ok", Origin: candidate.OriginGNewsAPI}
	if err := f.db.UpsertCandidates(t.Context(), f.a, []candidate.Candidate{c}); err != nil {
		t.Fatal(err)
	}
	f.publish(t, f.a, "2026-10-30", ed, nil)
	f.signIn(t, "").Body.Close()
	html := body(t, f.get(t, "/e/2026-10-30"))
	// Once on the front page's lead and once in its section, not on the other story.
	if n := strings.Count(html, `<time datetime="2026-10-29T22:15:00-05:00">Published Oct 29, 10:15 pm</time>`); n != 2 || strings.Count(html, "Published Oct") != 2 {
		t.Fatalf("shown %d times", n)
	}
	if story := body(t, f.get(t, "/read/2026-10-30/story-a")); !strings.Contains(story, `<time datetime="2026-10-29T22:15:00-05:00">Published October 29 at 10:15 pm</time>`) {
		t.Fatal("reading view does not show the time")
	}
}
