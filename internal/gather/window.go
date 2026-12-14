package gather

import (
	"time"

	"github.com/irashack/night-desk/internal/config"
)

// draftWindowOpens returns when the paper's drafting window next opens, if
// that is after now and this worker drafts the paper (agent_role reviewer or
// none, with a deadline). It returns the zero time when the window is already
// open or the worker never drafts, so a run started now need not stop early.
func draftWindowOpens(p config.Paper, now time.Time) time.Time {
	if (p.Role() != "reviewer" && p.Role() != "none") || p.Deadline == nil {
		return time.Time{}
	}
	deadline, err := upcomingDeadline(p, now)
	if err != nil {
		return time.Time{}
	}
	lead, err := p.DraftLeadTime()
	if err != nil {
		return time.Time{}
	}
	if opens := deadline.Add(-lead); now.Before(opens) {
		return opens
	}
	return time.Time{}
}
