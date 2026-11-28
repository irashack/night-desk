package reader

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/audio"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/store"
)

func (f *fixture) withAudio(t *testing.T) string {
	t.Helper()
	f.cfg.Server.Audio = &config.Audio{Provider: "openai-compatible", BaseURL: "http://tts/v1", Model: "kokoro"}
	f.cfg.Papers[0].Audio = true
	f.s.Audio = audio.NewSigner([]byte(strings.Repeat("k", 32)))
	f.s.AudioDir = t.TempDir()
	f.publish(t, f.a, "2026-10-27", sampleEdition(), nil)
	file := "0123456789abcdef"
	data := make([]byte, 10000)
	copy(data, "fLaC")
	path := audio.Path(f.s.AudioDir, "a", "2026-10-27", file)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.AudioRendered(context.Background(), store.Audio{Paper: "a", Date: "2026-10-27", Kind: audio.KindUpdate, Source: file, File: file, Bytes: 10000, Duration: 272 * time.Second, Chapters: json.RawMessage(`[{"title":"Headlines","start_seconds":0},{"title":"Story","start_seconds":31.5,"item":"story-a"}]`)}); err != nil {
		t.Fatal(err)
	}
	return file
}

var audioSrc = regexp.MustCompile(`<audio controls preload="none" src="([^"]+)"`)

func TestAudioPlayerAndSignedFile(t *testing.T) {
	f := setup(t)
	f.withAudio(t)
	r := f.signIn(t, "")
	r.Body.Close()
	html := body(t, f.get(t, "/"))
	m := audioSrc.FindStringSubmatch(html)
	if m == nil || !strings.Contains(html, `data-at="31.5"`) || !strings.Contains(html, "5 minutes") || !strings.Contains(html, "audio.js") {
		t.Fatal("player missing:", html)
	}
	src := strings.ReplaceAll(m[1], "&amp;", "&")
	// The file plays with no cookie at all, as iOS's media loader asks for it.
	bare := &http.Client{Transport: f.client.Transport}
	req, _ := http.NewRequest("GET", f.http.URL+src, nil)
	req.Header.Set("Range", "bytes=0-3")
	res, err := bare.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if b := body(t, res); res.StatusCode != 206 || b != "fLaC" || res.Header.Get("Content-Type") != "audio/flac" || res.Header.Get("Accept-Ranges") != "bytes" {
		t.Fatal("signed file:", res.StatusCode, res.Header, b)
	}
	u, _ := url.Parse(src)
	for name, mutate := range map[string]func(q url.Values){
		"tampered": func(q url.Values) { q.Set("sig", "AAAA"+q.Get("sig")[4:]) },
		"expired":  func(q url.Values) { q.Set("exp", "1") },
		"unsigned": func(q url.Values) { q.Del("sig") },
	} {
		q := u.Query()
		mutate(q)
		res, err := bare.Get(f.http.URL + u.Path + "?" + q.Encode())
		if err != nil {
			t.Fatal(err)
		}
		if body(t, res); res.StatusCode != 403 {
			t.Fatal(name, res.StatusCode)
		}
	}
	// A signature for paper a does not open another path.
	other := strings.Replace(src, "/audio/a/", "/audio/b/", 1)
	if res, _ := bare.Get(f.http.URL + other); res.StatusCode != 403 {
		t.Fatal("cross-paper", res.StatusCode)
	}
	// The player refreshes its URL through the reader's session.
	res = f.get(t, "/listen/2026-10-27")
	var v struct {
		URL     string    `json:"url"`
		Expires time.Time `json:"expires_at"`
		Seconds int       `json:"duration_seconds"`
	}
	if err := json.NewDecoder(res.Body).Decode(&v); err != nil || res.StatusCode != 200 || !strings.HasPrefix(v.URL, "/audio/a/2026-10-27/") || v.Seconds != 272 {
		t.Fatal(res.StatusCode, v, err)
	}
	res.Body.Close()
	if res, _ := bare.Get(f.http.URL + "/listen/2026-10-27"); res.StatusCode == 200 {
		t.Fatal("listen without a session")
	}
	// Turned off, the player and the file both go.
	f.cfg.Papers[0].Audio = false
	if html := body(t, f.get(t, "/")); strings.Contains(html, `class="listen"`) {
		t.Fatal("player shown with audio off")
	}
	if res, _ := bare.Get(f.http.URL + src); res.StatusCode != 404 {
		t.Fatal("file served with audio off", res.StatusCode)
	}
}

func TestReaderAPIAudio(t *testing.T) {
	f := setup(t)
	f.withAudio(t)
	r := f.signIn(t, "")
	r.Body.Close()
	do := func(method, path string, form url.Values) (*http.Response, string) {
		t.Helper()
		var r *http.Response
		var err error
		if method == "POST" {
			r, err = f.client.PostForm(f.http.URL+path, form)
		} else {
			r, err = f.client.Get(f.http.URL + path)
		}
		if err != nil {
			t.Fatal(err)
		}
		return r, body(t, r)
	}
	p := newPKCE()
	tok, res := exchange(t, f.http.URL, f.client, grantCode(t, do, p), p.verifier)
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.StatusCode)
	}
	api := apiClient{t: t, base: f.http.URL, token: tok.AccessToken, http: &http.Client{Transport: f.client.Transport}}
	var ed struct {
		Audio *struct {
			URL      string          `json:"url"`
			Seconds  int             `json:"duration_seconds"`
			Kind     string          `json:"kind"`
			Chapters []audio.Chapter `json:"chapters"`
		} `json:"audio"`
	}
	api.json("GET", "/api/reader/v1/papers/a/editions/2026-10-27", "", 200, &ed)
	if ed.Audio == nil || !strings.HasPrefix(ed.Audio.URL, "/audio/a/2026-10-27/") || ed.Audio.Seconds != 272 || ed.Audio.Kind != "update" || len(ed.Audio.Chapters) != 2 {
		t.Fatalf("%+v", ed.Audio)
	}
	// AVPlayer fetches it with neither the bearer token nor a cookie.
	res, err := (&http.Client{Transport: f.client.Transport}).Get(f.http.URL + ed.Audio.URL)
	if err != nil || res.StatusCode != 200 {
		t.Fatal(res.StatusCode, err)
	}
	res.Body.Close()
}
