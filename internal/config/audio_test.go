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

func TestElevenLabsConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "paper.yaml")
	server := strings.Replace(audioServer, "papers:", "    elevenlabs:\n      key_file: elevenlabs-key\npapers:", 1)
	paper := audioPaper + "\n  audio_provider: elevenlabs\n  audio_voices: {anchor: DesignedAnchor01}"
	on := strings.Replace(strings.Replace(valid, "papers:", server, 1), "  look: broadsheet", paper, 1)
	write(t, path, on)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	p, _ := c.Paper("daily")
	e := c.Server.Audio.ElevenLabs
	if !c.ElevenLabsOn(p) || !filepath.IsAbs(e.KeyFile) || e.URL() != ElevenLabsBaseURL || e.ModelID() != ElevenLabsModel || p.AudioVoices["anchor"] != "DesignedAnchor01" {
		t.Fatalf("%+v %+v", e, p)
	}
	for _, tt := range []struct{ from, to, want string }{
		{"audio_provider: elevenlabs", "audio_provider: gemini", "papers[0].audio_provider"},
		{"audio_provider: elevenlabs", "audio_provider: kokoro", "papers[0].audio_voices"},
		{"{anchor: DesignedAnchor01}", "{Sports Desk: DesignedAnchor01}", "papers[0].audio_voices.Sports Desk"},
		{"{anchor: DesignedAnchor01}", "{anchor: ../x}", "papers[0].audio_voices.anchor"},
		{"key_file: elevenlabs-key", "key_file: elevenlabs-key\n      base_url: http://api.elevenlabs.io", "server.audio.elevenlabs.base_url"},
		{"key_file: elevenlabs-key", "key_file: elevenlabs-key\n      voice: no", "server.audio.elevenlabs.voice"},
		{"key_file: elevenlabs-key", "model: x\n      voice: JBFqnCBsd6RMkjVDRZzb", "server.audio.elevenlabs.key_file"},
	} {
		write(t, path, strings.Replace(on, tt.from, tt.to, 1))
		if _, err := Load(path); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", tt.to, err)
		}
	}
	// A paper cannot choose ElevenLabs when the install has not configured it.
	write(t, path, strings.Replace(strings.Replace(valid, "papers:", audioServer, 1), "  look: broadsheet", paper, 1))
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "papers[0].audio_provider: elevenlabs needs server.audio.elevenlabs") {
		t.Fatal(err)
	}
}
