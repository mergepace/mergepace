package stats

import (
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/events"
)

// AgentDay is one agent's numbers in one repository for one UTC day (design,
// "Per agent"): the stats_daily row with agent set. Agents are grouped by
// their stable name (agentname.Stable), so builder-a-s-7f3c and
// builder-a-s-91d2 are one row.
//
// A pull request nobody asked Mergepace about has no agent name. It is
// counted apart, under the account that opened it, with Account true
// ("Not through Mergepace"); only PRs, Merged, ChangesAsked and TimeToMerge
// are filled on such a row. Names and accounts are never mixed.
type AgentDay struct {
	Repo    string
	Agent   string // the stable agent name, or the account when Account is true
	Account bool
	Date    time.Time // 00:00 UTC
	// TasksTaken counts claim_granted events on the day, not counting
	// takeovers; TasksGivenBack the claims given back with no pull request.
	TasksTaken, TasksGivenBack int
	// PRs counts the agent's pull requests by the day they opened, Merged
	// those that merged by the day they merged.
	PRs, Merged int
	// ChangesAsked is the changes_asked parts of the pull requests that
	// merged on the day (the average per merged pull request is
	// ChangesAsked over Merged). TimeToMerge counts those pull requests by
	// pr_opened to pr_merged.
	ChangesAsked int
	TimeToMerge  Histogram
	// Reviews counts the approved events the agent made through Mergepace.
	Reviews int
}

// HostReviewDay is one account's reviews made on the code host on one UTC
// day (review events). They never go into an agent's row ("Reviews on the
// code host: <account> N approved, M changes asked").
type HostReviewDay struct {
	Repo                   string
	Account                string // lower case
	Date                   time.Time
	Approved, ChangesAsked int
}

// attribute says who built the pull request opened at event index opened
// (ix.evs): the agent that last held a claim on its task up to then;
// otherwise the first agent name that asked can_merge about it and didn't
// approve it (a reviewer asks too). Both are stable names. Without either, agent is "" and account is who opened it.
func (ix *index) attribute(repo string, pr int, task string, opened int) (agent, account string) {
	if task != "" {
		for _, j := range ix.byTask[taskOf(repo, task)] {
			if j > opened {
				break
			}
			if e := ix.evs[j]; e.Kind == events.ClaimGranted && strings.TrimSpace(e.Agent) != "" {
				agent = agentname.Stable(e.Agent)
			}
		}
		if agent != "" {
			return agent, ""
		}
	}
	about := ix.byPull[pullKey{strings.ToLower(repo), pr}]
	approved := map[string]bool{}
	for _, j := range about {
		if e := ix.evs[j]; e.Kind == events.Approved {
			approved[agentname.Stable(e.Agent)] = true
		}
	}
	for _, j := range about {
		if e := ix.evs[j]; e.Kind == events.CanMerge && strings.TrimSpace(e.Agent) != "" && !approved[agentname.Stable(e.Agent)] {
			return agentname.Stable(e.Agent), ""
		}
	}
	return "", strings.ToLower(strings.TrimSpace(ix.evs[opened].Agent))
}

// reviewApproved is the verdict word of an approving review event.
const reviewApproved = "approved"

type agentKey struct {
	repo, agent string
	account     bool
	date        time.Time
}

