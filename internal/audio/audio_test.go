package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/edition"
	"github.com/irashack/night-desk/internal/keys"
	"github.com/irashack/night-desk/internal/store"
	"github.com/irashack/night-desk/internal/testhttp"
)

func ptr[T any](v T) *T { return &v }

func testEdition() *edition.Edition {
	return &edition.Edition{Schema: 2, Lead: "pcloud-attack", Sections: []edition.Section{
		{Key: "security", Items: []edition.Item{
			{ID: "pcloud-attack", Kind: "news", Title: "pCloud confirms an attack on its password manager", Summary: "pCloud says the attack on pCloud Pass was contained and a small number of email addresses were exposed. Customers got new-device alerts from Luxembourg.", Source: "BleepingComputer", URL: "https://example.test/a"},
			{ID: "cacti-rce", Kind: "news", Title: "Unpatched Cacti flaw has a public exploit", Summary: "The flaw needs only four requests and affects Cacti 1.2.30.", Source: "Horizon3", URL: "https://example.test/b"},
		}},
		{Key: "opinion", Items: []edition.Item{
			{ID: "passkeys-column", Kind: "opinion", Title: "Passwords should retire", Summary: "Karen Smith argues passkeys are ready.", Source: "Wired", URL: "https://example.test/c", About: ptr("pcloud-attack"), Stance: ptr("Passkeys now")},
		}},
	}}
}

func testPaper() config.Paper {
	return config.Paper{ID: "daily", Masthead: "The Isabel Intelligencer", Place: "Lavon", Timezone: "America/Chicago",
		Sections: []config.Section{{Key: "security", Title: "Security"}, {Key: "opinion", Title: "Opinion"}},
		Voice: &config.Voice{Anchor: config.Speaker{Name: "Isabel", Voice: "af_heart", Speed: 1.05},
			Correspondents: []config.Speaker{{Role: "security", Name: "Michael", Voice: "am_michael"}},
			Pronounce:      map[string]string{"Karen": "kˈɛɹən"}, Speeds: map[string]float64{"slow": 0.92}}}
}

func goodScript() *Script {
	return &Script{Lines: []Line{
		{Who: "anchor", Items: []string{}, Text: "Good morning, it's Saturday, November twenty-eighth. I'm Isabel, and this is The Isabel Intelligencer. The voices you'll hear are AI-generated."},
		{Who: "anchor", Items: []string{"pcloud-attack", "cacti-rce"}, Text: "Here's what matters today. pCloud says someone attacked its password manager, and there's an unpatched hole in Cacti."},
		{Who: "anchor", Items: []string{"pcloud-attack"}, Text: "Michael is on the security desk. Michael, how bad is it?"},
		{Who: "security", Items: []string{"pcloud-attack"}, Text: "Honestly, we don't know yet. pCloud says it was contained, but customers got alerts from Luxembourg."},
		{Who: "anchor", Items: []string{"cacti-rce"}, Speed: &Speed{Name: "slow"}, Text: "And Cacti? I hear it takes only four requests to break in."},
		{Who: "security", Items: []string{"cacti-rce"}, Text: "That's right, four requests, against Cacti one point two point thirty, and the exploit is public."},
		{Who: "anchor", Items: []string{"passkeys-column"}, Text: "In an opinion piece for Wired, [Karen](/kˈɛɹən/) Smith argues it's time passwords retired. That's the paper for Saturday."},
	}}
}

func TestValidate(t *testing.T) {
	p := testPaper()
	cast := CastFor(nil, p)
	errs, warns := Validate(goodScript(), testEdition(), p, cast, "2026-11-28")
	if len(errs) > 0 {
		t.Fatalf("good script rejected: %+v", errs)
	}
	_ = warns
	for name, tc := range map[string]struct {
		edit func(s *Script)
		want string
	}{
		"unknown speaker": {func(s *Script) { s.Lines[3].Who = "health" }, "lines[3].who"},
		"unknown item":    {func(s *Script) { s.Lines[2].Items = []string{"nope"} }, "lines[2].items[0]"},
		"invented name": {func(s *Script) {
			s.Lines[3].Text = "Honestly, we don't know yet, but Microsoft says customers got alerts."
		}, `"Microsoft" is not in the items`},
		"invented number": {func(s *Script) { s.Lines[4].Text = "And Cacti? I hear it takes only nine requests to break in." }, "the number 9"},
		"no disclosure": {func(s *Script) {
			s.Lines[0].Text = "Good morning, it's Saturday. I'm Isabel, and this is The Isabel Intelligencer."
		}, "AI-generated"},
		"opinion unframed": {func(s *Script) {
			s.Lines[6].Text = "Over at Wired, Karen Smith says it's time passwords retired, and that's the paper."
		}, "say it is opinion"},
		"bare reaction": {func(s *Script) { s.Lines[3].Text = "Right." }, "at least 4 words"},
		"bad speed":     {func(s *Script) { s.Lines[4].Speed = &Speed{Name: "fast"} }, "lines[4].speed"},
		"bad gap":       {func(s *Script) { s.Lines[4].Gap = ptr(3.0) }, "lines[4].gap"},
	} {
		t.Run(name, func(t *testing.T) {
			s := goodScript()
			tc.edit(s)
			errs, _ := Validate(s, testEdition(), p, cast, "2026-11-28")
			found := false
			for _, e := range errs {
				if strings.Contains(e.Path+": "+e.Rule, tc.want) {
					found = true
				}
			}
			if !found {
				t.Fatalf("want %q, got %+v", tc.want, errs)
			}
		})
	}
}

