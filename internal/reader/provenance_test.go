package reader

import (
	"strings"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/candidate"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/store"
)

func TestProvenanceFromWarnings(t *testing.T) {
	ed := &edition.Edition{Sections: []edition.Section{
		{Key: "a", Items: []edition.Item{
			{ID: "clean", Source: "Wire"},
			{ID: "numbers", Source: "Wire", URL: "https://wire.example/n", Sources: []edition.Source{{URL: "https://second.example/x"}}},
		}},
		{Key: "b", Items: []edition.Item{
			{ID: "unchecked", Source: "Herald", URL: "https://herald.example/a"},
			{ID: "partial", Source: "Herald", URL: "https://herald.example/b", Sources: []edition.Source{{URL: "https://c.example/1", Outlet: "C"}, {URL: "https://d.example/1", Outlet: "D"}}},
			{ID: "twice", Source: "Wire", URL: "https://wire.example/1", Sources: []edition.Source{{URL: "https://wire.example/2", Outlet: "Wire"}, {URL: "https://wire.example/3", Outlet: "Wire"}}},
			{ID: "many", Source: "Wire", URL: "https://wire.example/m", Sources: []edition.Source{{URL: "https://www.herald.example/m"}, {URL: "https://c.example/m", Outlet: "C"}}},
		}},
	}}
	warnings := []store.DiagnosticProblem{
		{Path: "sections[0].items[1].summary", Rule: "unsupported-number: 42"},
		{Path: "sections[0].items[1].summary", Rule: "unsupported-number: 42"},
		{Path: "sections[0].items[1].title", Rule: "unsupported-name: Smith"},
		{Path: "sections[0].items[1].sources[0].url", Rule: "source fetch failed; claim unverified"},
		{Path: "sections[1].items[0].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[1].items[1].sources[1].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[1].items[2].sources[0].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[1].items[2].sources[1].url", Rule: "no stored snapshot of this source; claim unverified"},
		// Not about a story's sources, or out of range: ignored.
		{Path: "lead", Rule: "missing"},
		{Path: "sections[4].items[0].title", Rule: "unsupported-name: X"},
		{Path: "sections[0].items[0].kind", Rule: "unknown"},
	}
	at := time.Date(2026, 11, 25, 5, 4, 0, 0, time.UTC)
	got := provenanceFrom(ed, warnings, at)
	// A story citing no page has nothing to compare: no line.
	if v := got["clean"]; v != nil {
		t.Fatalf("clean: %+v", v)
	}
	v := got["numbers"]
	if v.Status != "notes" || v.Summary != "2 details to double-check" || len(v.Notes) != 2 || v.Compared != 1 || v.Cited != 2 || v.Checked != "Nov 25, 5:04 am UTC" {
		t.Fatalf("numbers: %+v", v)
	}
	want := []string{"The figure “42” in the summary is not in the source.", "The name “Smith” in the headline is not in the source."}
	for i := range want {
		if v.Notes[i] != want[i] {
			t.Fatalf("note %d = %q, want %q", i, v.Notes[i], want[i])
		}
	}
	// No stored copy of the only source: a plain "Not checked", no flag.
	if v := got["unchecked"]; v == nil || v.Status != "unchecked" || v.Summary != "Not checked" || len(v.Notes) != 0 || v.Compared != 0 || v.Cited != 1 {
		t.Fatalf("unchecked: %+v", v)
	}
	if v := got["partial"]; v.Status != "checked" || v.Summary != "Checked against Herald and C" || len(v.Notes) != 0 {
		t.Fatalf("partial: %+v", v)
	}
	if v := got["twice"]; v.Status != "checked" || v.Summary != "Checked against Wire" || len(v.Notes) != 0 || v.Compared != 1 || v.Cited != 3 {
		t.Fatalf("twice: %+v", v)
	}
	if v := got["many"]; v.Summary != "Checked against Wire and 2 other sources" {
		t.Fatalf("many: %+v", v)
	}
}

func TestSourceChecksLine(t *testing.T) {
	var c sourceChecks
	for _, v := range []*provenanceView{
		nil, // a story citing no page is not counted
		{Status: "checked"},
		{Status: "notes", Notes: []string{"a", "b"}},
		{Status: "unchecked"},
		{Status: "unchecked"},
	} {
		c.add(v)
	}
	if c != (sourceChecks{Stories: 4, Compared: 2, Notes: 2, Unchecked: 2}) {
		t.Fatalf("counts: %+v", c)
	}
	for _, tc := range []struct {
		c    sourceChecks
		want string
	}{
		{c, "2 of 4 stories compared; 2 details to double-check; 2 not checked"},
		{sourceChecks{Stories: 15, Compared: 15}, "15 of 15 stories compared"},
		{sourceChecks{Stories: 1, Compared: 1, Notes: 1}, "1 of 1 story compared; 1 detail to double-check"},
		{sourceChecks{Stories: 3, Unchecked: 3}, "0 of 3 stories compared; 3 not checked"},
	} {
		if got := tc.c.Line(); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.c, got, tc.want)
		}
	}
}