// Agents adds up each agent's numbers per repository and UTC day, as of
// now. pulls come from Pulls over the same evs and now (Pull.Agent and
// Pull.Account say who built each). Tasks taken and given back follow the
// rules of AddTaskCounts, by the agent named on the claim_granted. Events
// after now are ignored. The result is sorted by repository (ignoring
// case), day, then agent; a day is listed when anything was counted on it.
func Agents(evs []Event, pulls []Pull, now time.Time, stops ...events.StopPeriod) []AgentDay {
	ix := newIndex(sortedUpTo(evs, now))
	rows := map[agentKey]*AgentDay{}
	names := map[string]string{}
	get := func(repo, agent string, account bool, at time.Time) *AgentDay {
		low := strings.ToLower(repo)
		if _, ok := names[low]; !ok {
			names[low] = repo
		}
		k := agentKey{low, agent, account, dayOf(at)}
		d := rows[k]
		if d == nil {
			d = &AgentDay{Repo: names[low], Agent: agent, Account: account, Date: k.date}
			rows[k] = d
		}
		return d
	}
	for _, p := range pulls {
		name, account := p.Agent, false
		if name == "" {
			if p.Account == "" {
				continue
			}
			name, account = p.Account, true
		}
		if !p.Opened.IsZero() {
			get(p.Repo, name, account, p.Opened).PRs++
		}
		if p.Outcome == OutcomeMerged && !p.Ended.IsZero() {
			d := get(p.Repo, name, account, p.Ended)
			d.Merged++
			d.ChangesAsked += p.ChangesAsked
			if !p.Opened.IsZero() {
				d.TimeToMerge.Add(events.Unstopped(stops, p.Opened, p.Ended))
			}
		}
	}
	for _, idx := range ix.byTask {
		grant, who := -1, ""
		for _, j := range idx {
			e := ix.evs[j]
			switch e.Kind {
			case events.ClaimGranted:
				who = agentname.Stable(e.Agent)
				if who != "" && !isTakeoverGrant(e) {
					get(e.Repo, who, false, e.At).TasksTaken++
				}
				grant = j
			case events.ClaimReleased:
				if grant >= 0 && who != "" && !isTakeoverRelease(e) && !ix.handedOff(idx, grant, j) {
					get(e.Repo, who, false, e.At).TasksGivenBack++
				}
				grant = -1
			case events.ClaimExpired, events.ClaimDone:
				grant = -1
			}
		}
	}
	for _, e := range ix.evs {
		if e.Kind == events.Approved && strings.TrimSpace(e.Agent) != "" {
			get(e.Repo, agentname.Stable(e.Agent), false, e.At).Reviews++
		}
	}
	out := make([]AgentDay, 0, len(rows))
	for _, d := range rows {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, y := strings.ToLower(a.Repo), strings.ToLower(b.Repo); x != y {
			return x < y
		}
		if !a.Date.Equal(b.Date) {
			return a.Date.Before(b.Date)
		}
		if a.Account != b.Account {
			return !a.Account
		}
		return a.Agent < b.Agent
	})
	return out
}

// HostReviews adds up the reviews made on the code host (review events) per
// repository, account and UTC day, as of now. Sorted by repository
// (ignoring case), day, then account. Each repository keeps the spelling of
// its first event, as in Agents.
func HostReviews(evs []Event, now time.Time) []HostReviewDay {
	rows := map[agentKey]*HostReviewDay{}
	names := map[string]string{}
	for _, e := range sortedUpTo(evs, now) {
		if e.Kind != Review {
			continue
		}
		acct := strings.ToLower(strings.TrimSpace(e.Agent))
		verdict, _, _ := strings.Cut(strings.TrimSpace(e.Detail), " ")
		if acct == "" || (verdict != reviewApproved && verdict != PhaseChangesAsked) {
			continue
		}
		low := strings.ToLower(e.Repo)
		if _, ok := names[low]; !ok {
			names[low] = e.Repo
		}
		k := agentKey{low, acct, true, dayOf(e.At)}
		d := rows[k]
		if d == nil {
			d = &HostReviewDay{Repo: names[low], Account: acct, Date: k.date}
			rows[k] = d
		}
		if verdict == reviewApproved {
			d.Approved++
		} else {
			d.ChangesAsked++
		}
	}
	out := make([]HostReviewDay, 0, len(rows))
	for _, d := range rows {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if x, y := strings.ToLower(a.Repo), strings.ToLower(b.Repo); x != y {
			return x < y
		}
		if !a.Date.Equal(b.Date) {
			return a.Date.Before(b.Date)
		}
		return a.Account < b.Account
	})
	return out
}
