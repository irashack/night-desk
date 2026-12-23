package store

import (
	"strings"
	"testing"
)

// Publishing looks up every item, on papers without GNews too: neither branch
// may read all of a paper's candidates.
func TestDelayedTimeLookupUsesIndexes(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+delayedTimeQuery, "a", "https://example.com/a")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	plan := []string{}
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	text := strings.Join(plan, "\n")
	if strings.Contains(text, "SCAN candidate") || !strings.Contains(text, "paper_id=? AND canonical_url=?") || !strings.Contains(text, "paper_id=? AND url=?") || !strings.Contains(text, "rowid=?") {
		t.Fatalf("plan:\n%s", text)
	}
}
