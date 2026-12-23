package route

import (
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/listcache"
)

// Follow-up issues nobody will take: the planner files "Follow-ups from
// #N" issues with no label, so no agent takes them (#482). The Router keeps
// the title, number and written time of those it sees in the lists of open
// issues it reads anyway (stateLookup, reservedTexts), so naming the old
// ones to a planner start costs no read of the git host.

// FollowUpTitle is how the planner titles an issue of follow-ups.
const FollowUpTitle = "Follow-ups from"

const (
	// FollowUpWaitsFor is how long a follow-up issue with no label waits
	// before the planner is told about it.
	FollowUpWaitsFor = 48 * time.Hour
	// MaxWaitingFollowUps is the most issues a planner start is given.
	MaxWaitingFollowUps = 10
	// followUpListFresh is how old the list an issue was seen in may be:
	// an older list names nothing, so a label added since is never missed
	// for long.
	followUpListFresh = 30 * time.Minute
	// maxFollowUpsKept caps what is kept for one repository.
	maxFollowUpsKept = 50
	// maxFollowUpRepos caps the repositories kept, evicted by owner.
	maxFollowUpRepos = 500
)

// WaitingFollowUp is one open follow-up issue with no label. Title is
// outside text.
type WaitingFollowUp struct {
	Number  int       `json:"number"`
	Title   string    `json:"title"`
	Created time.Time `json:"created"`
}

// followUpList is the unlabeled follow-up issues seen in one list of open
// issues, oldest first, and when that list was read.
type followUpList struct {
	at     time.Time
	issues []WaitingFollowUp
}

// followUpsIn picks the open, unlabeled follow-up issues out of issues,
// oldest first, at most maxFollowUpsKept. Pull requests are left out.
func followUpsIn(issues []github.Issue) []WaitingFollowUp {
	var out []WaitingFollowUp
	for _, is := range issues {
		if is.PullRequest != nil || len(is.Labels) > 0 || !strings.HasPrefix(is.Title, FollowUpTitle) {
			continue
		}
		out = append(out, WaitingFollowUp{Number: is.Number, Title: is.Title, Created: is.CreatedAt})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	if len(out) > maxFollowUpsKept {
		out = out[:maxFollowUpsKept]
	}
	return out
}

// rememberFollowUps keeps the follow-ups seen in a list of every open issue
// of repo key (lower case), read at at. The caller holds r.mu.
func (r *Router) rememberFollowUps(key string, issues []github.Issue, at time.Time) {
	if r.followUps == nil {
		r.followUps = listcache.NewLRU[string, followUpList](maxFollowUpRepos, maxFollowUpRepos, repoOwner)
	}
	r.followUps.Put(key, followUpList{at: at, issues: followUpsIn(issues)})
}

// WaitingFollowUps is repo's open follow-up issues with no label that were
// written more than FollowUpWaitsFor ago, oldest first, at most
// MaxWaitingFollowUps. It reads only what the router already holds: none
// when no list of open issues was read in the last half hour.
func (r *Router) WaitingFollowUps(repo string) []WaitingFollowUp {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.followUps == nil {
		return nil
	}
	l, ok := r.followUps.Get(strings.ToLower(repo))
	if !ok || now.Sub(l.at) >= followUpListFresh {
		return nil
	}
	var out []WaitingFollowUp
	for _, f := range l.issues {
		if now.Sub(f.Created) <= FollowUpWaitsFor {
			continue
		}
		out = append(out, f)
		if len(out) == MaxWaitingFollowUps {
			break
		}
	}
	return out
}
