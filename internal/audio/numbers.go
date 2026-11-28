package audio

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	units = map[string]int{"zero": 0, "one": 1, "two": 2, "three": 3, "four": 4, "five": 5, "six": 6, "seven": 7, "eight": 8, "nine": 9,
		"ten": 10, "eleven": 11, "twelve": 12, "thirteen": 13, "fourteen": 14, "fifteen": 15, "sixteen": 16, "seventeen": 17, "eighteen": 18, "nineteen": 19}
	tens     = map[string]int{"twenty": 20, "thirty": 30, "forty": 40, "fifty": 50, "sixty": 60, "seventy": 70, "eighty": 80, "ninety": 90}
	scales   = map[string]int64{"thousand": 1e3, "million": 1e6, "billion": 1e9, "trillion": 1e12}
	ordinals = map[string]string{"first": "one", "second": "two", "third": "three", "fourth": "four", "fifth": "five", "sixth": "six", "seventh": "seven",
		"eighth": "eight", "ninth": "nine", "tenth": "ten", "eleventh": "eleven", "twelfth": "twelve", "thirteenth": "thirteen", "fourteenth": "fourteen",
		"fifteenth": "fifteen", "sixteenth": "sixteen", "seventeenth": "seventeen", "eighteenth": "eighteen", "nineteenth": "nineteen",
		"twentieth": "twenty", "thirtieth": "thirty", "fortieth": "forty", "fiftieth": "fifty", "sixtieth": "sixty", "seventieth": "seventy",
		"eightieth": "eighty", "ninetieth": "ninety", "hundredth": "hundred", "thousandth": "thousand", "millionth": "million", "billionth": "billion"}
	digitRun = regexp.MustCompile(`\d[\d,]*(?:\.\d+)?`)
	wordRun  = regexp.MustCompile(`[A-Za-z]+(?:[-'’][A-Za-z]+)*`)
)

// numberWord reports a word's role in a spoken number.
func numberWord(w string) bool {
	if o, ok := ordinals[w]; ok {
		w = o
	}
	_, u := units[w]
	_, t := tens[w]
	_, s := scales[w]
	return u || t || s || w == "hundred"
}

// Numbers returns the numbers written in text, as digits ("2026", "4.5"),
// whether they appear as digits or as words ("twenty twenty-six",
// "four point five", "twenty-eighth"). A number word hyphenated to an
// ordinary word ("two-factor") is not a number.
func Numbers(text string) []string {
	var out []string
	for _, m := range digitRun.FindAllString(text, -1) {
		out = append(out, strings.TrimRight(strings.ReplaceAll(m, ",", ""), "."))
	}
	words := []string{}
	flush := func() {
		if len(words) > 0 {
			out = append(out, spoken(words)...)
			words = words[:0]
		}
	}
	for _, tok := range wordRun.FindAllStringIndex(text, -1) {
		w := strings.ToLower(text[tok[0]:tok[1]])
		parts := strings.Split(w, "-")
		all := true
		for _, p := range parts {
			if !numberWord(p) && p != "point" && p != "and" && p != "a" {
				all = false
			}
		}
		if !all || (len(parts) == 1 && (w == "and" || w == "a" || w == "point") && len(words) == 0) {
			flush()
			continue
		}
		// A run of number words is broken by punctuation between them.
		if len(words) > 0 && tok[0] > 0 && strings.ContainsAny(text[prevEnd(text, tok[0]):tok[0]], ".,;:!?") {
			flush()
		}
		words = append(words, parts...)
	}
	flush()
	return out
}

func prevEnd(text string, at int) int {
	i := at
	for i > 0 && (text[i-1] == ' ' || strings.ContainsRune(".,;:!?", rune(text[i-1]))) {
		i--
	}
	return i
}

// spoken converts a run of number words into the numbers it says.
func spoken(words []string) []string {
	for len(words) > 0 && (words[len(words)-1] == "and" || words[len(words)-1] == "a" || words[len(words)-1] == "point") {
		words = words[:len(words)-1]
	}
	for len(words) > 0 && (words[0] == "and" || words[0] == "a") {
		words = words[1:]
	}
	if len(words) == 0 {
		return nil
	}
	for i, w := range words {
		if o, ok := ordinals[w]; ok {
			words[i] = o
		}
	}
	// "four point five": the integer part, then single digits.
	for i, w := range words {
		if w == "point" {
			whole := spoken(words[:i])
			frac := ""
			for _, d := range words[i+1:] {
				if v, ok := units[d]; ok && v < 10 {
					frac += strconv.Itoa(v)
				} else {
					break
				}
			}
			if len(whole) == 1 && frac != "" {
				return []string{whole[0] + "." + frac}
			}
			return append(whole, spoken(words[i+1:])...)
		}
	}
	// Years said in pairs: "twenty twenty-six", "nineteen ninety".
	if pairs := yearPairs(words); pairs != "" {
		return []string{pairs}
	}
	var out []string
	var total, group int64
	started := false
	emit := func() {
		if started {
			out = append(out, strconv.FormatInt(total+group, 10))
		}
		total, group, started = 0, 0, false
	}
	for _, w := range words {
		switch {
		case w == "and" || w == "a":
			continue
		case w == "hundred":
			if group == 0 {
				group = 1
			}
			group *= 100
		case scales[w] > 0:
			if group == 0 {
				group = 1
			}
			total += group * scales[w]
			group = 0
		default:
			r := group % 100
			if v, ok := units[w]; ok {
				// "two three" is two numbers; "twenty six" is one.
				if started && r != 0 && !(r >= 20 && r%10 == 0 && v > 0 && v < 10) {
					emit()
				}
				group += int64(v)
			} else if v, ok := tens[w]; ok {
				if started && r != 0 {
					emit()
				}
				group += int64(v)
			}
		}
		started = true
	}
	emit()
	return out
}

func yearPairs(words []string) string {
	value := func(ws []string) (int, bool) {
		switch len(ws) {
		case 1:
			if v, ok := units[ws[0]]; ok && v >= 10 {
				return v, true
			}
			if v, ok := tens[ws[0]]; ok {
				return v, true
			}
		case 2:
			t, ok1 := tens[ws[0]]
			u, ok2 := units[ws[1]]
			if ok1 && ok2 && u > 0 && u < 10 {
				return t + u, true
			}
		}
		return 0, false
	}
	for split := 1; split < len(words); split++ {
		hi, ok := value(words[:split])
		if !ok || hi < 10 {
			continue
		}
		rest := words[split:]
		if lo, ok := value(rest); ok {
			return strconv.Itoa(hi*100 + lo)
		}
	}
	return ""
}
