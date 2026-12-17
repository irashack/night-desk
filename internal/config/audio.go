package config

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Audio configures the audio edition: a short spoken news update of each
// opted-in paper, rendered by the server through a text-to-speech service.
// It is off when absent, and a paper still opts in with papers[].audio.
type Audio struct {
	// Provider is the speech API. Only openai-compatible (POST
	// {base_url}/audio/speech, as Kokoro-FastAPI and OpenAI serve it) exists.
	Provider string `json:"provider"`
	// BaseURL is the API root including its version, such as
	// http://kokoro-tts:8880/v1. The operator names it, so a private address is allowed.
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	// KeyFile holds a bearer token for providers that need one.
	KeyFile string `json:"key_file,omitempty"`
	// Phonemes keeps inline pronunciations ([Knuth](/nˈuθ/)) for the
	// provider; without it they are read as the plain word. Default: on for
	// model kokoro, off otherwise.
	Phonemes *bool `json:"phonemes,omitempty"`
	// Voices are the voice names used when a paper's voice block names none.
	Voices AudioVoices `json:"voices,omitzero"`
	// ScriptWait is how long after publication the server waits for an
	// agent's script before it renders the headlines briefing (default 45m).
	ScriptWait string `json:"script_wait,omitempty"`
	// RetentionDays keeps each rendered file this long (default 30).
	RetentionDays int `json:"retention_days,omitempty"`
	// Offer lets each paper's reader turn the audio edition on or off from
	// the reader; their choice wins over papers[].audio, which stays the
	// default for a reader who never chose. Default: on.
	Offer *bool `json:"offer,omitempty"`
	// ElevenLabs, when set, lets a paper choose ElevenLabs' hosted voices
	// (papers[].audio_provider: elevenlabs). The service above stays the
	// default and the fallback when ElevenLabs fails or runs out of credits.
	ElevenLabs *ElevenLabs `json:"elevenlabs,omitempty"`
}

// ElevenLabs configures ElevenLabs' text-to-speech API
// (POST {base_url}/v1/text-to-speech/{voice_id}).
type ElevenLabs struct {
	// KeyFile holds the API key (sent as xi-api-key).
	KeyFile string `json:"key_file"`
	// BaseURL defaults to https://api.elevenlabs.io.
	BaseURL string `json:"base_url,omitempty"`
	// Model defaults to eleven_multilingual_v2.
	Model string `json:"model,omitempty"`
	// Voice is the voice ID a paper uses when its audio_voices names none
	// for a role. Without it, the account's own voices (Voice Design, the
	// only kind a free account may use through the API) are cast in order.
	Voice string `json:"voice,omitempty"`
}

// ElevenLabs defaults.
const (
	ElevenLabsBaseURL = "https://api.elevenlabs.io"
	ElevenLabsModel   = "eleven_multilingual_v2"
)

// URL is the API root.
func (e *ElevenLabs) URL() string {
	if e.BaseURL == "" {
		return ElevenLabsBaseURL
	}
	return strings.TrimRight(e.BaseURL, "/")
}

// ModelID is the model the API is asked for.
func (e *ElevenLabs) ModelID() string {
	if e.Model == "" {
		return ElevenLabsModel
	}
	return e.Model
}

// Audio providers a paper may choose.
const (
	ProviderDefault    = ""
	ProviderKokoro     = "kokoro"
	ProviderElevenLabs = "elevenlabs"
)

// ElevenLabsOn reports whether the paper's audio is spoken by ElevenLabs
// (falling back to the install's speech service).
func (c *Config) ElevenLabsOn(p Paper) bool {
	return c.AudioOn(p) && p.AudioProvider == ProviderElevenLabs && c.Server.Audio.ElevenLabs != nil
}

var (
	elevenVoiceID = regexp.MustCompile(`^[A-Za-z0-9]{8,40}$`)
	elevenModel   = regexp.MustCompile(`^[a-z0-9_]{1,60}$`)
)

func (e *ElevenLabs) check(add func(p, r string)) {
	if e.KeyFile == "" {
		add("server.audio.elevenlabs.key_file", "must name the file holding the API key")
	} else {
		checkText(add, "server.audio.elevenlabs.key_file", e.KeyFile)
	}
	if e.BaseURL != "" {
		u, err := url.Parse(e.BaseURL)
		if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "" {
			add("server.audio.elevenlabs.base_url", "must be an https origin such as https://api.elevenlabs.io")
		}
	}
	if e.Model != "" && !elevenModel.MatchString(e.Model) {
		add("server.audio.elevenlabs.model", "must be a model ID such as eleven_multilingual_v2")
	}
	if e.Voice != "" && !elevenVoiceID.MatchString(e.Voice) {
		add("server.audio.elevenlabs.voice", "must be a voice ID such as JBFqnCBsd6RMkjVDRZzb")
	}
}

