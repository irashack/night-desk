package reader

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/irashack/night-desk/internal/almanac"
	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/lean"
	"github.com/irashack/night-desk/internal/store"
	"github.com/irashack/night-desk/internal/usage"
	"github.com/irashack/night-desk/internal/weather"
)

type itemView struct {
	edition.Item
	Image, Date     string
	Front           bool
	Up, Down, Saved bool
	Coverage        *lean.Bar
	CoverageWindow  string
	// Opinions are the columns that name this story, in edition order.
	Opinions []opinionView
	Later    []followUp
	// Read is the reading view's address when the paper holds the story's
	// text or will fetch it on first open (FetchOnOpen); empty means only the
	// link to the outlet.
	Read        string
	FetchOnOpen bool
	// Provenance is what the source checks found when the edition was
	// published; nil when no record remains.
	Provenance *provenanceView
	// Published is when a story from a delayed source appeared at its outlet;
	// nil for every other story.
	Published *storyTime
}

// storyTime is a publication time in the paper's time zone.
type storyTime struct{ time.Time }

// Short is the time as an edition shows it, Long as the reading view does.
func (t storyTime) Short() string   { return t.Format("Jan 2, 3:04 pm") }
func (t storyTime) Long() string    { return t.Format("January 2 at 3:04 pm") }
func (t storyTime) Machine() string { return t.Format(time.RFC3339) }

// storyTimes are an edition's delayed stories' publication times by item ID.
func (s *Server) storyTimes(ctx context.Context, scope auth.PaperScope, date, zone string) (map[string]*storyTime, error) {
	times, err := s.Store.EditionStoryTimes(ctx, scope, date)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*storyTime, len(times))
	for id, at := range times {
		out[id] = &storyTime{at.In(paperZone(zone))}
	}
	return out, nil
}

// opinionView is an opinion column shown beside the story it argues about. Lean
// is the outlet's rating label when the edition's ratings cover it. ID is the
// column's item ID, which archive search links to as #item-{ID}.
type opinionView struct {
	ID, Title, URL, Source, Stance, Lean string
	Published                            *storyTime
}

var leanLabels = map[lean.Lean]string{lean.Left: "Left", lean.LeanLeft: "Lean left", lean.Center: "Center", lean.LeanRight: "Lean right", lean.Right: "Right"}

type pageNavigation struct {
	Previous, Next, Title string
	Page, Total           int
}

type sectionView struct {
	Key, Title     string
	Page           int
	Items          []itemView
	Navigation     pageNavigation
	Markets        *edition.Markets
	Attribution    string
	CoverageWindow string
}
type view struct {
	Paper                                config.Paper
	CSRF, Owner, Date, Dateline, Message string
	Number                               int
	Motto                                *edition.Motto
	Lead                                 *itemView
	Sections                             []sectionView
	Facts                                almanac.Day
	Weather                              *weather.Day
	Dates                                []store.ArchiveDay
	Previous, Next                       int
	Unreviewed                           bool
	// Checked is when the edition's stories were checked against their
	// sources; Checks counts how many of them the check could compare.
	Checked string
	Checks  sourceChecks
	Logout  bool
	// Home offers a link back to today's paper under the message.
	Home            bool
	FrontNavigation pageNavigation
	Query           string
	SavedOnly       bool
	SearchIn        string
	Results         []store.SearchResult
	Editing         bool
	Rows            []sectionRow
	// Revision is the editorial revision the Sections rows were read at; the
	// forms post it back so a save never builds on a stale page.
	Revision           int64
	Confirm            *sectionRow
	Problems           []string
	AddTitle, AddBrief string
	PushKey            string
	// Base prefixes the paper's own links: empty for the session's default
	// paper, /p/{paper} for the others it reads.
	Base   string
	Papers []paperLink
	// Detail is an optional line under Message.
	Detail string
	// Spot names the illustration of an empty page: moon, paper or mug.
	Spot string
	// Audio is the edition's audio player, when it has one.
	Audio *audioView
	// AudioChoice offers the paper's reader the Menu's audio edition switch,
	// AudioOn is its state, AudioOffer shows the front page's one-time offer
	// and AudioNote confirms a choice just made.
	AudioChoice, AudioOn, AudioOffer bool
	AudioNote                        string
	// Story is the reading view's story, set only on that page.
	Story *storyView
	// Account and Admin link a local account's pages; SignOut offers sign-out
	// (not in proxy or none mode, which sign in on every request); Banner
	// warns that the server has no sign-in.
	Account, Admin, SignOut bool
	Banner                  string
}

