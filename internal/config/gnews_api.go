package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// GNewsAPI holds the installation's credential. Unlike Gather, this stays
// on the server. Neither the credential nor the searches are editorial fields.
type GNewsAPI struct {
	KeyFile string `json:"key_file,omitempty"`
	key     string
}

func (g GNewsAPI) String() string   { return "GNews API (key redacted)" }
func (g GNewsAPI) GoString() string { return g.String() }

func (g *GNewsAPI) Key() string {
	if g == nil {
		return ""
	}
	return g.key
}

func (g *GNewsAPI) load(base string) error {
	if g == nil || g.KeyFile == "" {
		return nil
	}
	if !filepath.IsAbs(g.KeyFile) {
		g.KeyFile = filepath.Join(base, g.KeyFile)
	}
	const limit = 4096
	bad := errors.New("server.gnews_api.key_file: expected a readable file containing a single API key")
	f, err := os.Open(g.KeyFile)
	if err != nil {
		return bad
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit {
		return bad
	}
	key := strings.TrimSpace(string(b))
	for _, r := range key {
		if r < '!' || r > '~' {
			return bad
		}
	}
	g.key = key
	return nil
}

type GNewsSearch struct {
	Query   string `json:"query"`
	Section string `json:"section,omitempty"`
}

// ActiveGNews excludes searches whose target an editorial revision removed.
// A paper-wide search needs at least one section inheriting paper sources.
func (p Paper) ActiveGNews() []GNewsSearch {
	var out []GNewsSearch
	for _, q := range p.GNewsAPI {
		if slices.ContainsFunc(p.Sections, func(s Section) bool {
			if q.Section == "" {
				return s.Sources == nil
			}
			return s.Key == q.Section
		}) {
			out = append(out, q)
		}
	}
	return out
}

func (p Paper) checkGNews(add func(string, string), path string) {
	if len(p.GNewsAPI) > MaxSources {
		add(path, fmt.Sprintf("must contain at most %d searches", MaxSources))
	}
	seen := map[GNewsSearch]bool{}
	for i, q := range p.GNewsAPI {
		field := fmt.Sprintf("%s[%d]", path, i)
		if seen[q] {
			add(field, "duplicate search for this section")
		}
		seen[q] = true
		if q.Section != "" && !slices.ContainsFunc(p.Sections, func(s Section) bool { return s.Key == q.Section }) {
			add(field+".section", "must name a declared section")
		}
		if !validGNewsQuery(q.Query) {
			add(field+".query", "use 1–200 characters, single spaces, balanced parentheses and double quotes around punctuation")
		}
	}
}

// Check the provider's lexical rules without rewriting the query or trying
// to evaluate its Boolean operators.
func validGNewsQuery(q string) bool {
	if q == "" || utf8.RuneCountInString(q) > 200 || strings.TrimSpace(q) != q {
		return false
	}
	depth := 0
	quoted := false
	var prev rune
	for _, r := range q {
		if unicode.IsControl(r) || (r == ' ' && prev == ' ') {
			return false
		}
		switch {
		case r == '"':
			if quoted && (prev == '"' || prev == ' ') {
				return false
			}
			quoted = !quoted
		case quoted:
			if prev == '"' && r == ' ' {
				return false
			}
		case r == '(':
			depth++
		case r == ')':
			depth--
			if depth < 0 || prev == '(' || prev == ' ' {
				return false
			}
		case r == ' ':
			if prev == '(' {
				return false
			}
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			return false
		}
		prev = r
	}
	return depth == 0 && !quoted
}
