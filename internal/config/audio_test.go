package config

import (
	"path/filepath"
	"strings"
	"testing"
)

const audioServer = `  audio:
    provider: openai-compatible
    base_url: http://kokoro-tts.kokoro-tts:8880/v1
    model: kokoro
    key_file: tts-key
papers:`

const audioPaper = `  look: broadsheet
  audio: true
  voice:
    anchor: {name: Isabel, voice: af_heart, speed: 1.05}
    correspondents:
    - {role: security, name: Michael, voice: am_michael}
    tone: warm, direct, practical
    sign_off: Go make it a useful {weekday}.
    pronounce: {Knuth: nˈuθ}
    speeds: {ceremony: 0.92}`

func TestAudioConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paper.yaml")
	on := strings.Replace(strings.Replace(valid, "papers:", audioServer, 1), "  look: broadsheet", audioPaper, 1)
	write(t, path, on)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := c.Paper("daily")
	if !c.AudioOn(p) || p.Voice.Correspondents[0].Role != "security" || !c.Server.Audio.PhonemesOn() || !filepath.IsAbs(c.Server.Audio.KeyFile) || c.Server.Audio.Wait().Minutes() != 45 {
		t.Fatalf("%+v %+v", c.Server.Audio, p.Voice)
	}
	for _, tt := range []struct{ from, to, want string }{
		{"provider: openai-compatible", "provider: gemini", "server.audio.provider"},
		{"base_url: http://kokoro-tts.kokoro-tts:8880/v1", "base_url: kokoro:8880", "server.audio.base_url"},
		{"speed: 1.05}", "speed: 4}", "papers[0].voice.anchor.speed"},
		{"role: security", "role: anchor", "papers[0].voice.correspondents[0].role"},
		{"{Knuth: nˈuθ}", "{Knuth: /nuth/}", "papers[0].voice.pronounce.Knuth"},
	} {
		write(t, path, strings.Replace(on, tt.from, tt.to, 1))
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", tt.to, err)
		}
	}
	// A paper cannot opt in when the install has no speech service.
	write(t, path, strings.Replace(valid, "  look: broadsheet", "  look: broadsheet\n  audio: true", 1))
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "papers[0].audio: needs server.audio") {
		t.Fatal(err)
	}
}