func TestHeadlinesValidate(t *testing.T) {
	p := testPaper()
	s := Headlines(testEdition(), p, "2026-11-28")
	if errs, _ := Validate(s, testEdition(), p, CastFor(nil, p), "2026-11-28"); len(errs) > 0 {
		// The template need not pass the agent rules (it reads titles
		// verbatim), but it must at least disclose and cite real items.
		for _, e := range errs {
			if strings.Contains(e.Rule, "AI-generated") || strings.Contains(e.Path, ".items") || strings.Contains(e.Path, ".who") {
				t.Fatalf("headlines: %+v", e)
			}
		}
	}
	for _, l := range s.Lines {
		for _, id := range l.Items {
			if id == "passkeys-column" {
				t.Fatal("headlines read an opinion item")
			}
		}
	}
	if !strings.Contains(s.Lines[len(s.Lines)-1].Text, "Saturday") {
		t.Fatal("no sign-off", s.Lines[len(s.Lines)-1])
	}
}

func TestPronounce(t *testing.T) {
	cast := CastFor(nil, testPaper())
	got := pronounce("Karen's column. [Karen](/x/) again, and Karen.", cast)
	want := "[Karen](/kˈɛɹən/)'s column. [Karen](/x/) again, and [Karen](/kˈɛɹən/)."
	if got != want {
		t.Fatalf("got %q", got)
	}
	if Plain(want) != "Karen's column. Karen again, and Karen." {
		t.Fatal(Plain(want))
	}
}

// fakeTTS answers /v1/audio/speech with a tone as long as the text, padded
// with silence on both sides as Kokoro pads its clips.
var duringRender func()

func fakeTTS(t *testing.T, calls *atomic.Int32, bodies chan<- map[string]any) *Speech {
	network := testhttp.New()
	srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" || r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		calls.Add(1)
		if f := duringRender; f != nil {
			duringRender = nil
			f()
		}
		if bodies != nil {
			select {
			case bodies <- req:
			default:
			}
		}
		rate := 24000
		words := len(strings.Fields(req["input"].(string)))
		n := rate * words / 4
		pad := rate * 36 / 100
		pcm := make([]int16, pad+n+pad)
		for i := 0; i < n; i++ {
			pcm[pad+i] = int16(8000 * math.Sin(2*math.Pi*200*float64(i)/float64(rate)))
		}
		w.Header().Set("Content-Type", "audio/wav")
		_, _ = w.Write(wav(pcm, rate))
	}))
	t.Cleanup(srv.Close)
	return &Speech{BaseURL: srv.URL + "/v1", Model: "kokoro", Phonemes: true, Client: &http.Client{Transport: network.Transport(), Timeout: time.Minute}}
}

func wav(pcm []int16, rate int) []byte {
	var b bytes.Buffer
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+2*len(pcm)))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(rate), uint32(rate * 2), uint16(2), uint16(16)} {
		_ = binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(2*len(pcm)))
	_ = binary.Write(&b, binary.LittleEndian, pcm)
	return b.Bytes()
}

func TestParseWAVStreaming(t *testing.T) {
	b := wav([]int16{1, 2, 3}, 24000)
	binary.LittleEndian.PutUint32(b[40:], 0xFFFFFFFF)
	s, rate, err := ParseWAV(b)
	if err != nil || rate != 24000 || len(s) != 3 || s[2] != 3 {
		t.Fatal(s, rate, err)
	}
}

