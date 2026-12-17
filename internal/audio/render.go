package audio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
)

// Loudness target and ceiling: the podcast norm (−16 LUFS), with peaks
// limited to −1.5 dBFS.
const (
	TargetLUFS  = -16.0
	CeilingDBFS = -1.5
	// MaxAudio bounds a rendered edition.
	MaxAudio = 12 * time.Minute
)

// Default gaps between turns: a reply, a handoff to another voice and a new story.
const (
	GapReply   = 0.2
	GapHandoff = 0.35
	GapStory   = 0.8
)

// maxClip bounds one turn's WAV: about five minutes at 48 kHz.
const maxClip = 32 << 20

// Chapter marks where a story starts in the audio.
type Chapter struct {
	Title string  `json:"title"`
	Start float64 `json:"start_seconds"`
	Item  string  `json:"item,omitempty"`
}

// Result is a rendered audio edition.
type Result struct {
	FLAC     []byte
	Duration time.Duration
	Chapters []Chapter
}

// TTS speaks one turn. Speech (Kokoro and other OpenAI-compatible servers)
// and ElevenLabs implement it.
type TTS interface {
	Say(ctx context.Context, voice, text string, speed float64) ([]int16, int, error)
	// UsesPhonemes reports whether inline pronunciations reach the service.
	UsesPhonemes() bool
}

// Speech is an OpenAI-compatible text-to-speech API.
type Speech struct {
	BaseURL, Model, Key string
	Phonemes            bool
	Client              *http.Client
}

// NewSpeech returns the speech client for an install's audio settings.
func NewSpeech(a *config.Audio, key string) *Speech {
	return &Speech{BaseURL: strings.TrimRight(a.BaseURL, "/"), Model: a.Model, Key: key, Phonemes: a.PhonemesOn(),
		Client: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// UsesPhonemes reports whether inline pronunciations reach the service.
func (s *Speech) UsesPhonemes() bool { return s.Phonemes }

// Say renders one turn as 16-bit PCM.
func (s *Speech) Say(ctx context.Context, voice, text string, speed float64) ([]int16, int, error) {
	body, _ := json.Marshal(map[string]any{"model": s.Model, "voice": voice, "input": text, "response_format": "wav", "speed": speed, "stream": false})
	var last error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			case <-time.After(time.Duration(attempt) * 2 * time.Second):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.BaseURL+"/audio/speech", bytes.NewReader(body))
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		if s.Key != "" {
			req.Header.Set("Authorization", "Bearer "+s.Key)
		}
		res, err := s.Client.Do(req)
		if err != nil {
			last = err
			continue
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, maxClip+1))
		res.Body.Close()
		if err != nil {
			last = err
			continue
		}
		if len(data) > maxClip {
			return nil, 0, errors.New("speech service sent more than 32 MB for one turn")
		}
		if res.StatusCode != http.StatusOK {
			last = fmt.Errorf("speech service answered %d", res.StatusCode)
			if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
				continue
			}
			return nil, 0, last
		}
		return ParseWAV(data)
	}
	return nil, 0, last
}

