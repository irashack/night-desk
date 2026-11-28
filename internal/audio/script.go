// Package audio makes a paper's audio edition: a short spoken news update an
// anchor and correspondents read from the published edition. Scripts come
// from the paper's agent (validated against the edition) or, failing that,
// from a deterministic headlines template; the server renders them through
// an OpenAI-compatible speech API into a FLAC file with chapters.
package audio

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
)

// Kinds of audio edition.
const (
	KindUpdate    = "update"    // an agent's script: anchor plus correspondents
	KindHeadlines = "headlines" // the template: the anchor reads the headlines
)

// Script limits.
const (
	MaxLines      = 120
	MinLines      = 3
	MaxLineChars  = 500
	MinLineWords  = 4
	MaxWords      = 1300
	MinWords      = 60
	MaxGapSeconds = 2.0
	MaxScriptSize = 64 << 10
)

// Script is an audio edition's text: one entry per spoken turn.
type Script struct {
	Lines []Line `json:"lines" minItems:"3" maxItems:"120"`
}

// Line is one turn. Who is "anchor" or a correspondent's role from the
// paper's voice block; Items are the edition item IDs the turn draws on.
type Line struct {
	Who   string   `json:"who" maxLength:"24"`
	Items []string `json:"items" maxItems:"8"`
	Text  string   `json:"text" maxLength:"500"`
	// Gap is the silence before the turn in seconds (0..2); omitted, the
	// renderer picks 0.2 s for a reply, 0.35 s for a handoff and 0.8 s for a
	// new story.
	Gap *float64 `json:"gap,omitempty" minimum:"0" maximum:"2"`
	// Speed overrides the speaker's speed: a number (0.5..2) or the name of
	// an entry in the voice block's speeds.
	Speed *Speed `json:"speed,omitempty"`
}

// Speed is a line's speed: a number or a named speed from the voice block.
type Speed struct {
	Value float64
	Name  string
}

func (s Speed) MarshalJSON() ([]byte, error) {
	if s.Name != "" {
		return json.Marshal(s.Name)
	}
	return json.Marshal(s.Value)
}

func (s *Speed) UnmarshalJSON(b []byte) error {
	if len(b) > 0 && b[0] == '"' {
		return json.Unmarshal(b, &s.Name)
	}
	return json.Unmarshal(b, &s.Value)
}

// Problem is a validation finding, with a JSON path into the script.
type Problem struct {
	Path string `json:"path"`
	Rule string `json:"rule"`
}

// Decode reads a script strictly: unknown fields and trailing data fail.
func Decode(r io.Reader) (*Script, error) {
	d := json.NewDecoder(io.LimitReader(r, MaxScriptSize+1))
	d.DisallowUnknownFields()
	var s Script
	if err := d.Decode(&s); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, fmt.Errorf("trailing data: expected one JSON value")
	}
	return &s, nil
}

