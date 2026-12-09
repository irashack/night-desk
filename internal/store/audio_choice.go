package store

import (
	"context"

	"github.com/irashack/night-desk/internal/auth"
)

// AudioChoices returns each paper's reader choice for its audio edition
// (true: on). Papers whose reader never chose are absent.
func (s *Store) AudioChoices(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT paper_id, audio FROM paper_audio_choices`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var paper string
		var on int
		if err := rows.Scan(&paper, &on); err != nil {
			return nil, err
		}
		out[paper] = on == 1
	}
	return out, rows.Err()
}

// SetAudioChoice records the reader's choice for the paper's audio edition.
func (s *Store) SetAudioChoice(ctx context.Context, scope auth.PaperScope, on bool) error {
	paper, err := scopeID(scope)
	if err != nil {
		return err
	}
	v := 0
	if on {
		v = 1
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO paper_audio_choices(paper_id,audio,chosen_at) VALUES (?,?,?)
	 ON CONFLICT(paper_id) DO UPDATE SET audio=excluded.audio, chosen_at=excluded.chosen_at`, paper, v, now())
	return err
}
