package config

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

func TestGNewsQuerySyntax(t *testing.T) {
	for _, q := range []string{
		"AND chess", "OR chess", "chess OR", "chess AND AND go", "NOT", "chess NOT",
		"chess NOT OR go", "chess AND (OR go)", "(chess AND) go", "((NOT))", "(a)(b)",
		`"a"b`, `foo"bar"`, "(foo)bar", "foo(bar)", `"a""b"`, `"a"(b)`, `(a)"b"`,
		`NOT"chess"`, "chess AND (go OR)", "chess (NOT go", "chess AND ( go )",
	} {
		if validGNewsQuery(q) {
			t.Errorf("accepted invalid query %q", q)
		}
	}
	for _, q := range []string{
		"chess", "chess go", "chess AND NOT go", "chess NOT go", "NOT chess", "chess and or",
		`"AND" OR "NOT"`, `("St. Louis" OR "New York") AND trains`, `"किताब"`,
		`(AI AND ("data center" OR "data centers")) AND NOT crypto AND NOT "social media"`,
		`((a) OR b) (c OR ("d!" AND e))`, strings.Repeat("é", 200),
	} {
		if !validGNewsQuery(q) {
			t.Errorf("rejected valid query %q", q)
		}
	}
}

func TestGNewsConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	file := filepath.Join(dir, "gnews-key")
	const key = "invented-gnews-value"
	load := func(server, searches string) (*Config, error) {
		cfg := strings.Replace(valid, "  listen:", server+"  listen:", 1)
		write(t, path, strings.Replace(cfg, "  masthead:", "  gnews_api: ["+searches+"]\n  masthead:", 1))
		return Load(path)
	}
	const server = "  gnews_api: {key_file: gnews-key}\n"
	const searches = `{query: '("New York" OR "St. Louis") AND trains', section: economy}, {query: café}`
	c, err := load("", searches)
	if err != nil || c.Server.GNewsAPI.Key() != "" {
		t.Fatal("missing key should disable", err)
	}
	if _, err := load(server, searches); err == nil || !strings.Contains(err.Error(), "server.gnews_api.key_file") {
		t.Fatal("missing file", err)
	}
	write(t, file, "\n")
	c, err = load(server, searches)
	if err != nil || c.Server.GNewsAPI.Key() != "" {
		t.Fatal("blank key should disable", err)
	}
	write(t, file, key+"\nsecond line")
	if _, err := load(server, searches); err == nil || strings.Contains(err.Error(), key) {
		t.Fatal("invalid credential accepted or exposed")
	}
	write(t, file, key+"\n")
	c, err = load(server, searches)
	if err != nil || c.Server.GNewsAPI.Key() != key {
		t.Fatal("relative path", err)
	}
	b, err := json.Marshal(c)
	if err != nil || strings.Contains(string(b)+fmt.Sprintf("%+v %#v", c, c), key) {
		t.Fatal("key exposed in config")
	}
	p := c.Papers[0]
	if len(p.ActiveGNews()) != 2 {
		t.Fatal("missing enabled searches")
	}
	ed := p.Editorial()
	ed.Sections = []Section{{Key: "other"}}
	if got := p.WithEditorial(ed).ActiveGNews(); len(got) != 1 || got[0].Query != "café" {
		t.Fatal("removed section", got)
	}
	ed.Sections[0].Sources = []Source{}
	if len(p.WithEditorial(ed).ActiveGNews()) != 0 {
		t.Fatal("no inheriting section")
	}
	if _, err := load("  gnews_api: {key: "+key+"}\n", searches); err == nil || strings.Contains(err.Error(), key) {
		t.Fatal("inline key accepted or exposed")
	}
	for _, bad := range []string{
		`{query: ''}`, `{query: 'a!'}`, `{query: '"unclosed'}`, `{query: '()'}`, `{query: 'a)('}`,
		`{query: 'two  spaces'}`, `{query: '("a")!'}`, `{query: '" "'}`, `{query: '( )'}`,
		"{query: " + strings.Repeat("é", 201) + "}", "{query: sports, section: missing}",
		"{query: trains}, {query: trains}", "{query: train, lang: en}",
	} {
		if _, err := load(server, bad); err == nil || !strings.Contains(err.Error(), "papers[0].gnews_api[") {
			t.Errorf("accepted %q or missing path: %v", bad, err)
		}
	}
}