// paperLink is one entry of the masthead's paper switcher.
type paperLink struct {
	Masthead, Href string
	Current        bool
}

func clock(t time.Time) string {
	if t.IsZero() {
		return "—"
	}
	return t.Format("3:04 pm")
}
func period(p almanac.Period) string { return clock(p.Start) + "–" + clock(p.End) }
func (s *Server) base(r *http.Request) view {
	p := current(r)
	owner := sha256.Sum256([]byte(p.scope.Session().CSRF + "\x00" + p.paper.ID))
	v := view{Paper: p.paper, CSRF: p.scope.Session().CSRF, Owner: base64.RawURLEncoding.EncodeToString(owner[:]), Base: p.base,
		Editing: s.Editorial != nil && p.scope.CanEdit()}
	cfg := s.Config()
	switch cfg.AuthMode() {
	case config.AuthOIDC:
		v.SignOut = true
	case config.AuthLocal:
		v.SignOut, v.Account = true, true
		if a, err := s.Store.Account(r.Context(), p.scope.Session().Subject); err == nil {
			v.Admin = a.Admin
		}
	}
	v.Banner = banner(cfg)
	if s.Banner != "" {
		v.Banner = s.Banner
	}
	if s.NoBanner {
		v.Banner = ""
	}
	if papers, refresh := p.scope.Papers(), p.scope.Refresh(); len(papers)+len(refresh) > 1 {
		for i, a := range papers {
			paper, ok := cfg.Paper(a.Paper)
			if !ok {
				continue
			}
			href := "/"
			if i > 0 {
				href = paperBase(a.Paper) + "/"
			}
			v.Papers = append(v.Papers, paperLink{Masthead: paper.Masthead, Href: href, Current: a.Paper == p.paper.ID})
		}
		// Group papers whose membership went stale lead to the stale page,
		// which asks the reader to sign in again.
		for _, id := range refresh {
			if paper, ok := cfg.Paper(id); ok {
				v.Papers = append(v.Papers, paperLink{Masthead: paper.Masthead, Href: paperBase(id) + "/"})
			}
		}
	}
	if s.Push != nil {
		v.PushKey = s.Push.PublicKey()
	}
	if s.Editorial != nil && p.scope.CanEdit() && cfg.Server.Audio.OfferOn() {
		v.AudioChoice, v.AudioOn = true, cfg.AudioOn(p.paper)
	}
	return v
}
func (s *Server) edition(w http.ResponseWriter, r *http.Request) {
	v, err := s.editionView(r, r.PathValue("date"))
	switch {
	case errors.Is(err, errNoEdition):
		empty, err := s.emptyPaperStatus(r.Context(), v.Paper)
		if err != nil {
			http.Error(w, "Reader unavailable", 500)
			return
		}
		v.Message, v.Detail = empty.Headline, empty.Detail
		v.Spot = "moon"
		s.render(w, "message", v)
	case errors.Is(err, errNotInPaper):
		s.notFound(w, r)
	case err != nil:
		http.Error(w, "Reader unavailable", 500)
	default:
		s.Usage.Open(v.Paper.ID, usage.Edition, usage.Web)
		if v.AudioChoice && r.PathValue("date") == "" {
			switch r.URL.Query().Get("audio") {
			case "on":
				v.AudioNote = audioOnNote
			case "off":
				v.AudioNote = audioOffNote
			default:
				_, chosen := s.Editorial.AudioChoice(v.Paper.ID)
				v.AudioOffer = !chosen && !v.AudioOn
			}
		}
		s.render(w, "edition", v)
	}
}

var (
	// errNoEdition: the paper has published nothing yet.
	errNoEdition = errors.New("no edition yet")
	// errNotInPaper: no such date, story or page in the paper.
	errNotInPaper = errors.New("not in the paper")
)

