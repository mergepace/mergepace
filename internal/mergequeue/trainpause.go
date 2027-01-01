package mergequeue

import (
	"fmt"
	"strings"
)

// Pause is why a repository's trains are paused (#418): Checks, required on
// the base branch, never ran on train number Train, so it ended without
// landing. Base is the commit it was made from, moved along by pushes that
// changed no CI file.
type Pause struct {
	Train  int
	Checks []string
	Base   string
}

// Lifted says whether trains may run again: whether CI runs on train
// branches is known at another commit than Base (ciAt; "" when it isn't
// known), as after a push that may have changed the CI files, or the base
// branch requires none of the checks any more (still; nil when it can't be
// asked). What isn't known lifts nothing.
func (p Pause) Lifted(ciAt string, still func() (bool, error)) bool {
	if len(p.Checks) == 0 || (ciAt != "" && ciAt != p.Base) {
		return true
	}
	if still == nil {
		return false
	}
	required, err := still()
	return err == nil && !required
}

// Why is the pause in words, for the pull requests it holds from a train.
func (p Pause) Why() string {
	quoted := make([]string, 0, len(p.Checks))
	for _, c := range p.Checks {
		quoted = append(quoted, "“"+c+"”")
	}
	what, it := "The required check "+strings.Join(quoted, ""), "it"
	if n := len(quoted); n > 1 {
		what, it = "The required checks "+strings.Join(quoted[:n-1], ", ")+" and "+quoted[n-1], "them"
	}
	return fmt.Sprintf("%s never ran when changes were tested together (group #%d), so that test ended and pull requests merge one by one. To test changes together again, run %s on pushes to %s** too, or stop requiring %s.",
		what, p.Train, it, TrainPrefix, it)
}
