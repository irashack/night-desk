package store_test

import (
	"testing"
	"time"
)

func TestStoryPages(t *testing.T) {
	s, _ := open(t)
	a, b := scope(t, s, "a"), scope(t, s, "b")
	now := time.Now().UTC()
	const kept, refused, busy = "https://example.test/kept", "https://example.test/refused", "https://example.test/busy"
	if err := s.PutStoryPage(ctx, a, kept, "Kept text.", now); err != nil {
		t.Fatal(err)
	}
	if err := s.FailStoryPage(ctx, a, refused, now, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := s.FailStoryPage(ctx, a, busy, now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A failure never replaces text already kept.
	if err := s.FailStoryPage(ctx, a, kept, now, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if snap, ok, err := s.ReadableSnapshot(ctx, a, kept); err != nil || !ok || !snap.Opened || snap.Text != "Kept text." {
		t.Fatalf("kept page: %+v %v %v", snap, ok, err)
	}
	if _, ok, err := s.ReadableSnapshot(ctx, a, refused); err != nil || ok {
		t.Fatalf("failed page readable: %v %v", ok, err)
	}
	links := []string{kept, refused, busy, "https://example.test/never"}
	if got, err := s.ReadableLinks(ctx, a, links); err != nil || len(got) != 1 || !got[kept] {
		t.Fatalf("readable: %v %v", got, err)
	}
	if got, err := s.UnfetchableLinks(ctx, a, links); err != nil || len(got) != 1 || !got[refused] {
		t.Fatalf("unfetchable: %v %v", got, err)
	}
	if at, ok, err := s.StoryPage(ctx, a, busy); err != nil || !ok || at.OK || at.RetryAt.IsZero() {
		t.Fatalf("busy attempt: %+v %v %v", at, ok, err)
	}
	// Another paper sees none of it.
	if got, err := s.ReadableLinks(ctx, b, links); err != nil || len(got) != 0 {
		t.Fatalf("other paper readable: %v %v", got, err)
	}
	if _, ok, err := s.StoryPage(ctx, b, kept); err != nil || ok {
		t.Fatalf("other paper attempt: %v %v", ok, err)
	}
	// Pruned with the paper's snapshots by retention_days.
	if err := s.PutStoryPage(ctx, a, kept, "Kept text.", now.AddDate(0, 0, -15)); err != nil {
		t.Fatal(err)
	}
	if err := s.PutStoryPage(ctx, b, kept, "Kept text.", now.AddDate(0, 0, -15)); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneCandidates(ctx, a, 14); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.StoryPage(ctx, a, kept); err != nil || ok {
		t.Fatalf("old page not pruned: %v %v", ok, err)
	}
	if _, ok, err := s.StoryPage(ctx, b, kept); err != nil || !ok {
		t.Fatalf("prune crossed papers: %v %v", ok, err)
	}
}
