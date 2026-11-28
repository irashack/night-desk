CREATE TABLE edition_audio (
 paper_id TEXT NOT NULL,
 date TEXT NOT NULL,
 script TEXT CHECK(script IS NULL OR json_valid(script)),
 script_at TEXT,
 kind TEXT,
 source TEXT,
 file TEXT,
 bytes INTEGER,
 duration_ms INTEGER,
 chapters TEXT CHECK(chapters IS NULL OR json_valid(chapters)),
 rendered_at TEXT,
 attempts INTEGER NOT NULL DEFAULT 0,
 failed_source TEXT,
 error TEXT,
 retry_at TEXT,
 PRIMARY KEY(paper_id, date)
);
