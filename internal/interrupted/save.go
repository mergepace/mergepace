package interrupted

import (
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

// SavedRun is the run a last save is about, as Mergepace saved it: the
// start the saved branch's claim was made for (never the save's message or
// the branch name), the login that run called in as, and the launcher that
// start went through ("" when the start names none, or the launcher can't
// be read or is gone).
type SavedRun struct {
	Start, Account, Launcher string
}

// HoldFromSave is the account hold a run's last save asks for
// (docs/design/resume/README.md, sections 2 and 5; #1472, #1759): said is
// what the save's commit message says, run the run the saved branch was
// named for, provider the AI provider a launcher's kind runs (launcher ID
// to its name, "" for none) and at when the save was pushed. Only a save
// that names run's start and says it stopped for credits asks for one. It
// holds what a final report that names no provider holds (Scoped): the
// provider's account of run's launcher, else that launcher alone, else,
// with no launcher known, the whole login. Its tries come as for any stop
// (AccountHold.NextTry): a reset that can't be read counts as not known,
// one that passed is tried at once, and one more than a day away is tried
// every day.
func HoldFromSave(said savework.Stop, repo string, run SavedRun, provider func(id string) string, at time.Time) (AccountHold, bool) {
	if said.Reason != savework.Credits || run.Start == "" || run.Account == "" || !strings.EqualFold(said.StartID, run.Start) {
		return AccountHold{}, false
	}
	h := AccountHold{Account: strings.ToLower(run.Account), Repo: repo, Start: run.Start, Since: at, ResetsAt: said.ResetsAt}
	if run.Launcher != "" {
		h.Launchers = []string{run.Launcher}
	}
	return h.Scoped(provider), true
}

// HeldElsewhere says whether holds (of s's login) already has stop s (the
// same start) as a hold s mustn't add to: one of another scope (a final
// report that named its provider), so the stop makes one hold, not two, or
// one already freed, since a run of the account called in after that stop.
// A hold of the same scope still held is not one: MergeStop merges s into
// it.
func (s AccountHold) HeldElsewhere(holds []AccountHold) bool {
	for _, h := range holds {
		if s.Start == "" || !strings.EqualFold(h.Start, s.Start) || !strings.EqualFold(h.Account, s.Account) {
			continue
		}
		if h.Key() != s.Key() || h.Freed() {
			return true
		}
	}
	return false
}
