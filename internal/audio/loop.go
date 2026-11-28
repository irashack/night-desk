package audio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/store"
)

// MaxAttempts bounds renders of one source before the loop gives up on it
// (a new script, edition or voice block starts again).
const MaxAttempts = 4

var fileID = regexp.MustCompile(`^[0-9a-f]{16}$`)

// ValidFile reports whether name is a rendered file's ID.
func ValidFile(name string) bool { return fileID.MatchString(name) }

// Path is where a rendered file lives under the audio directory.
func Path(dir, paper, date, file string) string {
	return filepath.Join(dir, paper, date+"-"+file+".flac")
}

// Loop renders each opted-in paper's newest edition: the agent's script when
// it validates, otherwise, once server.audio.script_wait has passed since
// publication, the headlines briefing. It is a singleton per server.
type Loop struct {
	Store  *store.Store
	Config func() *config.Config
	Dir    string // the audio directory, data_dir/audio
	Log    *slog.Logger
	Now    func() time.Time
	// Wake, when signalled, runs a pass at once (a script just arrived).
	Wake chan struct{}
	// speech replaces the configured speech client (tests).
	speech *Speech
}

func (l *Loop) now() time.Time {
	if l.Now != nil {
		return l.Now()
	}
	return time.Now()
}

// Run passes every 30 seconds, and prunes expired files hourly.
func (l *Loop) Run(ctx context.Context) {
	tick := time.NewTicker(30 * time.Second)
	defer tick.Stop()
	var pruned time.Time
	for {
		l.Pass(ctx)
		if l.now().Sub(pruned) > time.Hour {
			l.Prune(ctx)
			pruned = l.now()
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-l.Wake:
		}
	}
}

// Pass brings every opted-in paper's newest audio up to date.
func (l *Loop) Pass(ctx context.Context) {
	cfg := l.Config()
	if cfg.Server.Audio == nil {
		return
	}
	for _, p := range cfg.Papers {
		if ctx.Err() != nil {
			return
		}
		if !cfg.AudioOn(p) {
			continue
		}
		if err := l.paper(ctx, cfg.Server.Audio, p); err != nil && l.Log != nil {
			l.Log.Error("audio edition failed", "paper", p.ID, "error", err)
		}
	}
}

// Plan is what a date's audio should be rendered from.
type Plan struct {
	Kind   string
	Script *Script
	Source string
	// Problems are why a submitted script was not used.
	Problems []Problem
}

// PlanFor decides what to render for a published edition: the submitted
// script when it validates, otherwise the headlines once wait has passed
// since publication (nil until then).
func PlanFor(a *config.Audio, p config.Paper, ed *edition.Edition, date string, row store.Audio, publishedAt, now time.Time) *Plan {
	cast := CastFor(a, p)
	plan := &Plan{}
	if row.Script != nil {
		s, err := Decode(strings.NewReader(string(row.Script)))
		if err != nil {
			plan.Problems = []Problem{{"", err.Error()}}
		} else if errs, _ := Validate(s, ed, p, cast, date); len(errs) > 0 {
			plan.Problems = errs
		} else {
			plan.Kind, plan.Script = KindUpdate, s
		}
	}
	if plan.Script == nil {
		if now.Before(publishedAt.Add(a.Wait())) {
			return nil
		}
		plan.Kind, plan.Script = KindHeadlines, Headlines(ed, p, date)
	}
	h := sha256.New()
	edJSON, _ := json.Marshal(ed)
	castJSON, _ := json.Marshal(struct {
		Speakers  map[string]config.Speaker
		Speeds    map[string]float64
		Pronounce map[string]string
		Model     string
		Phonemes  bool
	}{cast.Speakers, cast.Speeds, cast.Pronounce, a.Model, a.PhonemesOn()})
	for _, part := range [][]byte{[]byte(plan.Kind), plan.Script.Encode(), edJSON, castJSON} {
		h.Write(part)
		h.Write([]byte{0})
	}
	plan.Source = hex.EncodeToString(h.Sum(nil)[:8])
	return plan
}