// Render speaks every turn of the script with the cast's voices and joins
// them: each clip's own edge silence trimmed and replaced by the script's
// gaps, each voice levelled to one loudness, the whole normalised to −16
// LUFS, then encoded as FLAC with a chapter per story.
func Render(ctx context.Context, sp TTS, s *Script, ed *edition.Edition, cast Cast) (*Result, error) {
	titles := map[string]string{}
	for _, sec := range ed.Sections {
		for _, it := range sec.Items {
			titles[it.ID] = it.Title
		}
	}
	var pcm []float32
	rate := 0
	chapters := []Chapter{{Title: "Headlines", Start: 0}}
	current := map[string]bool{}
	var recent []string
	for i, l := range s.Lines {
		speaker, ok := cast.Speakers[l.Who]
		if !ok {
			return nil, fmt.Errorf("line %d: no voice for %q", i, l.Who)
		}
		speed := speaker.Speed
		if l.Speed != nil {
			if l.Speed.Name != "" {
				speed = cast.Speeds[l.Speed.Name]
			} else {
				speed = l.Speed.Value
			}
		}
		if speed == 0 {
			speed = 1
		}
		text := Plain(l.Text)
		if sp.UsesPhonemes() {
			text = pronounce(l.Text, cast)
		}
		clip, r, err := sp.Say(ctx, speaker.Voice, text, speed)
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i, err)
		}
		if rate == 0 {
			rate = r
		} else if r != rate {
			return nil, fmt.Errorf("line %d: the speech service changed sample rate (%d, then %d)", i, rate, r)
		}
		f := Trim(ToFloat(clip), rate)
		Level(f)
		// A turn about one or two stories none of which is the current
		// chapter's starts a new chapter; a headline roll (three or more) does not.
		story := false
		if len(l.Items) > 0 && len(l.Items) <= 2 {
			story = true
			for _, id := range l.Items {
				if current[id] {
					story = false
				}
			}
		}
		gap := GapHandoff
		switch {
		case i == 0:
			gap = 0
		case story:
			gap = GapStory
		case len(recent) > 0 && recent[len(recent)-1] == l.Who:
			gap = GapHandoff
		case contains(recent, l.Who):
			gap = GapReply
		}
		if l.Gap != nil {
			gap = *l.Gap
		}
		silence := int(gap * float64(rate))
		if len(pcm)+silence+len(f) > int(MaxAudio.Seconds())*rate {
			return nil, errors.New("audio would run past twelve minutes")
		}
		pcm = append(pcm, make([]float32, silence)...)
		if story {
			current = map[string]bool{}
			for _, id := range l.Items {
				current[id] = true
			}
			start := float64(len(pcm)) / float64(rate)
			if len(chapters) == 1 && chapters[0].Start == 0 && start < 1 {
				chapters = chapters[:0]
			}
			chapters = append(chapters, Chapter{Title: titles[l.Items[0]], Start: round1(start), Item: l.Items[0]})
		}
		pcm = append(pcm, f...)
		recent = append(recent, l.Who)
		if len(recent) > 3 {
			recent = recent[1:]
		}
	}
	if rate == 0 || len(pcm) == 0 {
		return nil, errors.New("the speech service returned no audio")
	}
	Normalize(pcm, rate, TargetLUFS, CeilingDBFS)
	var out bytes.Buffer
	if err := EncodeFLAC(&out, ToInt16(pcm), rate); err != nil {
		return nil, err
	}
	return &Result{FLAC: out.Bytes(), Duration: time.Duration(len(pcm)) * time.Second / time.Duration(rate), Chapters: chapters}, nil
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// pronounce applies the paper's pronunciations as inline phonemes
// ([Karen](/kˈɛɹən/)), leaving any the script already marks.
func pronounce(text string, cast Cast) string {
	if len(cast.Pronounce) == 0 {
		return text
	}
	var b strings.Builder
	last := 0
	for _, m := range phonemeLink.FindAllStringIndex(text, -1) {
		b.WriteString(pronounceWords(text[last:m[0]], cast.Pronounce))
		b.WriteString(text[m[0]:m[1]])
		last = m[1]
	}
	b.WriteString(pronounceWords(text[last:], cast.Pronounce))
	return b.String()
}

func pronounceWords(text string, dict map[string]string) string {
	var b strings.Builder
	last := 0
	for _, m := range wordPattern.FindAllStringIndex(text, -1) {
		w := strings.TrimRight(text[m[0]:m[1]], ".")
		end := m[0] + len(w)
		base, suffix := w, ""
		for _, s := range []string{"'s", "’s"} {
			if strings.HasSuffix(w, s) {
				base, suffix = strings.TrimSuffix(w, s), s
			}
		}
		if p, ok := dict[base]; ok {
			b.WriteString(text[last:m[0]])
			b.WriteString("[" + base + "](/" + p + "/)" + suffix)
			last = end
		}
	}
	b.WriteString(text[last:])
	return b.String()
}
