package route

import (
	"errors"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
)

// ran is a run of workflow name created at that ended as word says.
func ran(name, word string, at time.Time) codehost.Run {
	return ended(codehost.Run{Name: name, Created: at}, word)
}

// rerunCalls counts the runs a fake host was asked to run again, and gives
// result for each.
type rerunCalls struct {
	mu     sync.Mutex
	calls  []int64
	result codehost.RerunResult
}

func (f *rerunCalls) ask(runID string) (codehost.RerunResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, runNumber(runID))
	if f.result == codehost.RerunStarted {
		return f.result, nil
	}
	return f.result, errors.New("refused")
}

func (f *rerunCalls) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// ended is r once it ended as word says (a saved run's conclusion).
func ended(r codehost.Run, word string) codehost.Run {
	as := savedRuns([]savedRun{{Conclusion: word}})[0]
	r.Result, r.Failure = as.Result, as.Failure
	return r
}

// neutral is pulls as the router gives them.
func neutral(pulls []github.PullRequest) []codehost.Change {
	out, _ := github.NeutralPulls(pulls, nil)
	return out
}

// neutralOf is one pull request as a delivery carries it.
func neutralOf(p github.PullRequest) *codehost.Change {
	c := p.Neutral()
	return &c
}