func TestProvenanceOnPages(t *testing.T) {
	f := setup(t)
	ed := sampleEdition()
	date := "2026-11-24"
	// Without a publish record the paper shows no source-check lines.
	f.publish(t, f.a, date, ed, nil)
	r := f.signIn(t, "")
	r.Body.Close()
	if html := body(t, f.get(t, "/e/"+date)); strings.Contains(html, `class="pv`) {
		t.Fatal("source-check line without a record")
	}
	// The story's text is stored so the reading view has it.
	if err := f.db.UpsertCandidates(t.Context(), f.a, []candidate.Candidate{{Section: "economy", CanonicalURL: "https://example.test/story", Outlet: "Wire", Title: "Story", FetchedAt: time.Now().UTC(), Text: "Text.", State: "ok"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.PublishWithDiagnostics(t.Context(), f.a, date, ed, nil, store.PublishDiagnostics{Path: "put", SourceChecks: []store.SourceCheckCount{{Status: "failed", Rule: "unsupported-number", Count: 1}}, Warnings: []store.DiagnosticProblem{
		{Path: "sections[1].items[0].summary", Rule: "unsupported-number: 1,200"},
		{Path: "sections[0].items[0].url", Rule: "no stored snapshot of this source; claim unverified"},
	}}); err != nil {
		t.Fatal(err)
	}
	html := body(t, f.get(t, "/e/"+date))
	for _, want := range []string{
		`<details class="pv notes"><summary>1 detail to double-check</summary><ul><li>The figure “1,200” in the summary is not in the source.</li>`,
		// The header counts what was compared instead of claiming every story was.
		`<p class="pv-at">Source check, `,
		`: 1 of 2 stories compared; 1 detail to double-check; 1 not checked</p>`,
		// A story with no stored copy of its page says so, without the "!" flag.
		`<p class="pv unchecked">Not checked</p>`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("edition lacks %q", want)
		}
	}
	for _, gone := range []string{"Checked against sources", "Not checked against", "pv notes\"><summary>Not checked"} {
		if strings.Contains(html, gone) {
			t.Fatalf("edition shows %q", gone)
		}
	}
	html = body(t, f.get(t, "/read/"+date+"/faith-a"))
	if !strings.Contains(html, `<details class="pv unchecked"><summary>Not checked</summary><p>When this edition went out, Night Desk had no copy of the page this story cites`) {
		t.Fatal("reading view lacks the unchecked explanation")
	}
	html = body(t, f.get(t, "/read/"+date+"/story-a"))
	if !strings.Contains(html, `<details class="pv notes"><summary>1 detail to double-check</summary><p>When this edition went out, `) || !strings.Contains(html, "1,200") {
		t.Fatal("reading view lacks the source check")
	}
	// A later publish without findings replaces the record.
	if err := f.db.PublishWithDiagnostics(t.Context(), f.a, date, ed, nil, store.PublishDiagnostics{Path: "put", SourceChecks: []store.SourceCheckCount{{Status: "passed", Rule: "source text", Count: 1}}}); err != nil {
		t.Fatal(err)
	}
	if html := body(t, f.get(t, "/e/"+date)); strings.Contains(html, "1,200") || !strings.Contains(html, `<p class="pv checked">Checked against `) || !strings.Contains(html, ": 2 of 2 stories compared</p>") {
		t.Fatal("stale source-check record shown")
	}
}

// When Night Desk kept no copy of any page an edition cites (a deployment that
// gathers no pages), nothing was compared: no story gets a "Not checked" mark
// and the masthead gets no source-check line. Findings still show.
func TestProvenanceNoStoredPages(t *testing.T) {
	ed := &edition.Edition{Sections: []edition.Section{{Key: "a", Items: []edition.Item{
		{ID: "one", Source: "Wire", URL: "https://wire.example/1"},
		{ID: "two", Source: "Herald", URL: "https://herald.example/2", Sources: []edition.Source{{URL: "https://c.example/2", Outlet: "C"}}},
		{ID: "cut", Source: "Wire", URL: "https://wire.example/3"},
	}}}}
	warnings := []store.DiagnosticProblem{
		{Path: "sections[0].items[0].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[0].items[1].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[0].items[1].sources[0].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[0].items[2].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[0].items[2].summary", Rule: "truncated"},
	}
	got := provenanceFrom(ed, warnings, time.Date(2026, 12, 14, 5, 0, 0, 0, time.UTC))
	if len(got) != 1 || got["cut"] == nil || got["cut"].Status != "notes" {
		t.Fatalf("got %+v", got)
	}
	// Without the finding, nothing at all.
	if got := provenanceFrom(ed, warnings[:4], time.Now()); len(got) != 0 {
		t.Fatalf("got %+v", got)
	}

	f := setup(t)
	date := "2026-12-14"
	page := sampleEdition()
	if err := f.db.PublishWithDiagnostics(t.Context(), f.a, date, page, nil, store.PublishDiagnostics{Path: "put", SourceChecks: []store.SourceCheckCount{{Status: "failed", Rule: "no stored snapshot", Count: 2}}, Warnings: []store.DiagnosticProblem{
		{Path: "sections[0].items[0].url", Rule: "no stored snapshot of this source; claim unverified"},
		{Path: "sections[1].items[0].url", Rule: "no stored snapshot of this source; claim unverified"},
	}}); err != nil {
		t.Fatal(err)
	}
	r := f.signIn(t, "")
	r.Body.Close()
	html := body(t, f.get(t, "/e/"+date))
	for _, gone := range []string{`class="pv`, "Source check, ", "not checked", "Not checked"} {
		if strings.Contains(html, gone) {
			t.Fatalf("edition shows %q", gone)
		}
	}
	if html := body(t, f.get(t, "/read/"+date+"/faith-a")); strings.Contains(html, `class="pv`) {
		t.Fatal("reading view shows a source-check mark")
	}
}
