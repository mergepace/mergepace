package route

import (
	"strings"

	"github.com/mergepace/mergepace/internal/codehost"
)

// endedBranchesOf is the head branches (lower case) of the pull requests in
// recent that are merged or closed, from the read the snapshot already
// makes: no new read. A branch that is the default branch or a fork's is
// left out, as it names no task.
func endedBranchesOf(recent []codehost.Change) map[string]bool {
	var out map[string]bool
	for _, p := range recent {
		if p.Head == "" || p.FromFork || p.State == codehost.ChangeOpen {
			continue
		}
		if p.Merged.IsZero() && p.Closed.IsZero() && p.State != codehost.ChangeClosed && p.State != codehost.ChangeMerged {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[strings.ToLower(p.Head)] = true
	}
	return out
}

// taskPullEnded says whether the task key (lower case; one with no issue,
// named by its branch) did its work in a pull request that has merged or
// closed and has none open now (#1001): its reservation is then over, as
// a closed issue's is. An open pull request on its branch, or one that says
// it fixes it, means the work goes on, so it stays. No snapshot says no.
func taskPullEnded(snap *snapshot, key string) bool {
	if snap == nil || !snap.endedBranches[key] {
		return false
	}
	for _, f := range snap.inFlight {
		if f.PR == 0 {
			continue
		}
		if strings.EqualFold(f.Branch, key) || strings.EqualFold(f.holds, key) {
			return false
		}
		for _, fx := range f.fixes {
			if strings.EqualFold(fx, key) {
				return false
			}
		}
	}
	return true
}
