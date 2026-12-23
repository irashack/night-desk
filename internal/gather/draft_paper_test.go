package gather

import (
	"encoding/json"
	"testing"
)

func TestGNewsDraftPaper(t *testing.T) {
	var p draftPaper
	if err := json.Unmarshal([]byte(`{"masthead":"The Daily","gnews_api":true}`), &p); err != nil || !p.GNewsAPI || p.Masthead != "The Daily" || p.Paper.GNewsAPI != nil {
		t.Fatal("draft worker must decode the flag without a list of searches", err)
	}
}