// Hash identifies a script's content.
func (s *Script) Hash() string {
	b, _ := json.Marshal(s)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// Cast is the speakers a paper's audio uses, with voices and speeds resolved
// from the paper's voice block and the install's defaults.
type Cast struct {
	Speakers  map[string]config.Speaker
	Roles     []string
	Speeds    map[string]float64
	Names     []string
	Pronounce map[string]string
}

// Default voices, used when neither the paper nor the install names one.
// They are Kokoro's; another provider's install sets server.audio.voices.
const (
	DefaultAnchorVoice        = "af_heart"
	DefaultCorrespondentVoice = "am_michael"
)

// CastFor resolves the paper's cast. A paper without a voice block has an
// anchor and one correspondent, role "correspondent".
func CastFor(a *config.Audio, p config.Paper) Cast {
	anchorVoice, corrVoice := DefaultAnchorVoice, DefaultCorrespondentVoice
	if a != nil && a.Voices.Anchor != "" {
		anchorVoice = a.Voices.Anchor
	}
	if a != nil && a.Voices.Correspondent != "" {
		corrVoice = a.Voices.Correspondent
	}
	c := Cast{Speakers: map[string]config.Speaker{}, Speeds: map[string]float64{}}
	v := p.Voice
	if v == nil {
		v = &config.Voice{Correspondents: []config.Speaker{{Role: "correspondent"}}}
	}
	add := func(s config.Speaker, role, voice string) {
		s.Role = role
		if s.Voice == "" {
			s.Voice = voice
		}
		if s.Speed == 0 {
			s.Speed = 1
		}
		c.Speakers[role] = s
		c.Roles = append(c.Roles, role)
		if s.Name != "" {
			c.Names = append(c.Names, s.Name)
		}
	}
	add(v.Anchor, "anchor", anchorVoice)
	for _, s := range v.Correspondents {
		add(s, s.Role, corrVoice)
	}
	for k, s := range v.Speeds {
		c.Speeds[k] = s
	}
	c.Pronounce = v.Pronounce
	return c
}

// phonemeLink is an inline pronunciation: [Knuth](/nˈuθ/).
var phonemeLink = regexp.MustCompile(`\[([^\[\]]{1,40})\]\(/([^/()\[\]]{1,80})/\)`)

// Plain is a line's text with inline pronunciations reduced to their words.
func Plain(text string) string { return phonemeLink.ReplaceAllString(text, "$1") }

var (
	sentenceEnd = regexp.MustCompile(`[.?!]+(?:["'”’)]*)(?:\s|$)`)
	wordPattern = regexp.MustCompile(`[\p{L}\p{N}][\p{L}\p{N}'’.-]*`)
	htmlLike    = regexp.MustCompile(`<[/!?]?[a-zA-Z]`)
	aiDisclosed = regexp.MustCompile(`\bAI\b|artificial intelligence|synthetic voice|computer-generated`)
	opinionWord = regexp.MustCompile(`(?i)\b(opinion|column|columnist|argues?|arguing|op-ed|commentary|editorial|essay)\b`)
)

// commonCaps are capitalised words a script may use mid-sentence without a
// source: pronouns, titles and the calendar.
var commonCaps = map[string]bool{"i": true, "i'm": true, "i've": true, "i'd": true, "i'll": true, "ai": true, "ok": true, "okay": true,
	"mr": true, "mrs": true, "ms": true, "dr": true, "monday": true, "tuesday": true, "wednesday": true, "thursday": true, "friday": true,
	"saturday": true, "sunday": true, "january": true, "february": true, "march": true, "april": true, "may": true, "june": true, "july": true,
	"august": true, "september": true, "october": true, "november": true, "december": true, "today": true, "tonight": true}

// Validate checks a script against the published edition it reads from.
// Errors block the script; warnings are style advice.
//
// Every turn must name a speaker in the cast and only items in the edition;
// a capitalised name or a number in a turn must appear in the items it
// cites (or be the paper's own name, the cast's names, a section title or
// the date); the first turn must say the voices are AI; a turn that first
// cites an opinion item must frame it as opinion.
func Validate(s *Script, ed *edition.Edition, p config.Paper, cast Cast, date string) (errs, warns []Problem) {
	bad := func(path, rule string) { errs = append(errs, Problem{path, rule}) }
	warn := func(path, rule string) { warns = append(warns, Problem{path, rule}) }
	if len(s.Lines) < MinLines || len(s.Lines) > MaxLines {
		bad("lines", fmt.Sprintf("must hold %d to %d turns", MinLines, MaxLines))
	}
	items := map[string]edition.Item{}
	for _, sec := range ed.Sections {
		for _, it := range sec.Items {
			items[it.ID] = it
		}
	}
	global := corpus{}
	global.add(p.Masthead, p.Place)
	for _, n := range cast.Names {
		global.add(n)
	}
	for _, sec := range p.Sections {
		global.add(sec.Title)
	}
	if d, err := edition.ParseDate(date); err == nil {
		global.numbers[d.Format("2")] = true
		global.numbers[d.Format("2006")] = true
	}
	global.numbers["1"] = true
	global.numbers["0"] = true
	framed := map[string]bool{}
	words := 0
	for i, l := range s.Lines {
		path := fmt.Sprintf("lines[%d]", i)
		if _, ok := cast.Speakers[l.Who]; !ok {
			bad(path+".who", "must be one of the cast's roles: "+strings.Join(cast.Roles, ", "))
		}
		text := l.Text
		if strings.TrimSpace(text) != text || text == "" || strings.ContainsFunc(text, unicode.IsControl) {
			bad(path+".text", "must be trimmed non-empty text")
			continue
		}
		if utf8.RuneCountInString(text) > MaxLineChars {
			bad(path+".text", fmt.Sprintf("must be at most %d characters", MaxLineChars))
		}
		plain := Plain(text)
		if htmlLike.MatchString(plain) || strings.Contains(plain, "](") {
			bad(path+".text", "must be plain spoken text (no HTML or links; only [word](/phonemes/) pronunciations)")
		}
		n := len(wordPattern.FindAllString(plain, -1))
		words += n
		if n < MinLineWords {
			bad(path+".text", fmt.Sprintf("must have at least %d words: speech engines garble a bare \"Right.\"; fold a reaction into a full sentence", MinLineWords))
		}
		if c := len(sentenceEnd.FindAllString(plain+" ", -1)); c > 3 {
			warn(path+".text", "keep turns to one to three sentences")
		}
		if strings.ContainsAny(plain, "0123456789") {
			warn(path+".text", "write numbers as words, as they are said")
		}
		if strings.ContainsAny(plain, "()[]") {
			warn(path+".text", "avoid parentheses: they are not heard")
		}
		if l.Gap != nil && (*l.Gap < 0 || *l.Gap > MaxGapSeconds) {
			bad(path+".gap", "must be between 0 and 2 seconds")
		}
		if l.Speed != nil {
			if l.Speed.Name != "" {
				if _, ok := cast.Speeds[l.Speed.Name]; !ok {
					bad(path+".speed", "must be a number or a name in the voice block's speeds")
				}
			} else if l.Speed.Value < 0.5 || l.Speed.Value > 2 {
				bad(path+".speed", "must be between 0.5 and 2.0")
			}
		}
		if len(l.Items) > 8 {
			bad(path+".items", "must cite at most 8 items")
			continue
		}
		local := corpus{}
		known := true
		cited := map[string]bool{}
		for j, id := range l.Items {
			if cited[id] {
				continue
			}
			cited[id] = true
			it, ok := items[id]
			if !ok {
				bad(fmt.Sprintf("%s.items[%d]", path, j), "must be an item ID in this edition")
				known = false
				continue
			}
			local.item(it)
			if it.Kind == "opinion" && !framed[id] {
				framed[id] = true
				if !opinionWord.MatchString(plain) {
					bad(path+".text", fmt.Sprintf("first cites opinion item %s: say it is opinion (\"In an opinion piece, ... argues ...\")", id))
				}
			}
		}
		if !known {
			continue
		}
		for _, name := range names(plain) {
			if !global.has(name) && !local.has(name) {
				bad(path+".text", fmt.Sprintf("%q is not in the items this turn cites (cite the item it comes from, or leave it out)", name))
			}
		}
		for _, num := range Numbers(plain) {
			if !global.numbers[num] && !local.numbers[num] {
				bad(path+".text", fmt.Sprintf("the number %s is not in the items this turn cites", num))
			}
		}
	}
	if len(s.Lines) > 0 && !aiDisclosed.MatchString(Plain(s.Lines[0].Text)) {
		bad("lines[0].text", "must say the voices are AI-generated")
	}
	if words < MinWords || words > MaxWords {
		bad("lines", fmt.Sprintf("must total %d to %d words (about five minutes is 750)", MinWords, MaxWords))
	}
	return errs, warns
}

// corpus is the words and numbers a turn may use.
type corpus struct {
	words   map[string]bool
	numbers map[string]bool
}

func (c *corpus) add(texts ...string) {
	if c.words == nil {
		c.words, c.numbers = map[string]bool{}, map[string]bool{}
	}
	for _, t := range texts {
		for _, w := range wordPattern.FindAllString(t, -1) {
			c.words[normal(w)] = true
			if strings.Contains(w, "-") {
				for _, part := range strings.Split(w, "-") {
					c.words[normal(part)] = true
				}
			}
		}
		for _, n := range Numbers(t) {
			c.numbers[n] = true
		}
	}
}

func (c *corpus) item(it edition.Item) {
	c.add(it.Title, it.Summary, it.Source)
	for _, p := range []*string{it.Why, it.Byline, it.Stance} {
		if p != nil {
			c.add(*p)
		}
	}
	for _, s := range it.Sources {
		c.add(s.Outlet)
		if s.Byline != nil {
			c.add(*s.Byline)
		}
	}
}

func (c *corpus) has(name string) bool {
	if c.words == nil {
		c.words, c.numbers = map[string]bool{}, map[string]bool{}
	}
	w := normal(name)
	if commonCaps[w] || c.words[w] {
		return true
	}
	// Brazil / Brazilian, Microsoft / Microsoft's: a shared stem of five or more letters.
	if len(w) >= 5 {
		for k := range c.words {
			if len(k) >= 5 && (strings.HasPrefix(k, w) || strings.HasPrefix(w, k)) {
				return true
			}
		}
	}
	return false
}

func normal(w string) string {
	w = strings.ToLower(strings.Trim(w, ".-'’"))
	for _, suffix := range []string{"'s", "’s", "s'", "s’"} {
		w = strings.TrimSuffix(w, suffix)
	}
	return w
}

// names returns the capitalised words of text that do not start a sentence
// (or follow a colon or dash), which the grounding check must find a source for.
func names(text string) []string {
	var out []string
	start := true
	for i := 0; i < len(text); {
		loc := wordPattern.FindStringIndex(text[i:])
		if loc == nil {
			break
		}
		between := text[i : i+loc[0]]
		if strings.ContainsAny(between, ".?!:;—–\"“") || strings.Contains(between, " - ") {
			start = true
		}
		w := text[i+loc[0] : i+loc[1]]
		trimmed := strings.TrimRight(w, ".")
		if !start {
			// Each part of a hyphenated word stands alone: "AI-generated".
			for _, part := range strings.Split(trimmed, "-") {
				r, _ := utf8.DecodeRuneInString(part)
				if unicode.IsUpper(r) {
					out = append(out, part)
				}
			}
		}
		start = strings.HasSuffix(w, ".") && !isInitial(trimmed)
		i += loc[1]
	}
	return out
}

// isInitial reports a single capital letter, as in "P. D.".
func isInitial(w string) bool { return utf8.RuneCountInString(w) == 1 }

// Weekday is the edition date's weekday, for sign-offs.
func Weekday(date string) string {
	d, err := time.Parse("2006-01-02", date)
	if err != nil {
		return ""
	}
	return d.Weekday().String()
}

// Encode returns the script as stored.
func (s *Script) Encode() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return bytes.TrimSpace(b.Bytes())
}
