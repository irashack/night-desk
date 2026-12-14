-- Index each candidate's alias URLs so reader lookups by link use an index
-- instead of reading every candidate's aliases JSON. candidates.aliases stays
-- the source of truth; triggers keep this table in step on insert and on any
-- change to aliases, and pruning a candidate removes its rows by cascade.
CREATE TABLE candidate_aliases (
 paper_id TEXT NOT NULL,
 url TEXT NOT NULL,
 candidate_id INTEGER NOT NULL REFERENCES candidates(id) ON DELETE CASCADE,
 PRIMARY KEY(paper_id, url, candidate_id)
) WITHOUT ROWID;
CREATE INDEX candidate_aliases_candidate ON candidate_aliases(candidate_id);

INSERT OR IGNORE INTO candidate_aliases(paper_id, url, candidate_id)
 SELECT c.paper_id, a.value, c.id FROM candidates c, json_each(c.aliases) a WHERE a.type='text';

CREATE TRIGGER candidate_aliases_insert AFTER INSERT ON candidates BEGIN
 INSERT OR IGNORE INTO candidate_aliases(paper_id, url, candidate_id)
  SELECT NEW.paper_id, value, NEW.id FROM json_each(NEW.aliases) WHERE type='text';
END;

CREATE TRIGGER candidate_aliases_update AFTER UPDATE OF paper_id, aliases ON candidates BEGIN
 DELETE FROM candidate_aliases WHERE candidate_id=OLD.id;
 INSERT OR IGNORE INTO candidate_aliases(paper_id, url, candidate_id)
  SELECT NEW.paper_id, value, NEW.id FROM json_each(NEW.aliases) WHERE type='text';
END;
