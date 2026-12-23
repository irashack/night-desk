package reader

import (
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/store"
	"github.com/irashack/night-desk/internal/usage"
)

// storyView is the reading view: one story set in the paper's type from the
// gathering worker's stored snapshot or the page the reader fetched on its
// first open, or only the link when there is neither.
type storyView struct {
	Item       edition.Item
	Date       string
	Back       string
	Paragraphs []string
	Gathered   string
	// Partial says the snapshot looks shorter than the piece: a paywall or a
	// page that needs script usually leaves only the opening.
	Partial bool
	// Provenance is what the source checks found when the edition was published.
	Provenance *provenanceView
	// Published is when a story from a delayed source appeared at its outlet.
	Published *storyTime
	// Opened says the text is the page the reader fetched on the story's
	// first open, not the gathering worker's snapshot.
	Opened bool
	// Failed is when the reader's fetch on open failed, with no text; Retry
	// says a later open tries again.
	Failed string
	Retry  bool
}

var (
	blankLines = regexp.MustCompile(`\n[ \t\r]*\n`)
	words      = regexp.MustCompile(`\S+`)
)

// paragraphs splits extracted text on blank lines, or on single line breaks
// when the extractor left no blank lines at all.
func paragraphs(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	parts := blankLines.Split(text, -1)
	if len(parts) == 1 {
		parts = strings.Split(text, "\n")
	}
	out := []string{}
	for _, p := range parts {
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// partial guesses that a snapshot holds only part of a piece: very short text,
// or under half of what the edition's reading time promises.
func partial(text string, minutes *int) bool {
	n := len(words.FindAllStringIndex(text, -1))
	if n < 250 {
		return true
	}
	return minutes != nil && n < *minutes*230/2
}

func (s *Server) story(w http.ResponseWriter, r *http.Request) {
	date, id := r.PathValue("date"), r.PathValue("item")
	parsed, err := edition.ParseDate(date)
	if err != nil {
		s.notFound(w, r)
		return
	}
	p := current(r)
	scope := p.scope.PaperScope()
	ed, layout, err := s.Store.EditionWithLayout(r.Context(), scope, date)
	if errors.Is(err, sql.ErrNoRows) {
		s.notFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "Reader unavailable", 500)
		return
	}
	var item *edition.Item
	for _, sec := range ed.Sections {
		for i := range sec.Items {
			if sec.Items[i].ID == id {
				item = &sec.Items[i]
			}
		}
	}
	if item == nil {
		s.notFound(w, r)
		return
	}
	snap, ok, err := s.storySnapshot(r, scope, item.URL)
	if err != nil {
		http.Error(w, "Reader unavailable", 500)
		return
	}
	v := s.base(r)
	if layout != nil {
		v.Paper.Masthead = layout.Masthead
	}
	v.Date = date
	v.Dateline = parsed.Format("Monday, January 2, 2006")
	sv := &storyView{Item: *item, Date: date, Back: p.base + "/e/" + date + "#item-" + item.ID}
	inZone := func(t time.Time) string {
		if loc, err := time.LoadLocation(v.Paper.Timezone); err == nil {
			t = t.In(loc)
		}
		return t.Format("January 2 at 3:04 pm")
	}
	if ok {
		sv.Paragraphs = paragraphs(snap.Text)
		sv.Partial = partial(snap.Text, item.Minutes)
		sv.Gathered = inZone(snap.FetchedAt)
		sv.Opened = snap.Opened
	} else if attempt, tried, err := s.Store.StoryPage(r.Context(), scope, item.URL); err != nil {
		http.Error(w, "Reader unavailable", 500)
		return
	} else if tried && !attempt.OK {
		sv.Failed = inZone(attempt.FetchedAt)
		sv.Retry = !attempt.RetryAt.IsZero()
	}
	checks, err := s.provenance(r.Context(), scope, date, ed, paperZone(v.Paper.Timezone), v.Paper.RetentionDays)
	if err != nil {
		http.Error(w, "Reader unavailable", 500)
		return
	}
	sv.Provenance = checks[item.ID]
	times, err := s.Store.EditionStoryTimes(r.Context(), scope, date)
	if err != nil {
		http.Error(w, "Reader unavailable", 500)
		return
	}
	if at, ok := times[item.ID]; ok {
		sv.Published = &storyTime{at.In(paperZone(v.Paper.Timezone))}
	}
	if len(sv.Paragraphs) == 0 {
		sv.Paragraphs = nil
	}
	v.Story = sv
	s.Usage.Open(p.paper.ID, usage.Story, usage.Web)
	// The snapshot is the reader's own copy: never cached by shared caches,
	// and the page is not indexed.
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex")
	s.render(w, "story", v)
}

// storySnapshot is the story's stored text: the worker's snapshot, or the page
// the reader fetched on first open, fetching it now when neither exists and
// the reader may. A fetch that outlasts the request is kept for the next open.
func (s *Server) storySnapshot(r *http.Request, scope auth.PaperScope, link string) (store.StorySnapshot, bool, error) {
	snap, ok, err := s.Store.ReadableSnapshot(r.Context(), scope, link)
	if err != nil || ok || !s.fetchable(link) {
		return snap, ok, err
	}
	if err := s.openPage(r.Context(), scope, link); err != nil {
		if r.Context().Err() != nil {
			return snap, false, nil
		}
		return snap, false, err
	}
	return s.Store.ReadableSnapshot(r.Context(), scope, link)
}