func TestLoop(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, key, err := keys.Issue(ctx, db, "daily", "test", auth.Read, auth.Publish)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := auth.Authenticate(ctx, db, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Publish(ctx, scope, "2026-11-28", testEdition(), nil); err != nil {
		t.Fatal(err)
	}
	p := testPaper()
	p.Audio = true
	cfg := &config.Config{Server: config.Server{Audio: &config.Audio{Provider: "openai-compatible", BaseURL: "http://tts/v1", Model: "kokoro", ScriptWait: "30m"}}, Papers: []config.Paper{p}}
	var calls atomic.Int32
	bodies := make(chan map[string]any, 64)
	now := time.Now()
	dir := t.TempDir()
	l := &Loop{Store: db, Config: func() *config.Config { return cfg }, Dir: dir, Now: func() time.Time { return now }, speech: fakeTTS(t, &calls, bodies)}

	l.Pass(ctx)
	if calls.Load() != 0 {
		t.Fatal("rendered before the script wait")
	}
	now = now.Add(31 * time.Minute)
	l.Pass(ctx)
	row, ok, err := db.AudioFor(ctx, "daily", "2026-11-28")
	if err != nil || !ok || row.Kind != KindHeadlines || row.File == "" {
		t.Fatalf("headlines not rendered: %+v %v", row, err)
	}
	first := Path(dir, "daily", "2026-11-28", row.File)
	if _, err := os.Stat(first); err != nil {
		t.Fatal(err)
	}
	n := calls.Load()
	l.Pass(ctx)
	if calls.Load() != n {
		t.Fatal("rendered the same source twice")
	}
	// A restore without data_dir/audio: the missing file is rendered again.
	os.Remove(first)
	l.Pass(ctx)
	if calls.Load() == n {
		t.Fatal("missing file not rendered again")
	}
	if _, err := os.Stat(first); err != nil {
		t.Fatal(err)
	}
	// A script that arrives while the headlines render: that render is
	// dropped, and the next pass renders the script.
	cfg.Papers[0].Voice.Anchor.Speed = 1.1 // a new source: the headlines render again
	duringRender = func() {
		if err := db.PutAudioScript(ctx, scope, "2026-11-28", goodScript().Encode()); err != nil {
			t.Error(err)
		}
	}
	l.Pass(ctx)
	if row, _, _ := db.AudioFor(ctx, "daily", "2026-11-28"); row.Kind != KindHeadlines || row.File != filepathBase(first) {
		t.Fatalf("superseded render committed: %+v", row)
	}

	if err := db.PutAudioScript(ctx, scope, "2026-11-28", goodScript().Encode()); err != nil {
		t.Fatal(err)
	}
	for len(bodies) > 0 {
		<-bodies
	}
	l.Pass(ctx)
	row, _, _ = db.AudioFor(ctx, "daily", "2026-11-28")
	if row.Kind != KindUpdate {
		t.Fatalf("script not rendered: %+v", row)
	}
	if _, err := os.Stat(first); !os.IsNotExist(err) {
		t.Fatal("replaced file kept")
	}
	var chapters []Chapter
	_ = json.Unmarshal(row.Chapters, &chapters)
	if len(chapters) < 3 || chapters[1].Item != "pcloud-attack" {
		t.Fatalf("chapters: %+v", chapters)
	}
	// The voices, speeds and pronunciations reached the speech service.
	seen := map[string]bool{}
	for len(bodies) > 0 {
		b := <-bodies
		seen[b["voice"].(string)] = true
		if strings.Contains(b["input"].(string), "Karen") && !strings.Contains(b["input"].(string), "[Karen](/") {
			t.Fatal("pronunciation not applied", b["input"])
		}
		if strings.HasPrefix(b["input"].(string), "And Cacti?") && b["speed"].(float64) != 0.92 {
			t.Fatal("named speed not applied", b["speed"])
		}
	}
	if !seen["af_heart"] || !seen["am_michael"] {
		t.Fatal("voices", seen)
	}
	// Trimming: 7 turns of tone padded by 0.72 s each would run longer.
	var words int
	for _, l := range goodScript().Lines {
		words += len(strings.Fields(l.Text))
	}
	if max := time.Duration(words) * time.Second / 4; row.Duration > max+4*time.Second {
		t.Fatalf("duration %v: padding not trimmed (speech %v)", row.Duration, max)
	}

	// A failing speech service backs off and gives up after MaxAttempts.
	cfg.Papers[0].Voice.Anchor.Voice = "af_bella"
	l.speech = &Speech{BaseURL: "http://unknown.invalid/v1", Model: "kokoro", Client: &http.Client{Transport: testhttp.New().Transport()}}
	l.Pass(ctx)
	row, _, _ = db.AudioFor(ctx, "daily", "2026-11-28")
	if row.Attempts != 1 || row.Error == "" || row.Kind != KindUpdate {
		t.Fatalf("failure not recorded: %+v", row)
	}
	l.Pass(ctx)
	if row2, _, _ := db.AudioFor(ctx, "daily", "2026-11-28"); row2.Attempts != 1 {
		t.Fatal("retried before backoff")
	}

	// Files past retention are deleted.
	cfg.Server.Audio.RetentionDays = 1
	now = now.Add(72 * time.Hour)
	l.Prune(ctx)
	if _, ok, _ := db.AudioFor(ctx, "daily", "2026-11-28"); ok {
		t.Fatal("expired audio kept")
	}
}

func filepathBase(p string) string {
	b := strings.TrimSuffix(p, ".flac")
	return b[len(b)-16:]
}
