-- A paper's reader turning its audio edition on or off from the reader. The
-- choice wins over the paper's declared audio switch; no row means the
-- reader never chose.
CREATE TABLE paper_audio_choices (
	paper_id TEXT PRIMARY KEY,
	audio INTEGER NOT NULL CHECK (audio IN (0,1)),
	chosen_at TEXT NOT NULL
);
