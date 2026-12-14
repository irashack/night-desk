// Ported from MuckScraper (https://github.com/grregis/MuckScraper),
// news_fetcher/quality_checks.py at 6c8ffaf. Copyright (c) 2026 grregis. MIT License;
// see THIRD_PARTY_NOTICES.md.

package sourcecheck

import (
	"errors"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Numeric claims
// ---------------------------------------------------------------------------

var scaleWords = map[string]float64{
	"hundred": 1e2, "thousand": 1e3, "k": 1e3,
	"million": 1e6, "m": 1e6, "mn": 1e6,
	"billion": 1e9, "b": 1e9, "bn": 1e9,
	"trillion": 1e12, "t": 1e12,
}

// Word scales may follow a space ("1.7 million"); single-letter suffixes must
// be attached ("1.7M"), or "3 T-shirts" and "5 m tall" would read as trillions.
var numberRE = regexp.MustCompile(`(?i)(\d[\d,]*(?:\.\d+)?)(?:[\s\p{Z}\x{000B}]+(hundred|thousand|million|billion|trillion|bn|mn)|([kmbt]))?\b`)

func extractNumericValues(text string) map[float64]struct{} {
	values := make(map[float64]struct{})
	if text == "" {
		return values
	}
	for _, match := range numberRE.FindAllStringSubmatch(text, -1) {
		raw := match[1]
		scale := match[2]
		if scale == "" {
			scale = match[3]
		}
		value, err := strconv.ParseFloat(strings.ReplaceAll(raw, ",", ""), 64)
		if err != nil && !errors.Is(err, strconv.ErrRange) {
			continue
		}
		if scale != "" {
			value *= scaleWords[strings.ToLower(scale)]
		}
		values[value] = struct{}{}
	}
	return values
}

// ExtractNumericValues returns the numeric values mentioned in text with
// scale suffixes and words resolved, sorted ascending. "1.7M", "1.7 million"
// and "1,700,000" all yield 1700000.
func ExtractNumericValues(text string) []float64 {
	values := extractNumericValues(text)
	ordered := make([]float64, 0, len(values))
	for value := range values {
		ordered = append(ordered, value)
	}
	sort.Float64s(ordered)
	return ordered
}

// twoSigFigs rounds to two significant figures, so a headline's "about 4,900"
// still matches a source's 4,873 instead of being reported as invented.
func twoSigFigs(value float64) float64 {
	if value == 0 {
		return 0
	}
	magnitude := math.Floor(math.Log10(math.Abs(value)))
	factor := math.Pow(10, magnitude-1)
	return math.RoundToEven(value/factor) * factor
}

// UnsupportedNumbers returns the values in text that appear in none of the
// source texts. Matching allows the generated value to be a two-significant-
// figure rounding of a source value. Years are skipped, judged by how they are
// written rather than by range: they are rarely the invented figure and often
// appear only in a dateline the sources do not repeat, but "2,000 layoffs" or
// "cut 2000 jobs" is a count and is checked.
func UnsupportedNumbers(text string, sources []string) []string {
	claimed := claimedNumericValues(text)
	if len(claimed) == 0 {
		return nil
	}

	supported := make(map[float64]struct{})
	for _, source := range sources {
		for value := range extractNumericValues(source) {
			supported[value] = struct{}{}
		}
	}
	supportedRounded := make(map[float64]struct{}, len(supported))
	for value := range supported {
		supportedRounded[twoSigFigs(value)] = struct{}{}
	}

	claimedValues := make([]float64, 0, len(claimed))
	for value := range claimed {
		claimedValues = append(claimedValues, value)
	}
	sort.Float64s(claimedValues)

	var unsupported []string
	for _, value := range claimedValues {
		if _, ok := supported[value]; ok {
			continue
		}
		if _, ok := supportedRounded[twoSigFigs(value)]; ok {
			continue
		}
		unsupported = append(unsupported, formatNumericValue(value))
	}
	return unsupported
}

// claimedNumericValues is extractNumericValues without the values every
// mention of which reads as a year.
func claimedNumericValues(text string) map[float64]struct{} {
	values := make(map[float64]struct{})
	for _, m := range numberRE.FindAllStringSubmatchIndex(text, -1) {
		one := extractNumericValues(text[m[0]:m[1]])
		if m[4] < 0 && m[6] < 0 && looksLikeYear(text, m[2], m[3]) {
			continue
		}
		for value := range one {
			values[value] = struct{}{}
		}
	}
	return values
}

var (
	yearDigitsRE = regexp.MustCompile(`^(?:19\d\d|20\d\d|2100)$`)
	// The word before a mention, and a day of the month ("Dec. 5, 2024").
	wordBeforeRE  = regexp.MustCompile(`(?:^|[^\p{L}])([\p{L}]+\.?)[\s\p{Z}]+$`)
	dayBeforeRE   = regexp.MustCompile(`\b\d{1,2},[\s\p{Z}]+$`)
	rangeBeforeRE = regexp.MustCompile(`(?:19|20)\d\d[-\x{2013}/]$`)
	rangeAfterRE  = regexp.MustCompile(`^[-\x{2013}/]\d{2,4}\b`)
	wordAfterRE   = regexp.MustCompile(`^[\s\p{Z}]+(\p{Ll}[\p{L}-]*)`)
)

// yearCues are words that put a following number in time: "in 2024",
// "since 1998", "March 2025", "early 2026".
var yearCues = map[string]struct{}{
	"in": {}, "since": {}, "by": {}, "until": {}, "till": {}, "from": {}, "through": {}, "before": {}, "after": {},
	"during": {}, "circa": {}, "c.": {}, "ca.": {}, "early": {}, "late": {}, "mid": {}, "year": {}, "spring": {},
	"summer": {}, "autumn": {}, "fall": {}, "winter": {}, "fiscal": {}, "fy": {},
	"january": {}, "february": {}, "march": {}, "april": {}, "may": {}, "june": {}, "july": {}, "august": {},
	"september": {}, "october": {}, "november": {}, "december": {}, "jan.": {}, "feb.": {}, "mar.": {}, "apr.": {},
	"jun.": {}, "jul.": {}, "aug.": {}, "sep.": {}, "sept.": {}, "oct.": {}, "nov.": {}, "dec.": {},
}

// yearNouns may follow a year used as a modifier: "the 2024 election".
var yearNouns = map[string]struct{}{
	"election": {}, "elections": {}, "season": {}, "budget": {}, "census": {}, "campaign": {}, "midterms": {},
	"primary": {}, "primaries": {}, "race": {}, "cycle": {}, "draft": {}, "vintage": {}, "edition": {},
	"model": {}, "film": {}, "law": {}, "act": {}, "report": {}, "survey": {}, "study": {}, "crisis": {},
	"games": {}, "olympics": {}, "championship": {}, "tournament": {}, "deadline": {}, "target": {},
}

// looksLikeYear reports whether the bare number at text[start:end] is written
// as a year. News style writes counts of a thousand or more with a separator
// ("2,000"), so only bare four-digit numbers qualify; a time word before
// one, or a range, makes it a year, and a following lowercase word other than
// a dated noun makes it a count ("2000 layoffs").
func looksLikeYear(text string, start, end int) bool {
	before, after := text[:start], text[end:]
	if !yearDigitsRE.MatchString(text[start:end]) {
		// The second half of "2023-24".
		return end-start == 2 && rangeBeforeRE.MatchString(before)
	}
	if m := wordBeforeRE.FindStringSubmatch(before); m != nil {
		if _, ok := yearCues[strings.ToLower(m[1])]; ok {
			return true
		}
	}
	if dayBeforeRE.MatchString(before) || rangeBeforeRE.MatchString(before) || rangeAfterRE.MatchString(after) {
		return true
	}
	if m := wordAfterRE.FindStringSubmatch(after); m != nil {
		_, ok := yearNouns[m[1]]
		return ok
	}
	return true
}

func formatNumericValue(value float64) string {
	return strconv.FormatFloat(value, 'f', -1, 64)
}

// ---------------------------------------------------------------------------
// Entity claims
// ---------------------------------------------------------------------------

var entityStopwords = map[string]struct{}{
	"The": {}, "A": {}, "An": {}, "This": {}, "That": {}, "These": {}, "Those": {}, "It": {}, "He": {}, "She": {},
	"They": {}, "We": {}, "I": {}, "But": {}, "And": {}, "Or": {}, "If": {}, "When": {}, "While": {}, "After": {},
	"Before": {}, "However": {}, "Meanwhile": {}, "Now": {}, "Then": {}, "There": {}, "Here": {}, "What": {},
	"Why": {}, "How": {}, "Who": {}, "Which": {}, "In": {}, "On": {}, "At": {}, "To": {}, "For": {}, "With": {},
	"From": {}, "By": {}, "As": {}, "Of": {}, "Monday": {}, "Tuesday": {}, "Wednesday": {}, "Thursday": {},
	"Friday": {}, "Saturday": {}, "Sunday": {}, "January": {}, "February": {}, "March": {}, "April": {},
	"May": {}, "June": {}, "July": {}, "August": {}, "September": {}, "October": {}, "November": {},
	"December": {}, "You": {}, "Your": {}, "Our": {}, "His": {}, "Her": {}, "Its": {}, "Their": {},
}

var entityRE = regexp.MustCompile(`\b([A-Z][a-z]{2,})\b`)

// UnsupportedEntities returns capitalized words in text that are present in
// none of the source texts. It is a candidate list for review, not a verdict:
// a summary may legitimately paraphrase a country as "Britain" where every
// source wrote "UK".
func UnsupportedEntities(text string, sources []string) []string {
	if text == "" {
		return nil
	}
	parts := make([]string, 0, len(sources))
	for _, source := range sources {
		parts = append(parts, fold(source))
	}
	haystack := strings.Join(parts, " ")
	if strings.TrimSpace(haystack) == "" {
		return nil
	}

	var found []string
	for _, token := range entityRE.FindAllString(text, -1) {
		if _, stop := entityStopwords[token]; stop {
			continue
		}
		if containsString(found, token) {
			continue
		}
		if !strings.Contains(haystack, fold(token)) {
			found = append(found, token)
		}
	}
	return found
}

// ---------------------------------------------------------------------------
// Titles the sources do not give
// ---------------------------------------------------------------------------

const officePattern = `vice[ -]president|president|prime minister|senator|sen\.|governor|gov\.|secretary of state|secretary|attorney general|speaker|mayor|chancellor|representative|rep\.|ambassador|director|chairman|chair|ceo`

var formerTitleRE = regexp.MustCompile(`\b(?i:former)[\s\p{Z}\x{000B}]+(?:(?:U\.?S\.?|US|American)[\s\p{Z}\x{000B}]+)?((?i:` + officePattern + `))[\s\p{Z}\x{000B}]+((?:(?:[A-Z]\.|[A-Z][\p{L}\p{N}_'\x{2019}-]+)[\s\p{Z}\x{000B}]+){0,2}[A-Z][\p{L}\p{N}_'\x{2019}-]+)`)

var possessiveRE = regexp.MustCompile(`['\x{2019}]s?$`)

var officeForms = map[string]string{
	"gov": "gov|governor", "governor": "gov|governor",
	"sen": "sen|senator", "senator": "sen|senator",
	"rep": "rep|representative", "representative": "rep|representative",
}

// UnsupportedFormerTitles returns "former <office> <Name>" phrases in text that
// no source supports. A source supports one when it pairs "former" with the
// same office and the person's surname within a short span, in either order.
func UnsupportedFormerTitles(text string, sources []string) []string {
	if text == "" {
		return nil
	}
	parts := make([]string, 0, len(sources))
	for _, source := range sources {
		parts = append(parts, fold(source))
	}
	haystack := strings.Join(parts, " ")

	var found []string
	for _, match := range formerTitleRE.FindAllStringSubmatch(text, -1) {
		office := strings.TrimRight(fold(match[1]), ".")
		fields := strings.Fields(match[2])
		if len(fields) == 0 {
			continue
		}
		surname := possessiveRE.ReplaceAllString(fold(fields[len(fields)-1]), "")
		if surname == "" {
			continue
		}
		first, _ := utf8.DecodeRuneInString(surname)
		if !unicode.IsLetter(first) {
			continue
		}
		if !formerTitleSupported(office, surname, haystack) {
			phrase := strings.Join(strings.Fields(match[0]), " ")
			if !containsString(found, phrase) {
				found = append(found, phrase)
			}
		}
	}
	return found
}

func formerTitleSupported(office, surname, haystack string) bool {
	forms, ok := officeForms[office]
	if !ok {
		forms = strings.ReplaceAll(regexp.QuoteMeta(office), " ", "[ -]")
	}
	officeRE := `(?:` + forms + `)\.?`
	word := `[^\s\p{Z}\x{000B}]+`
	space := `[\s\p{Z}\x{000B}]+`
	surnameRE := regexp.QuoteMeta(surname)
	near := `\bformer` + space + `(?:` + word + space + `){0,2}` + officeRE + `\b.{0,40}?\b` + surnameRE + `\b` +
		`|\b` + surnameRE + `\b.{0,40}?\bformer` + space + `(?:` + word + space + `){0,2}` + officeRE + `\b`
	return regexp.MustCompile(near).MatchString(haystack)
}

// ---------------------------------------------------------------------------
// Quotations
// ---------------------------------------------------------------------------

// quoteRE finds double-quoted passages: typographic, low-high and guillemet
// pairs, and straight quotes. Single quotes are left alone: they are too
// often apostrophes.
var quoteRE = regexp.MustCompile(`“([^“”]+)”|„([^“”„]+)[“”]|«[\s\p{Z}]*([^«»]+?)[\s\p{Z}]*»|"([^"]+)"`)

// quoteGapRE splits a quotation at an ellipsis or a bracketed insertion, the
// marks of an edited quote; each remaining part must be in a source.
var quoteGapRE = regexp.MustCompile(`\.\.\.|…|\[[^\]]*\]`)

// minQuoteWords skips short quoted terms ("so-called", a title, a scare
// quote), which a summary may put in quotation marks without quoting anyone.
const minQuoteWords = 3

// UnsupportedQuotes returns quotations in text whose words appear in none of
// the source texts. Comparison ignores case, accents, punctuation and spacing,
// so a quote with typographic marks or a changed comma still matches.
func UnsupportedQuotes(text string, sources []string) []string {
	if text == "" {
		return nil
	}
	haystacks := make([]string, 0, len(sources))
	for _, source := range sources {
		if words := quoteWords(source); words != "" {
			haystacks = append(haystacks, " "+words+" ")
		}
	}
	if len(haystacks) == 0 {
		return nil
	}
	var found []string
	for _, match := range quoteRE.FindAllStringSubmatch(text, -1) {
		quote := strings.TrimSpace(match[1] + match[2] + match[3] + match[4])
		parts, total := []string{}, 0
		for _, part := range quoteGapRE.Split(quote, -1) {
			if words := quoteWords(part); words != "" {
				parts = append(parts, words)
				total += strings.Count(words, " ") + 1
			}
		}
		if total < minQuoteWords {
			continue
		}
		supported := false
		for _, haystack := range haystacks {
			supported = true
			for _, part := range parts {
				if !strings.Contains(haystack, " "+part+" ") {
					supported = false
					break
				}
			}
			if supported {
				break
			}
		}
		if !supported && !containsString(found, quote) {
			found = append(found, quote)
		}
	}
	return found
}

// quoteWords folds text to its words separated by single spaces. Apostrophes
// inside a word are dropped, so "don’t" and "don't" both read "dont".
func quoteWords(text string) string {
	var b strings.Builder
	space := false
	for _, r := range fold(text) {
		switch {
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		case r == '\'' || r == '’':
		default:
			space = true
		}
	}
	return b.String()
}
