-- Where a candidate came from, when that changes how its age is treated.
-- Empty for feeds and Google News searches; 'gnews_api' for GNews results,
-- which arrive hours after publication.
ALTER TABLE candidates ADD COLUMN origin TEXT NOT NULL DEFAULT '' CHECK(origin IN ('','gnews_api'));
-- Set when the operator's search named the section: drafting keeps it there.
ALTER TABLE candidates ADD COLUMN section_fixed INTEGER NOT NULL DEFAULT 0 CHECK(section_fixed IN (0,1));

-- When a delayed story in a published edition first appeared at its outlet,
-- recorded at publication because candidates are pruned and editions are not.
CREATE TABLE edition_story_times (
 paper_id TEXT NOT NULL,
 date TEXT NOT NULL,
 item_id TEXT NOT NULL,
 published_at TEXT NOT NULL,
 PRIMARY KEY(paper_id, date, item_id),
 FOREIGN KEY(paper_id, date) REFERENCES editions(paper_id, date) ON DELETE CASCADE
) WITHOUT ROWID;
