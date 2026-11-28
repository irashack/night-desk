package api_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/keys"
)

func TestAudioScript(t *testing.T) {
	a := setup(t, nil)
	if w := a.request("PUT", "/api/v1/editions/2026-10-27", fixture(t), a.key); w.Code != 200 && w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	var ed struct {
		Sections []struct {
			Items []struct{ ID, Title, Summary string } `json:"items"`
		} `json:"sections"`
	}
	_ = json.Unmarshal([]byte(fixture(t)), &ed)
	item := ed.Sections[0].Items[0]
	script := func(text string) string {
		b, _ := json.Marshal(map[string]any{"lines": []map[string]any{
			{"who": "anchor", "items": []string{}, "text": "Good morning. This is the daily update, read by AI voices from today's paper."},
			{"who": "anchor", "items": []string{item.ID}, "text": text},
			{"who": "correspondent", "items": []string{item.ID}, "text": "Thanks. That's the main story this morning, and there's more in the paper."},
			{"who": "anchor", "items": []string{}, "text": "That's all for this morning, and thank you for listening to the update. Have a good day, everyone, and stay curious out there."},
		}})
		return string(b)
	}
	good := script("Our first story this morning is the one at the top of the paper, so let's get into it together.")
	// Off until the operator opts the paper in.
	if w := a.request("PUT", "/api/v1/editions/2026-10-27/audio", good, a.key); w.Code != 409 {
		t.Fatal("audio off:", w.Code, w.Body.String())
	}
	if w := a.request("GET", "/api/v1/editions/2026-10-27/audio", "", a.key); w.Code != 200 || !strings.Contains(w.Body.String(), `"state":"off"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	a.config.Server.Audio = &config.Audio{Provider: "openai-compatible", BaseURL: "http://tts:8880/v1", Model: "kokoro"}
	a.config.Papers[0].Audio = true
	if w := a.request("PUT", "/api/v1/editions/2026-10-28/audio", good, a.key); w.Code != 404 {
		t.Fatal("unpublished date:", w.Code)
	}
	bad := script("Our first story comes from Zanzibar, where nine hundred people gathered this morning to talk about it.")
	w := a.request("PUT", "/api/v1/editions/2026-10-27/audio", bad, a.key)
	if w.Code != 422 || !strings.Contains(w.Body.String(), "Zanzibar") || !strings.Contains(w.Body.String(), "the number 900") {
		t.Fatal("ungrounded script:", w.Code, w.Body.String())
	}
	if w := a.request("PUT", "/api/v1/editions/2026-10-27/audio", `{"lines":[],"extra":1}`, a.key); w.Code != 422 {
		t.Fatal("unknown field:", w.Code)
	}
	w = a.request("PUT", "/api/v1/editions/2026-10-27/audio", good, a.key)
	if w.Code != 202 || !strings.Contains(w.Body.String(), `"script":true`) || !strings.Contains(w.Body.String(), `"state":"waiting"`) {
		t.Fatal("good script:", w.Code, w.Body.String())
	}
	// A read-only key reads the state but cannot submit; a worker key (draft) can.
	_, readKey, _ := keys.Issue(t.Context(), a.db, "daily", "read", auth.Read)
	if w := a.request("PUT", "/api/v1/editions/2026-10-27/audio", good, readKey); w.Code != 403 {
		t.Fatal("read key submitted:", w.Code)
	}
	// A worker's draft key cannot put words in readers' ears past review.
	_, workerKey, _ := keys.Issue(t.Context(), a.db, "daily", "worker", auth.Read, auth.Gather, auth.Draft)
	if w := a.request("PUT", "/api/v1/editions/2026-10-27/audio", good, workerKey); w.Code != 403 {
		t.Fatal("worker key submitted:", w.Code, w.Body.String())
	}
	// Only the newest edition is rendered.
	if w := a.request("PUT", "/api/v1/editions/2026-10-28", fixture(t), a.key); w.Code != 200 && w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := a.request("PUT", "/api/v1/editions/2026-10-27/audio", good, a.key); w.Code != 409 {
		t.Fatal("older edition:", w.Code, w.Body.String())
	}
}

func TestVoicePatch(t *testing.T) {
	a, _ := setupEditorial(t)
	w := a.request("PATCH", "/api/v1/paper", `{"voice":{"anchor":{"name":"Isabel","voice":"af_heart","speed":1.05},"correspondents":[{"role":"security","name":"Michael","voice":"am_michael"}],"tone":"warm, direct","pronounce":{"Knuth":"nˈuθ"}}}`, a.key)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"role":"security"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, bad := range []string{
		`{"voice":{"anchor":{"speed":3}}}`,
		`{"voice":{"anchor":{},"correspondents":[{"role":"anchor"}]}}`,
		`{"voice":{"anchor":{},"pronounce":{"Knuth":"/nuth/"}}}`,
		`{"voice":{"anchor":{"voice":"af heart"}}}`,
	} {
		if w := a.request("PATCH", "/api/v1/paper", bad, a.key); w.Code != 422 {
			t.Fatal(bad, w.Code, w.Body.String())
		}
	}
	if w := a.request("PATCH", "/api/v1/paper", `{"voice":null}`, a.key); w.Code != 200 || strings.Contains(w.Body.String(), `"voice"`) {
		t.Fatal(w.Code, w.Body.String())
	}
}
