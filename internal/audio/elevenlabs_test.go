package audio

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/keys"
	"github.com/irashack/night-desk/internal/store"
	"github.com/irashack/night-desk/internal/testhttp"
)

// fakeEleven answers ElevenLabs' voices and text-to-speech endpoints with
// raw 24 kHz PCM, or with status when it is set.
type fakeEleven struct {
	mu     sync.Mutex
	status int
	calls  atomic.Int32
	voices []string // voice IDs spoken, in order
	texts  []string
	speeds []float64
}

func (f *fakeEleven) client(t *testing.T) *ElevenLabs {
	network := testhttp.New()
	srv := network.Server(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("xi-api-key") != "test-key" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		f.mu.Lock()
		status := f.status
		f.mu.Unlock()
		if status != 0 {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"detail":{"status":"quota_exceeded","message":"This request exceeds your quota of 10000. You have 12 credits remaining."}}`))
			return
		}
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/voices":
			_, _ = w.Write([]byte(`{"voices":[{"voice_id":"JBFqnCBsd6RMkjVDRZzb","category":"premade"},{"voice_id":"DesignedAnchor01","category":"generated"},{"voice_id":"LibraryVoice0001","category":"professional_library"},{"voice_id":"DesignedDesk0002","category":"generated"}]}`))
		case r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/v1/text-to-speech/"):
			if r.URL.Query().Get("output_format") != "pcm_24000" {
				http.Error(w, "format", http.StatusBadRequest)
				return
			}
			var req struct {
				Text     string `json:"text"`
				Model    string `json:"model_id"`
				Settings struct {
					Speed float64 `json:"speed"`
				} `json:"voice_settings"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			f.calls.Add(1)
			f.mu.Lock()
			f.voices = append(f.voices, strings.TrimPrefix(r.URL.Path, "/v1/text-to-speech/"))
			f.texts = append(f.texts, req.Text)
			f.speeds = append(f.speeds, req.Settings.Speed)
			f.mu.Unlock()
			n := elevenRate * len(strings.Fields(req.Text)) / 4
			b := make([]byte, 2*n)
			for i := 0; i < n; i++ {
				binary.LittleEndian.PutUint16(b[2*i:], uint16(int16(8000*math.Sin(2*math.Pi*220*float64(i)/elevenRate))))
			}
			_, _ = w.Write(b)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return &ElevenLabs{BaseURL: srv.URL, Model: "eleven_multilingual_v2", Key: "test-key", Client: &http.Client{Transport: network.Transport(), Timeout: time.Minute}}
}

func TestElevenCast(t *testing.T) {
	p := testPaper()
	cast := CastFor(&config.Audio{}, p)
	e := &config.ElevenLabs{}
	if !needsOwnVoices(cast, p, e) {
		t.Fatal("own voices not needed")
	}
	if _, err := ElevenCast(cast, p, e, nil); err == nil {
		t.Fatal("cast without any voice")
	}
	c, err := ElevenCast(cast, p, e, []string{"DesignedAnchor01"})
	if err != nil || c.Speakers["anchor"].Voice != "DesignedAnchor01" || c.Speakers["security"].Voice != "DesignedAnchor01" || c.Speakers["anchor"].Speed != 1.05 {
		t.Fatal(c.Speakers, err)
	}
	p.AudioVoices = map[string]string{"anchor": "PaperAnchorVoice"}
	e.Voice = "InstallVoice0001"
	if needsOwnVoices(cast, p, e) {
		t.Fatal("own voices needed with an install voice")
	}
	c, _ = ElevenCast(cast, p, e, nil)
	if c.Speakers["anchor"].Voice != "PaperAnchorVoice" || c.Speakers["security"].Voice != "InstallVoice0001" {
		t.Fatal(c.Speakers)
	}
	if cast.Speakers["anchor"].Voice != "af_heart" {
		t.Fatal("ElevenCast changed the Kokoro cast")
	}
}

func TestElevenLabsLoop(t *testing.T) {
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
	if err := db.PutAudioScript(ctx, scope, "2026-11-28", goodScript().Encode()); err != nil {
		t.Fatal(err)
	}
	p := testPaper()
	p.Audio = true
	audio := &config.Audio{Provider: "openai-compatible", BaseURL: "http://tts/v1", Model: "kokoro", ScriptWait: "30m"}
	cfg := &config.Config{Server: config.Server{Audio: audio}, Papers: []config.Paper{p}}
	var kokoro atomic.Int32
	el := &fakeEleven{}
	dir := t.TempDir()
	l := &Loop{Store: db, Config: func() *config.Config { return cfg }, Dir: dir, Now: time.Now, speech: fakeTTS(t, &kokoro, nil), eleven: el.client(t)}

	// Kokoro paper: ElevenLabs configured, but never called.
	audio.ElevenLabs = &config.ElevenLabs{KeyFile: "/unused"}
	l.Pass(ctx)
	row, _, _ := db.AudioFor(ctx, "daily", "2026-11-28")
	if row.Kind != KindUpdate || kokoro.Load() == 0 || el.calls.Load() != 0 {
		t.Fatalf("kokoro paper: %+v kokoro=%d eleven=%d", row, kokoro.Load(), el.calls.Load())
	}
	kokoroSource := row.Source

	// The paper switches to ElevenLabs: a new source, spoken by the
	// account's designed voices in turn, without Kokoro's phonemes.
	cfg.Papers[0].AudioProvider = config.ProviderElevenLabs
	before := kokoro.Load()
	l.Pass(ctx)
	row, _, _ = db.AudioFor(ctx, "daily", "2026-11-28")
	if row.Source == kokoroSource || row.File == "" || kokoro.Load() != before || int(el.calls.Load()) != len(goodScript().Lines) {
		t.Fatalf("elevenlabs paper: %+v kokoro=%d eleven=%d", row, kokoro.Load()-before, el.calls.Load())
	}
	if _, err := os.Stat(Path(dir, "daily", "2026-11-28", row.File)); err != nil {
		t.Fatal(err)
	}
	if el.voices[0] != "DesignedAnchor01" || el.voices[3] != "DesignedDesk0002" {
		t.Fatal("voices", el.voices)
	}
	for i, text := range el.texts {
		if strings.Contains(text, "](/") {
			t.Fatal("phonemes sent to ElevenLabs", text)
		}
		if el.speeds[i] < 0.7 || el.speeds[i] > 1.2 {
			t.Fatal("speed out of range", el.speeds[i])
		}
	}

	// Out of credits: the same edition falls back to Kokoro and is kept.
	el.mu.Lock()
	el.status = http.StatusUnauthorized
	el.mu.Unlock()
	cfg.Papers[0].AudioVoices = map[string]string{"anchor": "PaperAnchorVoice"} // a new source
	before = kokoro.Load()
	l.Pass(ctx)
	row, _, _ = db.AudioFor(ctx, "daily", "2026-11-28")
	if kokoro.Load() == before || row.File == "" || row.Error != "" || row.Attempts != 0 {
		t.Fatalf("fallback: %+v kokoro=%d", row, kokoro.Load()-before)
	}
	// Rendered once for this source: no second ElevenLabs attempt.
	calls := el.calls.Load()
	l.Pass(ctx)
	if el.calls.Load() != calls {
		t.Fatal("ElevenLabs retried after the fallback rendered")
	}
}

func TestElevenLabsErrors(t *testing.T) {
	el := (&fakeEleven{status: http.StatusPaymentRequired}).client(t)
	_, _, err := el.Say(context.Background(), "DesignedAnchor01", "Hello there.", 1)
	if err == nil || err.Error() != "elevenlabs answered 402 (quota_exceeded)" {
		t.Fatal(err)
	}
	if strings.Contains(err.Error(), "credits remaining") {
		t.Fatal("message leaked into the error")
	}
	if _, _, err := el.Say(context.Background(), "../voices", "Hi.", 1); err == nil {
		t.Fatal("bad voice ID sent")
	}
	ok := (&fakeEleven{}).client(t)
	pcm, rate, err := ok.Say(context.Background(), "DesignedAnchor01", "one two three four", 1)
	if err != nil || rate != 24000 || len(pcm) != 24000 {
		t.Fatal(len(pcm), rate, err)
	}
	voices, err := ok.OwnVoices(context.Background())
	if err != nil || strings.Join(voices, ",") != "DesignedAnchor01,DesignedDesk0002" {
		t.Fatal(voices, err)
	}
}
