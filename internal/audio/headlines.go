package audio

import (
	"strings"
	"time"

	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
)

// MaxHeadlines bounds the headlines briefing: about two minutes.
const MaxHeadlines = 10

// Headlines builds the deterministic briefing: the anchor reads the date, the
// lead with its summary, then one headline per story, and signs off. No model
// writes it, so it says only what the edition says. Opinion items are left out.
func Headlines(ed *edition.Edition, p config.Paper, date string) *Script {
	d, _ := time.Parse("2006-01-02", date)
	intro := "Good morning. It's " + d.Format("Monday, January 2") + ". This is " + p.Masthead +
		", the headlines in brief, read by AI voices from today's paper."
	s := &Script{Lines: []Line{{Who: "anchor", Items: []string{}, Text: intro}}}
	var lead *edition.Item
	var rest []edition.Item
	for _, sec := range ed.Sections {
		for _, it := range sec.Items {
			if it.Kind == "opinion" {
				continue
			}
			if it.ID == ed.Lead && lead == nil {
				it := it
				lead = &it
				continue
			}
			rest = append(rest, it)
		}
	}
	gap := 0.8
	if lead != nil {
		s.Lines = append(s.Lines, Line{Who: "anchor", Items: []string{lead.ID}, Gap: &gap, Text: sentence(lead.Title) + " " + firstSentence(lead.Summary)})
	}
	for i, it := range rest {
		if len(s.Lines) > MaxHeadlines {
			break
		}
		text := sentence(it.Title)
		if i == 0 && lead != nil {
			text = "Also today: " + text
		}
		g := 0.6
		s.Lines = append(s.Lines, Line{Who: "anchor", Items: []string{it.ID}, Gap: &g, Text: text})
	}
	closing := "That's the paper for " + d.Format("Monday") + ". The full stories are in today's edition."
	if p.Voice != nil && p.Voice.SignOff != "" {
		closing = strings.ReplaceAll(p.Voice.SignOff, "{weekday}", d.Format("Monday"))
	}
	end := 0.8
	s.Lines = append(s.Lines, Line{Who: "anchor", Items: []string{}, Gap: &end, Text: closing})
	return s
}

func sentence(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	switch s[len(s)-1] {
	case '.', '?', '!':
		return s
	}
	return s + "."
}

// firstSentence is a summary's first sentence (or the whole summary when it
// has one sentence).
func firstSentence(s string) string {
	s = strings.TrimSpace(s)
	if loc := sentenceEnd.FindStringIndex(s); loc != nil && loc[1] < len(s) {
		return strings.TrimSpace(s[:loc[1]])
	}
	return sentence(s)
}