// editionView builds an edition page (the newest when date is empty) for the
// HTML reader and the reader API alike. It returns errNoEdition,
// errNotInPaper or a storage error; v carries the page's base either way.
func (s *Server) editionView(r *http.Request, date string) (view, error) {
	v := s.base(r)
	scope := current(r).scope.PaperScope()
	if date == "" {
		dates, err := s.Store.Dates(r.Context(), scope, 0, 1)
		if err != nil {
			return v, err
		}
		if len(dates) == 0 {
			return v, errNoEdition
		}
		date = dates[0]
	}
	parsed, err := edition.ParseDate(date)
	if err != nil {
		return v, errNotInPaper
	}
	ed, layout, err := s.Store.EditionWithLayout(r.Context(), scope, date)
	if errors.Is(err, sql.ErrNoRows) {
		return v, errNotInPaper
	}
	if err != nil {
		return v, err
	}
	coverage, err := s.Store.EditionCoverage(r.Context(), scope, date)
	if err != nil {
		return v, err
	}
	images, err := s.Store.EditionImages(r.Context(), scope, date)
	if err != nil {
		return v, err
	}
	feedback, err := s.Store.ReaderFeedback(r.Context(), current(r).scope, date)
	if err != nil {
		return v, err
	}
	v.Number, err = s.Store.EditionNumber(r.Context(), scope, date)
	if err != nil {
		return v, err
	}
	v.Unreviewed, err = s.Store.EditionUnreviewed(r.Context(), scope, date)
	if err != nil {
		return v, err
	}
	later, err := s.followUps(r.Context(), scope, v.Paper, date, ed)
	if err != nil {
		return v, err
	}
	v.Date = date
	v.Audio = s.audioFor(r, date)
	v.Dateline = parsed.Format("Monday, January 2, 2006")
	v.Motto = ed.Motto
	sections := editionSections(v.Paper, ed, layout)
	if layout != nil {
		v.Paper.Masthead = layout.Masthead
	}
	// Opinion columns that name a story in this edition are shown beside it.
	kinds := map[string]string{}
	for _, sec := range ed.Sections {
		for _, it := range sec.Items {
			kinds[it.ID] = it.Kind
		}
	}
	published, err := s.storyTimes(r.Context(), scope, date, v.Paper.Timezone)
	if err != nil {
		return v, err
	}
	attached := map[string][]opinionView{}
	for _, sec := range ed.Sections {
		for _, it := range sec.Items {
			if it.Kind != "opinion" || it.About == nil || kinds[*it.About] == "" || kinds[*it.About] == "opinion" {
				continue
			}
			o := opinionView{ID: it.ID, Title: it.Title, URL: it.URL, Source: it.Source, Published: published[it.ID]}
			if it.Stance != nil {
				o.Stance = *it.Stance
			}
			if coverage != nil {
				if rating, ok := coverage.Ratings.Lookup(it.Source, it.URL); ok {
					o.Lean = leanLabels[rating.Lean]
				}
			}
			attached[*it.About] = append(attached[*it.About], o)
		}
	}
	var links []string
	for _, sec := range ed.Sections {
		for _, it := range sec.Items {
			links = append(links, it.URL)
		}
	}
	readable, err := s.Store.ReadableLinks(r.Context(), scope, links)
	if err != nil {
		return v, err
	}
	unfetchable, err := s.Store.UnfetchableLinks(r.Context(), scope, links)
	if err != nil {
		return v, err
	}
	checks, err := s.provenance(r.Context(), scope, date, ed, paperZone(v.Paper.Timezone), v.Paper.RetentionDays)
	if err != nil {
		return v, err
	}
	for _, cfg := range sections {
		section := sectionView{Key: cfg.Key, Title: cfg.Title, Page: len(v.Sections) + 2}
		var opinions []itemView
		for _, sec := range ed.Sections {
			if sec.Key != cfg.Key {
				continue
			}
			for _, it := range sec.Items {
				iv := itemView{Item: it, Image: images[it.ID], Date: date, Up: feedback[it.ID].Vote == "up", Down: feedback[it.ID].Vote == "down", Saved: feedback[it.ID].Saved, Later: later[it.ID]}
				if readable[it.URL] {
					iv.Read = v.Base + "/read/" + date + "/" + it.ID
				} else if !unfetchable[it.URL] && s.fetchable(it.URL) {
					iv.Read, iv.FetchOnOpen = v.Base+"/read/"+date+"/"+it.ID, true
				}
				if coverage != nil {
					if bar, ok := coverage.Items[it.ID]; ok {
						iv.Coverage = &bar
						iv.CoverageWindow = coverageWindow(coverage)
						section.Attribution = coverage.Ratings.Source.Attribution
						section.CoverageWindow = coverageWindow(coverage)
					}
				}
				iv.Published = published[it.ID]
				iv.Opinions = attached[it.ID]
				if pv := checks[it.ID]; pv != nil {
					iv.Provenance = pv
					v.Checked = pv.Checked
					v.Checks.add(pv)
				}
				if it.Kind == "opinion" {
					if it.About == nil || kinds[*it.About] == "" || kinds[*it.About] == "opinion" {
						opinions = append(opinions, iv)
					}
				} else {
					section.Items = append(section.Items, iv)
				}
				if it.ID == ed.Lead && it.Kind != "opinion" {
					lead := iv
					lead.Front = true
					v.Lead = &lead
				}
			}
		}
		section.Items = append(section.Items, opinions...)
		if cfg.Key == v.Paper.MarketsSection() && v.Paper.Boxes.Markets && ed.Boxes != nil && ed.Boxes.Markets != nil && ed.Boxes.Markets.Source != "" && ed.Boxes.Markets.AsOf != "" {
			section.Markets = ed.Boxes.Markets
		}
		v.Sections = append(v.Sections, section)
	}
	targets, titles := []string{"#front"}, []string{"Front page"}
	for _, section := range v.Sections {
		targets = append(targets, "#section-"+section.Key)
		titles = append(titles, section.Title)
	}
	for i := range targets {
		nav := pageNavigation{Title: titles[i], Page: i + 1, Total: len(targets)}
		if i > 0 {
			nav.Previous = targets[i-1]
		}
		if i+1 < len(targets) {
			nav.Next = targets[i+1]
		}
		if i == 0 {
			v.FrontNavigation = nav
		} else {
			v.Sections[i-1].Navigation = nav
		}
	}
	if v.Paper.Latitude != nil && v.Paper.Longitude != nil {
		loc, err := time.LoadLocation(v.Paper.Timezone)
		if err != nil {
			return v, err
		}
		if v.Paper.Boxes.Sun || v.Paper.Boxes.Solunar {
			v.Facts = almanac.Compute(parsed, *v.Paper.Latitude, *v.Paper.Longitude, loc)
		}
		if v.Paper.Boxes.Weather && s.Weather != nil {
			v.Weather = s.Weather.Forecast(r.Context(), v.Paper.ID, *v.Paper.Latitude, *v.Paper.Longitude, v.Paper.Timezone, date, v.Paper.Metric())
		}
	}
	return v, nil
}
func (s *Server) archive(w http.ResponseWriter, r *http.Request) {
	page := 1
	if q := r.URL.Query().Get("page"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 1 || n > 1000000 {
			s.notFound(w, r)
			return
		}
		page = n
	}
	dates, err := s.Store.ArchiveDays(r.Context(), current(r).scope.PaperScope(), (page-1)*60, 61)
	if err != nil {
		http.Error(w, "Reader unavailable", 500)
		return
	}
	v := s.base(r)
	v.Dates = dates
	if page == 1 && len(dates) == 0 {
		empty, err := s.emptyPaperStatus(r.Context(), v.Paper)
		if err != nil {
			http.Error(w, "Reader unavailable", 500)
			return
		}
		v.Message = empty.Headline
	}
	if page > 1 {
		v.Previous = page - 1
	}
	if len(dates) > 60 {
		v.Dates = dates[:60]
		v.Next = page + 1
	}
	s.render(w, "archive", v)
}
func (s *Server) feedback(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	if !validCSRF(r) {
		http.Error(w, "Invalid CSRF token", 403)
		return
	}
	if !samePaper(r) {
		http.Error(w, otherPaper, http.StatusConflict)
		return
	}
	switch s.recordFeedback(r, r.PostForm.Get("date"), r.PostForm.Get("item"), r.PostForm.Get("kind")) {
	case nil:
		w.WriteHeader(http.StatusNoContent)
	case errBadFeedback:
		http.Error(w, "Invalid feedback", 400)
	case errNotInPaper:
		http.NotFound(w, r)
	default:
		http.Error(w, "Feedback unavailable", 500)
	}
}

