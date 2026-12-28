package interrupted

import (
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/savework"
)

// HoldFromSave is the account hold a run's last save asks for
// (docs/design/resume/README.md, section 2; #1472): said is what the save's
// commit message says, start the run the saved branch was named for, account
// the login that run called in as, and at when the save was pushed. Only a
// save that names that start and says it stopped for credits asks for one. Its
// tries come as for any stop (AccountHold.NextTry): a reset that can't be read
// counts as not known, one that passed is tried at once, and one more than a
// day away is tried every day.
func HoldFromSave(said savework.Stop, repo, start, account string, at time.Time) (AccountHold, bool) {
	if said.Reason != savework.Credits || start == "" || account == "" || !strings.EqualFold(said.StartID, start) {
		return AccountHold{}, false
	}
	return AccountHold{Account: strings.ToLower(account), Repo: repo, Start: start, Since: at, ResetsAt: said.ResetsAt}, true
}