// checkPaperAudio checks a paper's provider choice and its voice IDs.
func (c *Config) checkPaperAudio(add func(p, r string), b string, p Paper) {
	switch p.AudioProvider {
	case ProviderDefault, ProviderKokoro:
		if len(p.AudioVoices) > 0 {
			add(b+"audio_voices", "only applies with audio_provider: elevenlabs")
		}
	case ProviderElevenLabs:
		if c.Server.Audio == nil || c.Server.Audio.ElevenLabs == nil {
			add(b+"audio_provider", "elevenlabs needs server.audio.elevenlabs")
		}
	default:
		add(b+"audio_provider", "must be kokoro or elevenlabs")
	}
	names := make([]string, 0, len(p.AudioVoices))
	for r := range p.AudioVoices {
		names = append(names, r)
	}
	sort.Strings(names)
	for _, r := range names {
		if !slug.MatchString(r) {
			add(b+"audio_voices."+r, "must be a cast role: anchor or a correspondent's role")
		}
		if !elevenVoiceID.MatchString(p.AudioVoices[r]) {
			add(b+"audio_voices."+r, "must be a voice ID such as JBFqnCBsd6RMkjVDRZzb")
		}
	}
}

// OfferOn reports whether readers may choose their paper's audio edition.
func (a *Audio) OfferOn() bool { return a != nil && (a.Offer == nil || *a.Offer) }

// AudioVoices are an install's default voices.
type AudioVoices struct {
	Anchor        string `json:"anchor,omitempty"`
	Correspondent string `json:"correspondent,omitempty"`
}

// Voice shapes a paper's audio edition: who speaks and how. The paper's
// editing agent may set it from its own persona (edit_paper); Night Desk
// only reads it.
type Voice struct {
	Anchor         Speaker            `json:"anchor"`
	Correspondents []Speaker          `json:"correspondents,omitempty"`
	Tone           string             `json:"tone,omitempty"`
	SignOff        string             `json:"sign_off,omitempty"`
	Pronounce      map[string]string  `json:"pronounce,omitempty"`
	Speeds         map[string]float64 `json:"speeds,omitempty"`
}

// Speaker is one voice in the cast. Role names a correspondent's desk and is
// what script lines use in "who"; the anchor's role is always "anchor".
type Speaker struct {
	Role  string  `json:"role,omitempty"`
	Name  string  `json:"name,omitempty"`
	Voice string  `json:"voice,omitempty"`
	Speed float64 `json:"speed,omitempty"`
}

// Audio limits shared by the config check and the script validator.
const (
	MaxCorrespondents = 6
	MaxPronunciations = 50
)

var (
	voiceName    = regexp.MustCompile(`^[A-Za-z0-9_.+()-]{1,80}$`)
	phonemeChars = regexp.MustCompile(`^[^/\[\]()\x00-\x1f]{1,80}$`)
	pronounceKey = regexp.MustCompile(`^[\p{L}][\p{L}'’.-]{0,39}$`)
	speedName    = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)
)

// AudioOn reports whether the paper gets an audio edition: the install
// configures a speech service and the paper opts in.
func (c *Config) AudioOn(p Paper) bool { return c.Server.Audio != nil && p.Audio }

// PhonemesOn reports whether inline pronunciations reach the provider.
func (a *Audio) PhonemesOn() bool {
	if a.Phonemes != nil {
		return *a.Phonemes
	}
	return strings.EqualFold(a.Model, "kokoro")
}

// Wait is how long the server waits for an agent's script.
func (a *Audio) Wait() time.Duration {
	d, err := time.ParseDuration(a.ScriptWait)
	if err != nil || d < 0 {
		return 45 * time.Minute
	}
	return d
}

// Retention is how long a rendered file is kept.
func (a *Audio) Retention() time.Duration {
	if a.RetentionDays <= 0 {
		return 30 * 24 * time.Hour
	}
	return time.Duration(a.RetentionDays) * 24 * time.Hour
}

