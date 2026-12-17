package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"time"

	"github.com/irashack/night-desk/internal/config"
)

// ElevenLabs is ElevenLabs' text-to-speech API. Voices are voice IDs.
type ElevenLabs struct {
	BaseURL, Model, Key string
	Client              *http.Client
}

// elevenRate is the PCM rate asked for: 24 kHz, which every plan may use
// (44.1 kHz PCM needs a Pro plan).
const elevenRate = 24000

// NewElevenLabs returns the ElevenLabs client for an install's settings.
func NewElevenLabs(e *config.ElevenLabs, key string) *ElevenLabs {
	return &ElevenLabs{BaseURL: e.URL(), Model: e.ModelID(), Key: key,
		Client: &http.Client{Timeout: 3 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

// UsesPhonemes is false: ElevenLabs reads Kokoro's inline phonemes aloud.
func (e *ElevenLabs) UsesPhonemes() bool { return false }

// errorStatus is the short machine status ElevenLabs puts in an error body
// ({"detail":{"status":"quota_exceeded",...}}); anything else is dropped.
var errorStatus = regexp.MustCompile(`^[a-z_]{1,40}$`)

func elevenError(code int, body []byte) error {
	var e struct {
		Detail struct {
			Status string `json:"status"`
		} `json:"detail"`
	}
	if json.Unmarshal(body, &e) == nil && errorStatus.MatchString(e.Detail.Status) {
		return fmt.Errorf("elevenlabs answered %d (%s)", code, e.Detail.Status)
	}
	return fmt.Errorf("elevenlabs answered %d", code)
}

func (e *ElevenLabs) do(ctx context.Context, method, path string, body []byte, limit int64) ([]byte, error) {
	var last error
	for attempt := range 3 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(attempt) * 3 * time.Second):
			}
		}
		var rd io.Reader
		if body != nil {
			rd = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, e.BaseURL+path, rd)
		if err != nil {
			return nil, err
		}
		req.Header.Set("xi-api-key", e.Key)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := e.Client.Do(req)
		if err != nil {
			last = errors.New("elevenlabs unreachable")
			continue
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
		res.Body.Close()
		if err != nil {
			last = err
			continue
		}
		if int64(len(data)) > limit {
			return nil, fmt.Errorf("elevenlabs sent more than %d bytes", limit)
		}
		if res.StatusCode != http.StatusOK {
			last = elevenError(res.StatusCode, data)
			// 429 is the plan's concurrency limit or a busy system; quota and
			// key errors (401, 402) are final.
			if res.StatusCode >= 500 || res.StatusCode == http.StatusTooManyRequests {
				continue
			}
			return nil, last
		}
		return data, nil
	}
	return nil, last
}

// Say renders one turn as 16-bit PCM at 24 kHz. ElevenLabs accepts speeds
// from 0.7 to 1.2; others are clamped.
func (e *ElevenLabs) Say(ctx context.Context, voice, text string, speed float64) ([]int16, int, error) {
	if !elevenVoiceID.MatchString(voice) {
		return nil, 0, fmt.Errorf("%q is not an ElevenLabs voice ID", voice)
	}
	body, _ := json.Marshal(map[string]any{"text": text, "model_id": e.Model,
		"voice_settings": map[string]any{"speed": max(0.7, min(1.2, speed))}})
	data, err := e.do(ctx, http.MethodPost, "/v1/text-to-speech/"+url.PathEscape(voice)+"?output_format=pcm_24000", body, maxClip)
	if err != nil {
		return nil, 0, err
	}
	if len(data)%2 != 0 {
		data = data[:len(data)-1]
	}
	pcm := make([]int16, len(data)/2)
	for i := range pcm {
		pcm[i] = int16(binary.LittleEndian.Uint16(data[2*i:]))
	}
	return pcm, elevenRate, nil
}

var elevenVoiceID = regexp.MustCompile(`^[A-Za-z0-9]{8,40}$`)

// OwnVoices lists the account's own voices (Voice Design and clones), in the
// order the API returns them. A free account may use only these through the
// API: library and default voices answer 402. Needs the key's Voices read
// permission.
func (e *ElevenLabs) OwnVoices(ctx context.Context) ([]string, error) {
	data, err := e.do(ctx, http.MethodGet, "/v1/voices", nil, 8<<20)
	if err != nil {
		return nil, err
	}
	var res struct {
		Voices []struct {
			ID       string `json:"voice_id"`
			Category string `json:"category"`
		} `json:"voices"`
	}
	if err := json.Unmarshal(data, &res); err != nil {
		return nil, errors.New("elevenlabs voices: unreadable answer")
	}
	var out []string
	for _, v := range res.Voices {
		if (v.Category == "generated" || v.Category == "cloned" || v.Category == "professional") && elevenVoiceID.MatchString(v.ID) {
			out = append(out, v.ID)
		}
	}
	return out, nil
}

// ElevenCast swaps the cast's voices for ElevenLabs voice IDs: the paper's
// audio_voices for a role, else the install's voice, else the account's own
// voices in turn (anchor first). Speeds and names stay.
func ElevenCast(cast Cast, p config.Paper, e *config.ElevenLabs, own []string) (Cast, error) {
	out := cast
	out.Speakers = map[string]config.Speaker{}
	next := 0
	for _, role := range cast.Roles {
		s := cast.Speakers[role]
		switch {
		case p.AudioVoices[role] != "":
			s.Voice = p.AudioVoices[role]
		case e.Voice != "":
			s.Voice = e.Voice
		case len(own) > 0:
			s.Voice = own[next%len(own)]
			next++
		default:
			return Cast{}, errors.New("no ElevenLabs voice: set server.audio.elevenlabs.voice or papers[].audio_voices, or design a voice in the account")
		}
		out.Speakers[role] = s
	}
	return out, nil
}

// needsOwnVoices reports whether ElevenCast would cast from the account's voices.
func needsOwnVoices(cast Cast, p config.Paper, e *config.ElevenLabs) bool {
	if e.Voice != "" {
		return false
	}
	for _, role := range cast.Roles {
		if p.AudioVoices[role] == "" {
			return true
		}
	}
	return false
}