var errBadFeedback = errors.New("invalid feedback")

// recordFeedback stores a reader's 👍, 👎, save or unsave on an item of the
// selected paper's edition: errBadFeedback for another kind, errNotInPaper
// when the edition or item does not exist.
func (s *Server) recordFeedback(r *http.Request, date, item, kind string) error {
	if kind != "up" && kind != "down" && kind != "save" && kind != "unsave" {
		return errBadFeedback
	}
	if _, err := edition.ParseDate(date); err != nil {
		return errNotInPaper
	}
	p := current(r)
	ed, err := s.Store.Edition(r.Context(), p.scope.PaperScope(), date)
	if errors.Is(err, sql.ErrNoRows) {
		return errNotInPaper
	}
	if err != nil {
		return err
	}
	found := false
	for _, sec := range ed.Sections {
		for _, it := range sec.Items {
			if it.ID == item {
				found = true
			}
		}
	}
	if !found {
		return errNotInPaper
	}
	session := p.scope.Session()
	if err := s.Store.AddFeedback(r.Context(), p.scope.PaperScope(), store.Feedback{Date: date, ItemID: item, Kind: kind, ReaderIssuer: session.Issuer, ReaderSubject: session.Subject}); err != nil {
		return err
	}
	s.Usage.Feedback(p.paper.ID, kind)
	return nil
}
