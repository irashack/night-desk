package reader

import (
	"encoding/json"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/irashack/night-desk/internal/audio"
	"github.com/irashack/night-desk/internal/edition"
)

// audioView is an edition's audio player.
type audioView struct {
	URL      string          `json:"url"`
	Expires  time.Time       `json:"expires_at"`
	Seconds  int             `json:"duration_seconds"`
	Kind     string          `json:"kind"`
	Chapters []audio.Chapter `json:"chapters"`
	// Refresh is where the player asks for a fresh URL (the page may have
	// been read from the offline copy after its URL expired).
	Refresh string `json:"-"`
	Length  string `json:"-"`
}

// audioFor returns the date's rendered audio for the signed-in reader, or nil.
func (s *Server) audioFor(r *http.Request, date string) *audioView {
	p := current(r)
	if s.Audio == nil || !s.Config().AudioOn(p.paper) {
		return nil
	}
	row, ok, err := s.Store.ReaderAudio(r.Context(), p.scope.PaperScope(), date)
	if err != nil || !ok || row.File == "" || !audio.ValidFile(row.File) {
		return nil
	}
	if _, err := os.Stat(audio.Path(s.AudioDir, p.paper.ID, date, row.File)); err != nil {
		return nil // gone (a restore without data_dir/audio); the loop renders it again
	}
	exp := audio.Expiry(s.now())
	v := &audioView{URL: s.Audio.URL(p.paper.ID, date, row.File, exp), Expires: exp.UTC().Truncate(time.Second), Seconds: int(row.Duration.Seconds()), Kind: row.Kind, Chapters: []audio.Chapter{}}
	_ = json.Unmarshal(row.Chapters, &v.Chapters)
	v.Refresh = p.base + "/listen/" + date
	v.Length = minutes(v.Seconds)
	return v
}

func minutes(sec int) string {
	m := (sec + 30) / 60
	if m <= 1 {
		return "1 minute"
	}
	return strconv.Itoa(m) + " minutes"
}

// listen answers the player with a fresh signed URL for a date's audio.
func (s *Server) listen(w http.ResponseWriter, r *http.Request) {
	date := r.PathValue("date")
	if _, err := edition.ParseDate(date); err != nil {
		http.NotFound(w, r)
		return
	}
	v := s.audioFor(r, date)
	if v == nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// audioFile serves a rendered audio file to whoever holds its signed URL. It
// reads no session: iOS's media loader drops HttpOnly cookies, and a cookie
// check made every iPhone playback loop back to sign-in.
func (s *Server) audioFile(w http.ResponseWriter, r *http.Request) {
	paper, date, file := r.PathValue("paper"), r.PathValue("date"), strings.TrimSuffix(r.PathValue("file"), ".flac")
	q := r.URL.Query()
	if s.Audio == nil || !strings.HasSuffix(r.PathValue("file"), ".flac") || !audio.ValidFile(file) || !s.Audio.Check(paper, date, file, q.Get("exp"), q.Get("sig"), s.now()) {
		http.Error(w, "This audio link has expired. Reopen the paper to listen.", http.StatusForbidden)
		return
	}
	p, ok := s.Config().Paper(paper)
	if !ok || !s.Config().AudioOn(p) {
		http.NotFound(w, r)
		return
	}
	row, ok, err := s.Store.AudioFor(r.Context(), paper, date)
	if err != nil || !ok || row.File != file {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(audio.Path(s.AudioDir, paper, date, file))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if rg := r.Header.Get("Range"); r.Method == http.MethodGet && (rg == "" || strings.HasPrefix(rg, "bytes=0-")) {
		s.Usage.Play(paper) // a start, not every range request of one playback
	}
	w.Header().Set("Content-Type", "audio/flac")
	w.Header().Set("Cache-Control", "private, max-age=43200, immutable")
	w.Header().Set("Content-Disposition", "inline")
	http.ServeContent(w, r, file+".flac", st.ModTime(), f)
}

const (
	audioOnNote  = "Audio is on. The player appears here once the update is ready."
	audioOffNote = "Audio is off. Turn it on any time in the menu."
)

// audioChoice records the paper's reader turning its audio edition on or off
// (the front page's offer and the Menu's switch), then shows the front page.
func (s *Server) audioChoice(w http.ResponseWriter, r *http.Request) {
	p := current(r)
	if s.Editorial == nil || !p.scope.CanEdit() || !s.Config().Server.Audio.OfferOn() {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if r.ParseForm() != nil {
		http.Error(w, "Invalid form", 400)
		return
	}
	if !validCSRF(r) {
		http.Error(w, "Invalid CSRF token", 403)
		return
	}
	if !samePaper(r) {
		s.wrongPaper(w, r)
		return
	}
	choice := r.PostForm.Get("audio")
	if choice != "on" && choice != "off" {
		http.Error(w, "Invalid form", 400)
		return
	}
	if err := s.Editorial.SetAudio(r.Context(), p.scope.PaperScope(), choice == "on"); err != nil {
		http.Error(w, "Audio choice unavailable", 500)
		return
	}
	s.Usage.AudioChoice(p.paper.ID, choice == "on")
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, p.base+"/?audio="+choice, http.StatusSeeOther)
}
