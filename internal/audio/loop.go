package audio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

var (
	fileID   = regexp.MustCompile(`^[0-9a-f]{16}$`)
	fileName = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}-[0-9a-f]{16}\.flac(\.tmp)?$`)
)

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
	// speech and eleven replace the configured speech clients (tests).
	speech *Speech
	eleven *ElevenLabs
}

// elevenOn reports whether the paper's audio goes to ElevenLabs first.
func elevenOn(a *config.Audio, p config.Paper) bool {
	return a != nil && a.ElevenLabs != nil && p.AudioProvider == config.ProviderElevenLabs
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
	parts := [][]byte{[]byte(plan.Kind), plan.Script.Encode(), edJSON, castJSON}
	if elevenOn(a, p) {
		// Only ElevenLabs papers hash these, so other papers' sources (and
		// files) stay as they were.
		e, _ := json.Marshal(struct {
			Provider, Model, Voice string
			Voices                 map[string]string
		}{config.ProviderElevenLabs, a.ElevenLabs.ModelID(), a.ElevenLabs.Voice, p.AudioVoices})
		parts = append(parts, e)
	}
	for _, part := range parts {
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
	if plan == nil {
		return nil
	}
	if row.Source == plan.Source && row.File != "" {
		// Rendered, unless the file went missing (a restore that skipped
		// data_dir/audio): then render it again.
		if _, err := os.Stat(Path(l.Dir, p.ID, date, row.File)); err == nil || !os.IsNotExist(err) {
			return nil
		}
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
	started := time.Now()
	rctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	failed := func(err error) error {
		if ctx.Err() != nil {
			return nil
		}
		backoff := time.Duration(5<<min(row.Attempts, 4)) * time.Minute
		if row.FailedSource != plan.Source {
			backoff = 5 * time.Minute
		}
		// The backoff runs from the failure, not from the start of a long render.
		if e := l.Store.AudioFailed(ctx, p.ID, date, plan.Source, err.Error(), l.now().Add(backoff)); e != nil {
			return e
		}
		return err
	}
	res, provider, err := l.render(rctx, a, p, plan, ed)
	if err != nil {
		return failed(err)
	}
	// A render takes minutes: if the edition, the script or the voice changed
	// meanwhile, or a newer edition came out, drop this one; the next pass
	// renders what is current.
	if cur, ok := l.current(ctx, a, p, date, publishedAt); !ok || cur != plan.Source {
		return nil
	}
	path := Path(l.Dir, p.ID, date, plan.Source)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return failed(err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, res.FLAC, 0o600); err != nil {
		os.Remove(tmp)
		return failed(err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return failed(err)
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
		l.Log.Info("audio edition rendered", "paper", p.ID, "date", date, "kind", plan.Kind, "provider", provider, "seconds", int(res.Duration.Seconds()),
			"bytes", len(res.FLAC), "render_seconds", int(time.Since(started).Seconds()))
	}
	return nil
}

// render speaks the plan: through ElevenLabs first when the paper chose it,
// and through the install's speech service otherwise or when ElevenLabs
// fails (no credits left, a refused voice, unreachable). It returns which
// provider spoke.
func (l *Loop) render(ctx context.Context, a *config.Audio, p config.Paper, plan *Plan, ed *edition.Edition) (*Result, string, error) {
	cast := CastFor(a, p)
	if elevenOn(a, p) {
		res, err := l.renderEleven(ctx, a.ElevenLabs, p, plan, ed, cast)
		if err == nil {
			return res, config.ProviderElevenLabs, nil
		}
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if l.Log != nil {
			l.Log.Warn("elevenlabs render failed; using the install's speech service", "paper", p.ID, "error", err)
		}
	}
	sp := l.speech
	if sp == nil {
		key := ""
		if a.KeyFile != "" {
			b, err := os.ReadFile(a.KeyFile)
			if err != nil {
				return nil, "", fmt.Errorf("server.audio.key_file unreadable")
			}
			key = strings.TrimSpace(string(b))
		}
		sp = NewSpeech(a, key)
	}
	res, err := Render(ctx, sp, plan.Script, ed, cast)
	return res, config.ProviderKokoro, err
}

func (l *Loop) renderEleven(ctx context.Context, e *config.ElevenLabs, p config.Paper, plan *Plan, ed *edition.Edition, cast Cast) (*Result, error) {
	el := l.eleven
	if el == nil {
		b, err := os.ReadFile(e.KeyFile)
		if err != nil {
			return nil, errors.New("server.audio.elevenlabs.key_file unreadable")
		}
		key := strings.TrimSpace(string(b))
		if key == "" {
			return nil, errors.New("server.audio.elevenlabs.key_file is empty")
		}
		el = NewElevenLabs(e, key)
	}
	var own []string
	if needsOwnVoices(cast, p, e) {
		var err error
		if own, err = el.OwnVoices(ctx); err != nil {
			return nil, err
		}
	}
	cast, err := ElevenCast(cast, p, e, own)
	if err != nil {
		return nil, err
	}
	return Render(ctx, el, plan.Script, ed, cast)
}

// current recomputes what date's audio should be rendered from now; ok is
// false when date is no longer the paper's newest.
func (l *Loop) current(ctx context.Context, a *config.Audio, p config.Paper, date string, publishedAt time.Time) (string, bool) {
	newest, _, ok, err := l.Store.NewestDate(ctx, p.ID)
	if err != nil || !ok || newest != date {
		return "", false
	}
	row, _, err := l.Store.AudioFor(ctx, p.ID, date)
	if err != nil {
		return "", false
	}
	ed, err := l.Store.PaperEdition(ctx, p.ID, date)
	if err != nil {
		return "", false
	}
	cfg := l.Config()
	if cfg.Server.Audio == nil {
		return "", false
	}
	for _, q := range cfg.Papers {
		if q.ID == p.ID && cfg.AudioOn(q) {
			plan := PlanFor(cfg.Server.Audio, q, ed, date, row, publishedAt, l.now())
			if plan == nil {
				return "", false
			}
			return plan.Source, true
		}
	}
	return "", false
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
	// Files no row names (an interrupted render or replacement) go too,
	// once their date is past retention, as do leftover partial files.
	cutoff := l.now().Add(-retention).Format("2006-01-02")
	papers, _ := os.ReadDir(l.Dir)
	for _, paper := range papers {
		if !paper.IsDir() {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(l.Dir, paper.Name()))
		for _, f := range files {
			name := f.Name()
			if !fileName.MatchString(name) {
				continue // not one of ours
			}
			if name[:10] < cutoff || (strings.HasSuffix(name, ".tmp") && l.stale(f)) {
				os.Remove(filepath.Join(l.Dir, paper.Name(), name))
			}
		}
	}
}

// stale reports a partial file older than any render could take.
func (l *Loop) stale(f os.DirEntry) bool {
	info, err := f.Info()
	return err == nil && l.now().Sub(info.ModTime()) > time.Hour
}
