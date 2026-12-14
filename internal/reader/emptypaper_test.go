package reader

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/store"
)

func TestDescribeEmptyPaper(t *testing.T) {
	zone, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	early := time.Date(2026, 12, 14, 4, 0, 0, 0, zone)
	late := time.Date(2026, 12, 14, 9, 0, 0, 0, zone)
	deadline := "06:30"
	used := "2026-12-13T10:00:00Z"
	publisher := []store.Key{{LastUsedAt: &used, Capabilities: []auth.Capability{auth.Read, auth.Publish}}}
	worker := []store.Key{{LastUsedAt: &used, Capabilities: []auth.Capability{auth.Read, auth.Gather, auth.Draft}}}
	unused := []store.Key{{Capabilities: []auth.Capability{auth.Read, auth.Publish}}}
	revoked := []store.Key{{LastUsedAt: &used, RevokedAt: &used, Capabilities: []auth.Capability{auth.Publish}}}
	author := config.Paper{Timezone: "America/Chicago"}
	authorDue := config.Paper{Timezone: "America/Chicago", Deadline: &deadline}
	none := config.Paper{Timezone: "America/Chicago", AgentRole: "none", Deadline: &deadline}
	reviewer := config.Paper{Timezone: "America/Chicago", AgentRole: "reviewer", Deadline: &deadline}
	noneUndated := config.Paper{Timezone: "America/Chicago", AgentRole: "none"}
	for _, tc := range []struct {
		name       string
		p          config.Paper
		now        time.Time
		draft, run string
		keys       []store.Key
		want       string
	}{
		{"author, no key", author, early, "", "", nil, "No author is connected yet. Your first paper arrives once the paper's agent starts publishing."},
		{"author, key never used", author, early, "", "", unused, "No author is connected yet. Your first paper arrives once the paper's agent starts publishing."},
		{"author, key revoked", author, early, "", "", revoked, "No author is connected yet. Your first paper arrives once the paper's agent starts publishing."},
		// A worker key does not write an author paper.
		{"author, only a worker", author, early, "", "", worker, "No author is connected yet. Your first paper arrives once the paper's agent starts publishing."},
		{"author, no deadline", author, early, "", "", publisher, "Your first paper arrives when your author publishes it."},
		{"author, before deadline", authorDue, early, "", "", publisher, "Your first paper is due at 6:30 am."},
		{"author, past deadline", authorDue, late, "", "missed", publisher, "Your first paper is running late. It was due at 6:30 am."},
		{"author drafted without a used key", authorDue, early, "drafted", "", nil, "Your first paper is being prepared for 6:30 am."},
		{"worker missing", none, early, "", "", publisher, "Night Desk's worker has not connected yet. Your first paper arrives once the worker starts gathering and drafting."},
		{"no deadline for the worker", noneUndated, early, "", "", worker, "Your paper has no deadline yet. Night Desk drafts each edition ahead of a deadline; the first paper follows once one is set."},
		{"worker before window", none, early, "", "", worker, "Your first paper is due at 6:30 am."},
		{"worker drafting", none, early, "gathering", "drafting", worker, "Your first paper is being prepared for 6:30 am."},
		{"worker late", none, late, "gathering", "missed", worker, "Your first paper is running late. It was due at 6:30 am."},
		{"run failed", none, late, "", "failed", worker, "Today's paper did not go out. The next one is due tomorrow at 6:30 am."},
		{"in review before deadline", reviewer, early, "in_review", "", worker, "Your first paper is in review. It is due at 6:30 am."},
		{"in review after deadline", reviewer, late, "in_review", "running", worker, "Your first paper is in review. It goes out once it is approved."},
		{"held draft", reviewer, late, "held", "held", worker, "Your first paper is held for review. It goes out once it is approved."},
		{"held run", reviewer, late, "", "held", nil, "Your first paper is held for review. It goes out once it is approved."},
	} {
		got := describeEmptyPaper(tc.p, tc.now, tc.draft, tc.draft != "", tc.run, tc.keys).Text()
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if strings.Contains(got, "tomorrow morning") {
			t.Errorf("%s: promises tomorrow morning", tc.name)
		}
	}
}

func TestEmptyPaperPages(t *testing.T) {
	f := setup(t)
	zone, _ := time.LoadLocation("America/Chicago")
	f.s.now = func() time.Time { return time.Date(2026, 12, 14, 4, 0, 0, 0, zone) }
	r := f.signIn(t, "")
	r.Body.Close()
	// The fixture's key for paper a can publish and has been used, and the
	// paper sets no deadline.
	html := body(t, f.get(t, "/"))
	if !strings.Contains(html, "<h1>Your first paper arrives when your author publishes it</h1>") || strings.Contains(html, "tomorrow morning") {
		t.Fatalf("no-deadline message: %s", html)
	}
	deadline := "06:30"
	f.cfg.Papers[0].Deadline = &deadline
	if html := body(t, f.get(t, "/")); !strings.Contains(html, "<h1>Your first paper is due at 6:30 am</h1>") {
		t.Fatalf("deadline message: %s", html)
	}
	if html := body(t, f.get(t, "/archive")); !strings.Contains(html, "</span>Your first paper is due at 6:30 am</li>") {
		t.Fatalf("archive message: %s", html)
	}
	f.s.now = func() time.Time { return time.Date(2026, 12, 14, 7, 15, 0, 0, zone) }
	if html := body(t, f.get(t, "/")); !strings.Contains(html, `<h1>Your first paper is running late</h1><p class="detail">It was due at 6:30 am.</p>`) {
		t.Fatalf("late message: %s", html)
	}
	// A reviewer paper's draft held at the deadline says so.
	f.cfg.Papers[0].AgentRole = "reviewer"
	if err := f.db.StartDraft(t.Context(), f.a, "2026-12-14", "worker"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.EnsureRun(t.Context(), "a", "2026-12-14"); err != nil {
		t.Fatal(err)
	}
	if err := f.db.FinishRun(t.Context(), "a", "2026-12-14", "held"); err != nil {
		t.Fatal(err)
	}
	if html := body(t, f.get(t, "/")); !strings.Contains(html, "<h1>Your first paper is held for review</h1>") {
		t.Fatalf("held message: %s", html)
	}
}

func TestEmptyPaperAPI(t *testing.T) {
	f := modeSetup(t, config.Auth{Mode: config.AuthLocal})
	b := f.browser(t)
	b.setup("ira", "correct horse battery")
	paperScope(t, f.db, "a")
	deadline := "06:30"
	f.cfg.Papers[0].Deadline = &deadline
	zone, _ := time.LoadLocation(f.cfg.Papers[0].Timezone)
	f.s.now = func() time.Time { return time.Date(2026, 12, 14, 4, 0, 0, 0, zone) }
	p := newPKCE()
	tok, _ := exchange(t, f.http.URL, nil, grantCode(t, b.do, p), p.verifier)
	api := apiClient{t: t, base: f.http.URL, token: tok.AccessToken}
	var got struct{ Error, Message string }
	api.json("GET", apiPrefix+"/papers/a/editions/latest", "", http.StatusNotFound, &got)
	if got.Error != "no_edition" || got.Message != "Your first paper is due at 6:30 am." {
		t.Fatalf("no edition: %+v", got)
	}
}
