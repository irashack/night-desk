-- Pages the reader fetched on a story's first open, when the gathering worker
-- kept no snapshot of it. One row per paper and edition link: the text when the
-- fetch worked, or the failure and when another try is allowed (retry_at NULL:
-- never). Pruned with candidates by the paper's retention_days.
CREATE TABLE story_pages (
 paper_id TEXT NOT NULL,
 url TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('ok','failed')),
 text TEXT NOT NULL CHECK(length(CAST(text AS BLOB))<=204800),
 fetched_at TEXT NOT NULL,
 retry_at TEXT,
 PRIMARY KEY(paper_id, url)
) WITHOUT ROWID;
CREATE INDEX story_pages_paper_fetched ON story_pages(paper_id, fetched_at);
