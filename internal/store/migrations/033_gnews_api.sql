-- Timestamps are Unix nanoseconds. All papers spend the same daily budget.
CREATE TABLE gnews_budget (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    utc_day TEXT NOT NULL,
    used INTEGER NOT NULL CHECK (used BETWEEN 0 AND 100),
    last_start INTEGER NOT NULL,
    blocked_until INTEGER NOT NULL
);
INSERT INTO gnews_budget VALUES (1, '', 0, 0, 0);

CREATE TABLE gnews_searches (
    paper_id TEXT NOT NULL,
    search_id TEXT NOT NULL,
    started_at INTEGER NOT NULL,
    PRIMARY KEY (paper_id, search_id)
);