func (l *Loop) paper(ctx context.Context, a *config.Audio, p config.Paper) error {
	date, published, ok, err := l.Store.NewestDate(ctx, p.ID)
	if err != nil || !ok {
		return err
	}
	retention := a.Retention()
	if date < l.now().Add(-retention).Format("2006-01-02") {
		return nil // pruned or about to be; never rendered again
	}
	publishedAt, err := time.Parse(time.RFC3339Nano, published)
	if err != nil {
		return fmt.Errorf("published_at: %w", err)
	}
	row, _, err := l.Store.AudioFor(ctx, p.ID, date)
	if err != nil {
		return err
	}
	ed, err := l.Store.PaperEdition(ctx, p.ID, date)
	if err != nil {
		return err
	}
	now := l.now()
	plan := PlanFor(a, p, ed, date, row, publishedAt, now)
	if plan == nil || (row.Source == plan.Source && row.File != "") {
		return nil
	}
	if row.FailedSource == plan.Source {
		if row.Attempts >= MaxAttempts {
			return nil
		}
		if retry, err := time.Parse(time.RFC3339Nano, row.RetryAt); err == nil && now.Before(retry) {
			return nil
		}
	}
	if len(plan.Problems) > 0 && l.Log != nil {
		l.Log.Warn("audio script not used; rendering the headlines", "paper", p.ID, "date", date, "problems", len(plan.Problems), "first", plan.Problems[0].Path+": "+plan.Problems[0].Rule)
	}
	sp := l.speech
	if sp == nil {
		key := ""
		if a.KeyFile != "" {
			b, err := os.ReadFile(a.KeyFile)
			if err != nil {
				return fmt.Errorf("server.audio.key_file unreadable")
			}
			key = strings.TrimSpace(string(b))
		}
		sp = NewSpeech(a, key)
	}
	started := time.Now()
	rctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	res, err := Render(rctx, sp, plan.Script, ed, CastFor(a, p))
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		backoff := time.Duration(5<<min(row.Attempts, 4)) * time.Minute
		if row.FailedSource != plan.Source {
			backoff = 5 * time.Minute
		}
		if e := l.Store.AudioFailed(ctx, p.ID, date, plan.Source, err.Error(), now.Add(backoff)); e != nil {
			return e
		}
		return err
	}
	path := Path(l.Dir, p.ID, date, plan.Source)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, res.FLAC, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	chapters, _ := json.Marshal(res.Chapters)
	old, err := l.Store.AudioRendered(ctx, store.Audio{Paper: p.ID, Date: date, Kind: plan.Kind, Source: plan.Source, File: plan.Source,
		Bytes: int64(len(res.FLAC)), Duration: res.Duration, Chapters: chapters})
	if err != nil {
		os.Remove(path)
		return err
	}
	if old != "" && ValidFile(old) {
		os.Remove(Path(l.Dir, p.ID, date, old))
	}
	if l.Log != nil {
		l.Log.Info("audio edition rendered", "paper", p.ID, "date", date, "kind", plan.Kind, "seconds", int(res.Duration.Seconds()),
			"bytes", len(res.FLAC), "render_seconds", int(time.Since(started).Seconds()))
	}
	return nil
}

// Prune deletes files older than server.audio.retention_days.
func (l *Loop) Prune(ctx context.Context) {
	a := l.Config().Server.Audio
	retention := 30 * 24 * time.Hour
	if a != nil {
		retention = a.Retention()
	}
	expired, err := l.Store.ExpiredAudio(ctx, l.now().Add(-retention).Format("2006-01-02"))
	if err != nil {
		if l.Log != nil {
			l.Log.Error("audio prune failed", "error", err)
		}
		return
	}
	for _, e := range expired {
		if ValidFile(e.File) {
			if err := os.Remove(Path(l.Dir, e.Paper, e.Date, e.File)); err != nil && !os.IsNotExist(err) {
				continue
			}
		}
		_ = l.Store.DeleteAudio(ctx, e.Paper, e.Date)
	}
}
