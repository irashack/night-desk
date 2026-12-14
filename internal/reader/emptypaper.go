package reader

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"github.com/irashack/night-desk/internal/auth"
	"github.com/irashack/night-desk/internal/config"
	"github.com/irashack/night-desk/internal/scheduler"
	"github.com/irashack/night-desk/internal/store"
)

// emptyPaper is what a paper that has published nothing yet tells its
// reader: a headline and, when there is more to say, a detail line.
type emptyPaper struct {
	Headline, Detail string
}

// Text is the headline and detail as one sentence pair, for the reader API.
func (e emptyPaper) Text() string {
	if e.Detail == "" {
		return e.Headline + "."
	}
	return e.Headline + ". " + e.Detail
}

// emptyPaperStatus explains why paper p has no edition yet from what the
// server already knows: its configuration (role, deadline, timezone), its
// agent keys and today's draft and run. It never promises a time the
// configuration does not set.
func (s *Server) emptyPaperStatus(ctx context.Context, p config.Paper) (emptyPaper, error) {
	zone := paperZone(p.Timezone)
	now := s.now().In(zone)
	today := now.Format("2006-01-02")
	draft, err := s.Store.RunDraft(ctx, p.ID, today)
	hasDraft := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return emptyPaper{}, err
	}
	run, err := s.Store.RunState(ctx, p.ID, today)
	if err != nil {
		return emptyPaper{}, err
	}
	keys, err := s.Store.Keys(ctx, p.ID)
	if err != nil {
		return emptyPaper{}, err
	}
	return describeEmptyPaper(p, now, draft.State, hasDraft, run, keys), nil
}

func describeEmptyPaper(p config.Paper, now time.Time, draftState string, hasDraft bool, run string, keys []store.Key) emptyPaper {
	author := p.Role() == "author"
	var due time.Time
	if p.Deadline != nil {
		if d, err := scheduler.Deadline(p, now); err == nil {
			due = d.In(now.Location())
		}
	}
	at := due.Format("3:04 pm")
	switch {
	case draftState == "held" || run == "held":
		return emptyPaper{"Your first paper is held for review", "It goes out once it is approved."}
	case draftState == "in_review":
		if !due.IsZero() && now.Before(due) {
			return emptyPaper{"Your first paper is in review", "It is due at " + at + "."}
		}
		return emptyPaper{"Your first paper is in review", "It goes out once it is approved."}
	}
	// Who writes the paper: its agent for an author paper, Night Desk's
	// worker otherwise. Connected means a live key that can do so has
	// been used; a draft for today also shows it has.
	need := auth.Draft
	if author {
		need = auth.Publish
	}
	connected := hasDraft
	for _, k := range keys {
		if k.RevokedAt == nil && k.LastUsedAt != nil && slices.Contains(k.Capabilities, need) {
			connected = true
		}
	}
	switch {
	case !connected && author:
		return emptyPaper{"No author is connected yet", "Your first paper arrives once the paper's agent starts publishing."}
	case !connected:
		return emptyPaper{"Night Desk's worker has not connected yet", "Your first paper arrives once the worker starts gathering and drafting."}
	case due.IsZero() && author:
		return emptyPaper{"Your first paper arrives when your author publishes it", ""}
	case due.IsZero():
		return emptyPaper{"Your paper has no deadline yet", "Night Desk drafts each edition ahead of a deadline; the first paper follows once one is set."}
	case run == "failed":
		return emptyPaper{"Today's paper did not go out", "The next one is due tomorrow at " + at + "."}
	case !now.Before(due):
		return emptyPaper{"Your first paper is running late", "It was due at " + at + "."}
	case hasDraft:
		return emptyPaper{"Your first paper is being prepared for " + at, ""}
	}
	return emptyPaper{"Your first paper is due at " + at, ""}
}
