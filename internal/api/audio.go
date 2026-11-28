package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/irashack/night-desk/internal/audio"
	"github.com/irashack/night-desk/internal/edition"
)

// audioStatus is a date's audio edition as the agent sees it.
type audioStatus struct {
	Date string `json:"date"`
	// State: off (the paper has no audio edition), waiting (for a script or
	// the headlines' turn), ready, or failed.
	State string `json:"state" enum:"off,waiting,ready,failed"`
	// Kind is the rendered edition: update (the agent's script) or
	// headlines (the template).
	Kind string `json:"kind,omitempty" enum:"update,headlines"`
	// Script says whether an agent script is stored for the date.
	Script          bool            `json:"script"`
	DurationSeconds int             `json:"duration_seconds,omitempty"`
	Chapters        []audio.Chapter `json:"chapters,omitempty"`
	RenderedAt      string          `json:"rendered_at,omitempty"`
	Error           string          `json:"error,omitempty"`
	// Problems are why the stored script is not used (the edition changed
	// since it was accepted, for example); Warnings are style advice.
	Problems []audio.Problem `json:"problems,omitempty"`
	Warnings []audio.Problem `json:"warnings,omitempty"`
}

func (s *Server) audioStatus(w http.ResponseWriter, r *http.Request) {
	date, ed, ok := s.audioEdition(w, r)
	if !ok {
		return
	}
	jsonResponse(w, 200, s.statusFor(r, date, ed, nil))
}

func (s *Server) statusFor(r *http.Request, date string, ed *edition.Edition, warnings []audio.Problem) audioStatus {
	p := current(r)
	cfg := s.Config()
	st := audioStatus{Date: date, State: "off", Warnings: warnings}
	if !cfg.AudioOn(p.paper) {
		return st
	}
	st.State = "waiting"
	row, _, err := s.Store.ReaderAudio(r.Context(), p.scope, date)
	if err != nil {
		st.State, st.Error = "failed", "storage failed"
		return st
	}
	st.Script = row.Script != nil
	if row.Script != nil {
		// Checked again: the edition may have been replaced since.
		if s, err := audio.Decode(bytes.NewReader(row.Script)); err != nil {
			st.Problems = []audio.Problem{{Path: "", Rule: err.Error()}}
		} else {
			st.Problems, _ = audio.Validate(s, ed, p.paper, audio.CastFor(cfg.Server.Audio, p.paper), date)
		}
	}
	if row.File != "" && s.audioPresent(p.paper.ID, date, row.File) {
		st.State, st.Kind, st.DurationSeconds, st.RenderedAt = "ready", row.Kind, int(row.Duration.Seconds()), row.RenderedAt
		_ = json.Unmarshal(row.Chapters, &st.Chapters)
	}
	if row.Error != "" && row.Attempts > 0 {
		st.Error = row.Error
		if row.Attempts >= audio.MaxAttempts {
			st.State = "failed"
		}
	}
	return st
}

// putAudioScript accepts the agent's script for a published edition. It is
// checked against that edition (every turn cites items in it; names and
// numbers come from the items cited) and rendered by the server shortly after.
func (s *Server) putAudioScript(w http.ResponseWriter, r *http.Request) {
	date, ed, ok := s.audioEdition(w, r)
	if !ok {
		return
	}
	p := current(r)
	cfg := s.Config()
	if !cfg.AudioOn(p.paper) {
		fail(w, 409, "this paper has no audio edition (the operator turns it on with papers[].audio)")
		return
	}
	// Only the newest edition is rendered: a script for an older one would wait forever.
	if newest, _, ok, err := s.Store.NewestDate(r.Context(), p.paper.ID); err != nil {
		s.storageFailed(w)
		return
	} else if !ok || newest != date {
		fail(w, 409, "only the newest edition gets an audio edition")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, audio.MaxScriptSize))
	if err != nil {
		fail(w, 413, "body must be at most 64 KB")
		return
	}
	script, err := audio.Decode(bytes.NewReader(body))
	if err != nil {
		jsonResponse(w, 422, map[string]any{"errors": []problem{{Path: "", Rule: strings.TrimPrefix(err.Error(), "json: ")}}})
		return
	}
	errs, warns := audio.Validate(script, ed, p.paper, audio.CastFor(cfg.Server.Audio, p.paper), date)
	if len(errs) > 0 {
		jsonResponse(w, 422, map[string]any{"errors": errs, "warnings": warns})
		return
	}
	if err := s.Store.PutAudioScript(r.Context(), p.scope, date, script.Encode()); err != nil {
		s.storageFailed(w)
		return
	}
	if s.AudioWake != nil {
		select {
		case s.AudioWake <- struct{}{}:
		default:
		}
	}
	jsonResponse(w, 202, s.statusFor(r, date, ed, warns))
}

func (s *Server) audioEdition(w http.ResponseWriter, r *http.Request) (string, *edition.Edition, bool) {
	date := r.PathValue("date")
	if _, e := edition.ParseDate(date); e != nil {
		fail(w, 400, "date must be YYYY-MM-DD")
		return "", nil, false
	}
	ed, err := s.Store.Edition(r.Context(), current(r).scope, date)
	if errors.Is(err, sql.ErrNoRows) {
		fail(w, 404, "no such edition: publish it first")
		return "", nil, false
	}
	if err != nil {
		fail(w, 500, "storage failed")
		return "", nil, false
	}
	return date, ed, true
}

// audioPresent reports whether a rendered file is on disk (a restore may
// have skipped data_dir/audio). Without AudioDir it trusts the row.
func (s *Server) audioPresent(paper, date, file string) bool {
	if s.AudioDir == "" {
		return true
	}
	_, err := os.Stat(audio.Path(s.AudioDir, paper, date, file))
	return err == nil
}