func (a *Audio) check(add func(p, r string)) {
	if a.Provider != "openai-compatible" {
		add("server.audio.provider", "must be openai-compatible")
	}
	u, err := url.Parse(a.BaseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		add("server.audio.base_url", "must be an http(s) URL without credentials, query or fragment, such as http://kokoro-tts:8880/v1")
	}
	checkText(add, "server.audio.model", a.Model)
	if a.KeyFile != "" {
		checkText(add, "server.audio.key_file", a.KeyFile)
	}
	for _, v := range []struct{ path, name string }{{"server.audio.voices.anchor", a.Voices.Anchor}, {"server.audio.voices.correspondent", a.Voices.Correspondent}} {
		if v.name != "" && !voiceName.MatchString(v.name) {
			add(v.path, "must be a voice name such as af_heart")
		}
	}
	if a.ScriptWait != "" {
		if d, err := time.ParseDuration(a.ScriptWait); err != nil || d < 0 || d > 12*time.Hour {
			add("server.audio.script_wait", "must be a duration between 0s and 12h")
		}
	}
	if a.RetentionDays < 0 || a.RetentionDays > 365 {
		add("server.audio.retention_days", "must be between 1 and 365")
	}
	if a.ElevenLabs != nil {
		a.ElevenLabs.check(add)
	}
}

// Roles lists the cast's script roles: anchor first, then each correspondent's.
func (v *Voice) Roles() []string {
	out := []string{"anchor"}
	if v == nil {
		return out
	}
	for _, c := range v.Correspondents {
		out = append(out, c.Role)
	}
	return out
}

// Speaker returns the cast member for a script role.
func (v *Voice) Speaker(role string) (Speaker, bool) {
	if v == nil {
		return Speaker{}, role == "anchor"
	}
	if role == "anchor" {
		return v.Anchor, true
	}
	for _, c := range v.Correspondents {
		if c.Role == role {
			return c, true
		}
	}
	return Speaker{}, false
}

func (v *Voice) check(add func(p, r string), b string) {
	plain := func(p, s string, cap int) {
		checkText(add, p, s)
		if htmlTag.MatchString(s) || strings.Contains(s, "](") {
			add(p, "must be plain text (no HTML tags or Markdown links)")
		}
		if utf8.RuneCountInString(s) > cap {
			add(p, fmt.Sprintf("must be at most %d characters", cap))
		}
	}
	speaker := func(p string, s Speaker, anchor bool) {
		if anchor && s.Role != "" && s.Role != "anchor" {
			add(p+".role", "must be omitted or anchor")
		}
		if !anchor && (!slug.MatchString(s.Role) || s.Role == "anchor") {
			add(p+".role", "must be a slug other than anchor, such as security")
		}
		if s.Name != "" {
			plain(p+".name", s.Name, 40)
		}
		if s.Voice != "" && !voiceName.MatchString(s.Voice) {
			add(p+".voice", "must be a voice name such as af_heart, or a blend such as af_heart(2)+af_bella(1)")
		}
		if s.Speed != 0 && (s.Speed < 0.5 || s.Speed > 2) {
			add(p+".speed", "must be between 0.5 and 2.0")
		}
	}
	speaker(b+"anchor", v.Anchor, true)
	if len(v.Correspondents) > MaxCorrespondents {
		add(b+"correspondents", fmt.Sprintf("must list at most %d correspondents", MaxCorrespondents))
	}
	roles := map[string]bool{}
	for i, c := range v.Correspondents {
		p := fmt.Sprintf("%scorrespondents[%d]", b, i)
		speaker(p, c, false)
		if roles[c.Role] {
			add(p+".role", "must be unique")
		}
		roles[c.Role] = true
	}
	if v.Tone != "" {
		plain(b+"tone", v.Tone, 200)
	}
	if v.SignOff != "" {
		plain(b+"sign_off", v.SignOff, 120)
	}
	if len(v.Pronounce) > MaxPronunciations {
		add(b+"pronounce", fmt.Sprintf("must hold at most %d words", MaxPronunciations))
	}
	words := make([]string, 0, len(v.Pronounce))
	for w := range v.Pronounce {
		words = append(words, w)
	}
	sort.Strings(words)
	for _, w := range words {
		if !pronounceKey.MatchString(w) {
			add(b+"pronounce."+w, "must be a single word")
		}
		if !phonemeChars.MatchString(v.Pronounce[w]) {
			add(b+"pronounce."+w, "must be phonemes without slashes, brackets or parentheses, at most 80 characters")
		}
	}
	for name, s := range v.Speeds {
		if !speedName.MatchString(name) {
			add(b+"speeds."+name, "must be named with a short slug")
		}
		if s < 0.5 || s > 2 {
			add(b+"speeds."+name, "must be between 0.5 and 2.0")
		}
	}
}
