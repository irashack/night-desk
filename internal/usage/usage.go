// Package usage counts how readers use their papers, for an operator's
// dashboards: opens, feedback and audio plays per paper. It keeps counts only,
// never who did something, and serves them in Prometheus' text format.
package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/irashack/night-desk/internal/config"
)

// What a reader opened.
const (
	Edition = "edition"
	Story   = "story"
	Push    = "push" // a tap on a "the paper landed" notification
)

// Where a reader opened it.
const (
	Web = "web"
	App = "app"
)

// Counters are a server's usage counts since it started. A nil *Counters
// counts nothing, so tests and the demo need none.
type Counters struct {
	mu       sync.Mutex
	opens    map[[3]string]uint64 // paper, what, via
	feedback map[[2]string]uint64 // paper, kind
	plays    map[string]uint64    // paper
	choices  map[[2]string]uint64 // paper, on|off
}

// New returns empty counters.
func New() *Counters {
	return &Counters{opens: map[[3]string]uint64{}, feedback: map[[2]string]uint64{}, plays: map[string]uint64{}, choices: map[[2]string]uint64{}}
}

// Open counts an edition, story or notification opened on the web or in an app.
func (c *Counters) Open(paper, what, via string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.opens[[3]string{paper, what, via}]++
	c.mu.Unlock()
}

// Feedback counts a recorded 👍, 👎, save or unsave.
func (c *Counters) Feedback(paper, kind string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.feedback[[2]string{paper, kind}]++
	c.mu.Unlock()
}

// Play counts an audio edition starting to play (its first byte served).
func (c *Counters) Play(paper string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.plays[paper]++
	c.mu.Unlock()
}

// AudioChoice counts a reader turning the paper's audio edition on or off.
func (c *Counters) AudioChoice(paper string, on bool) {
	if c == nil {
		return
	}
	choice := "off"
	if on {
		choice = "on"
	}
	c.mu.Lock()
	c.choices[[2]string{paper, choice}]++
	c.mu.Unlock()
}

// Label is the paper label the metrics show: the paper's id, or, when
// hashed, "p-" and the first eight hex digits of its SHA-256 (paper ids are
// often a reader's name).
func Label(paper string, hashed bool) string {
	if !hashed {
		return paper
	}
	sum := sha256.Sum256([]byte(paper))
	return "p-" + hex.EncodeToString(sum[:4])
}

// Write renders the counters and, from cfg, whether each paper gets an audio
// edition.
func (c *Counters) Write(w io.Writer, cfg *config.Config, hashed bool) error {
	var b strings.Builder
	// Paper ids are slugs and the other values are fixed words, so %q quotes
	// them as Prometheus does.
	label := func(p string) string { return Label(p, hashed) }
	head := func(name, kind, help string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s %s\n", name, help, name, kind)
	}
	c.mu.Lock()
	head("nightdesk_reader_opens_total", "counter", "Editions, stories and notifications readers opened, by paper, what and where (web or app).")
	for _, k := range sortedKeys(c.opens) {
		fmt.Fprintf(&b, "nightdesk_reader_opens_total{paper=%q,what=%q,via=%q} %d\n", label(k[0]), k[1], k[2], c.opens[k])
	}
	head("nightdesk_reader_feedback_total", "counter", "Feedback readers recorded (up, down, save, unsave), by paper.")
	for _, k := range sortedKeys(c.feedback) {
		fmt.Fprintf(&b, "nightdesk_reader_feedback_total{paper=%q,kind=%q} %d\n", label(k[0]), k[1], c.feedback[k])
	}
	head("nightdesk_audio_plays_total", "counter", "Audio editions started, by paper.")
	for _, k := range sortedKeys(c.plays) {
		fmt.Fprintf(&b, "nightdesk_audio_plays_total{paper=%q} %d\n", label(k), c.plays[k])
	}
	head("nightdesk_audio_choices_total", "counter", "Readers turning their paper's audio edition on or off.")
	for _, k := range sortedKeys(c.choices) {
		fmt.Fprintf(&b, "nightdesk_audio_choices_total{paper=%q,choice=%q} %d\n", label(k[0]), k[1], c.choices[k])
	}
	c.mu.Unlock()
	head("nightdesk_paper_audio", "gauge", "1 while the paper gets an audio edition.")
	for _, p := range cfg.Papers {
		on := 0
		if cfg.AudioOn(p) {
			on = 1
		}
		fmt.Fprintf(&b, "nightdesk_paper_audio{paper=%q} %d\n", label(p.ID), on)
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// Handler serves GET /metrics.
func (c *Counters) Handler(cfg func() *config.Config, hashed func() bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_ = c.Write(w, cfg(), hashed())
	})
	return mux
}

func sortedKeys[K [2]string | [3]string | string](m map[K]uint64) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i]) < fmt.Sprint(keys[j]) })
	return keys
}
