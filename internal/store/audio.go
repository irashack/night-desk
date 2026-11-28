package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/edition"
)

// Audio is a date's audio edition: the agent's script, when one was
// submitted, and the rendered file, when there is one.
type Audio struct {
	Paper, Date string
	// Script is the agent's submitted script (nil: none).
	Script   json.RawMessage
	ScriptAt string
	// Kind, Source and File describe the rendered file ("" until rendered).
	// Source identifies what it was rendered from, so a newer script or
	// edition renders again.
	Kind, Source, File string
	Bytes              int64
	Duration           time.Duration
	Chapters           json.RawMessage
	RenderedAt         string
	// Attempts counts failed renders of FailedSource; RetryAt is when the
	// next may start.
	Attempts     int
	FailedSource string
	Error        string
	RetryAt      string
}

const audioColumns = `paper_id,date,script,coalesce(script_at,''),coalesce(kind,''),coalesce(source,''),coalesce(file,''),coalesce(bytes,0),coalesce(duration_ms,0),chapters,coalesce(rendered_at,''),attempts,coalesce(failed_source,''),coalesce(error,''),coalesce(retry_at,'')`

func scanAudio(row interface{ Scan(...any) error }) (Audio, error) {
	var a Audio
	var script, chapters sql.NullString
	var ms int64
	err := row.Scan(&a.Paper, &a.Date, &script, &a.ScriptAt, &a.Kind, &a.Source, &a.File, &a.Bytes, &ms, &chapters, &a.RenderedAt, &a.Attempts, &a.FailedSource, &a.Error, &a.RetryAt)
	if script.Valid {
		a.Script = json.RawMessage(script.String)
	}
	if chapters.Valid {
		a.Chapters = json.RawMessage(chapters.String)
	}
	a.Duration = time.Duration(ms) * time.Millisecond
	return a, err
}

// PutAudioScript records the agent's script for a published date, replacing
// an earlier one; the render loop picks it up. Resending the same script
// keeps its failure count, so a retry loop cannot defeat the render backoff.
func (s *Store) PutAudioScript(ctx context.Context, scope auth.PaperScope, date string, script []byte) error {
	paper, err := scopeID(scope)
	if err != nil {
		return err
	}
	if _, err = edition.ParseDate(date); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO edition_audio(paper_id,date,script,script_at) VALUES(?,?,?,?)
		ON CONFLICT(paper_id,date) DO UPDATE SET script_at=excluded.script_at,
		attempts=CASE WHEN script IS excluded.script THEN attempts ELSE 0 END,
		failed_source=CASE WHEN script IS excluded.script THEN failed_source END,
		error=CASE WHEN script IS excluded.script THEN error END,
		retry_at=CASE WHEN script IS excluded.script THEN retry_at END,
		script=excluded.script`,
		paper, date, string(script), now())
	return err
}

// AudioFor reads a date's audio row; ok is false when there is none.
func (s *Store) AudioFor(ctx context.Context, paper, date string) (Audio, bool, error) {
	a, err := scanAudio(s.db.QueryRowContext(ctx, `SELECT `+audioColumns+` FROM edition_audio WHERE paper_id=? AND date=?`, paper, date))
	if errors.Is(err, sql.ErrNoRows) {
		return Audio{}, false, nil
	}
	return a, err == nil, err
}

// ReaderAudio is AudioFor for a signed-in reader's or agent's paper.
func (s *Store) ReaderAudio(ctx context.Context, scope auth.PaperScope, date string) (Audio, bool, error) {
	paper, err := scopeID(scope)
	if err != nil {
		return Audio{}, false, err
	}
	return s.AudioFor(ctx, paper, date)
}

// AudioRendered records a finished render and returns the file it replaces
// ("" when none), for the caller to delete.
func (s *Store) AudioRendered(ctx context.Context, a Audio) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var old sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT file FROM edition_audio WHERE paper_id=? AND date=?`, a.Paper, a.Date).Scan(&old)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO edition_audio(paper_id,date,kind,source,file,bytes,duration_ms,chapters,rendered_at) VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(paper_id,date) DO UPDATE SET kind=excluded.kind, source=excluded.source, file=excluded.file, bytes=excluded.bytes,
		duration_ms=excluded.duration_ms, chapters=excluded.chapters, rendered_at=excluded.rendered_at, attempts=0, failed_source=NULL, error=NULL, retry_at=NULL`,
		a.Paper, a.Date, a.Kind, a.Source, a.File, a.Bytes, a.Duration.Milliseconds(), string(a.Chapters), now())
	if err != nil {
		return "", err
	}
	if err = tx.Commit(); err != nil {
		return "", err
	}
	if old.String == a.File {
		return "", nil
	}
	return old.String, nil
}

// AudioFailed records a failed render of source and when to try again.
func (s *Store) AudioFailed(ctx context.Context, paper, date, source, message string, retry time.Time) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO edition_audio(paper_id,date,attempts,failed_source,error,retry_at) VALUES(?,?,1,?,?,?)
		ON CONFLICT(paper_id,date) DO UPDATE SET attempts=CASE WHEN failed_source IS excluded.failed_source THEN attempts+1 ELSE 1 END,
		failed_source=excluded.failed_source, error=excluded.error, retry_at=excluded.retry_at`,
		paper, date, source, message, retry.UTC().Format(time.RFC3339Nano))
	return err
}

// ExpiredAudio lists the audio rows of dates before cutoff (YYYY-MM-DD).
func (s *Store) ExpiredAudio(ctx context.Context, cutoff string) ([]Audio, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+audioColumns+` FROM edition_audio WHERE date<?`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Audio
	for rows.Next() {
		a, err := scanAudio(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAudio forgets a date's audio entirely.
func (s *Store) DeleteAudio(ctx context.Context, paper, date string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM edition_audio WHERE paper_id=? AND date=?`, paper, date)
	return err
}

// NewestDate is the paper's newest published date and when it was
// published; ok is false before its first edition.
func (s *Store) NewestDate(ctx context.Context, paper string) (date, publishedAt string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT date,published_at FROM editions WHERE paper_id=? ORDER BY date DESC LIMIT 1`, paper).Scan(&date, &publishedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return date, publishedAt, err == nil, err
}

// PaperEdition reads a published edition for the server's own loops, which
// act for a configured paper rather than a key or a reader.
func (s *Store) PaperEdition(ctx context.Context, paper, date string) (*edition.Edition, error) {
	ed, _, err := s.editionWithLayout(ctx, paper, date)
	return ed, err
}
