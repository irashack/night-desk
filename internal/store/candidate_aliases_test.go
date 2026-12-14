package store

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"reflect"
	"strings"
	"testing"
)

// TestCandidateAliasesMigration backfills the alias index from existing
// candidates and keeps it in step when aliases change or a candidate is
// pruned.
func TestCandidateAliasesMigration(t *testing.T) {
	ctx := context.Background()
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err = s.db.Exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	paths, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		if path >= "migrations/031" {
			continue
		}
		body, err := migrations.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.Exec(string(body)); err != nil {
			t.Fatal(err)
		}
		if _, err = s.db.Exec("INSERT INTO schema_migrations VALUES (?,?)", path, now()); err != nil {
			t.Fatal(err)
		}
	}
	for i, row := range []struct{ paper, aliases string }{
		{"a", `["https://example.com/r1","https://example.com/shared"]`},
		{"a", `["https://example.com/shared"]`},
		{"b", `["https://example.com/r1"]`},
		{"a", `[]`},
	} {
		if _, err = s.db.Exec(`INSERT INTO candidates
		 (id,paper_id,section,canonical_url,aliases,outlet,title,fetched_at,byline,text,state)
		 VALUES (?,?,'news',?,?,'Desk','Title',?,'[]','Text','ok')`, i+1, row.paper, fmt.Sprintf("https://example.com/%d", i), row.aliases, now()); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows := func() string {
		t.Helper()
		var raw string
		if err := s.db.QueryRow(`SELECT coalesce(group_concat(paper_id||' '||url||' '||candidate_id, ';'),'') FROM (SELECT * FROM candidate_aliases ORDER BY paper_id,url,candidate_id)`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	want := "a https://example.com/r1 1;a https://example.com/shared 1;a https://example.com/shared 2;b https://example.com/r1 3"
	if got := rows(); got != want {
		t.Fatalf("backfill:\n got %s\nwant %s", got, want)
	}
	if _, err = s.db.Exec(`UPDATE candidates SET aliases='["https://example.com/new"]' WHERE id=2`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT INTO candidates
	 (id,paper_id,section,canonical_url,aliases,outlet,title,fetched_at,byline,text,state)
	 VALUES (5,'b','news','https://example.com/5','["https://example.com/r5"]','Desk','Title',?,'[]','Text','ok')`, now()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("DELETE FROM candidates WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	want = "a https://example.com/new 2;b https://example.com/r1 3;b https://example.com/r5 5"
	if got := rows(); got != want {
		t.Fatalf("after update, insert and prune:\n got %s\nwant %s", got, want)
	}
}

// TestReadableLinksUsesIndexes checks that the readable-link lookup never
// scans the paper's candidates, so its cost does not grow with the archive.
func TestReadableLinksUsesIndexes(t *testing.T) {
	s, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err = s.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	// A few thousand snapshots in two papers, each with two aliases, then
	// planner statistics as a long-running server would have them.
	if _, err = s.db.Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<5000)
	 INSERT INTO candidates (paper_id,section,canonical_url,aliases,outlet,title,fetched_at,byline,text,state)
	 SELECT CASE WHEN i%5=0 THEN 'b' ELSE 'a' END,'news','https://example.com/'||i,
	  json_array('https://example.com/r/'||i,'https://example.com/feed/'||i),'Desk','Title',?,'[]','Text',
	  CASE WHEN i%7=0 THEN 'unavailable' ELSE 'ok' END FROM n`, now()); err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec("ANALYZE"); err != nil {
		t.Fatal(err)
	}
	var links []string
	want := map[string]bool{}
	for i := 1; i <= 24; i++ {
		var link string
		switch i % 3 {
		case 0:
			link = fmt.Sprintf("https://example.com/%d", i)
		case 1:
			link = fmt.Sprintf("https://example.com/r/%d", i)
		default:
			link = fmt.Sprintf("https://example.com/missing/%d", i)
		}
		links = append(links, link)
		if i%3 != 2 && i%5 != 0 && i%7 != 0 {
			want[link] = true
		}
	}
	list, _ := json.Marshal(links)
	got := map[string]bool{}
	rows, err := s.db.Query(readableLinksQuery, string(list), "a")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var link string
		if err := rows.Scan(&link); err != nil {
			t.Fatal(err)
		}
		got[link] = true
	}
	rows.Close()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("readable links:\n got %v\nwant %v", got, want)
	}

	rows, err = s.db.Query("EXPLAIN QUERY PLAN "+readableLinksQuery, string(list), "a")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plan, "\n")
	for _, step := range plan {
		// Only the caller's list of links may be read in full.
		if strings.HasPrefix(step, "SCAN ") && !strings.HasPrefix(step, "SCAN l ") {
			t.Fatalf("lookup scans a table:\n%s", joined)
		}
	}
	for _, step := range []string{
		"SEARCH c USING INDEX sqlite_autoindex_candidates_1 (paper_id=? AND canonical_url=?)",
		"SEARCH a USING PRIMARY KEY (paper_id=? AND url=?)",
	} {
		if !strings.Contains(joined, step) {
			t.Fatalf("plan lacks %q:\n%s", step, joined)
		}
	}
}
