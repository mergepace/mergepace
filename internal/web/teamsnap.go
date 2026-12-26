package web

import (
	"context"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
)

// The Agents page on the shared page snapshot (#6219, #6045). The agents and
// launchers it lists come from saved rows. Two facts ask the git host:
// "Needs you" (the agent plan, from the router's read of the repository)
// and how many people can approve (for the recommended team). They are
// saved per repository as page "team" (page_snaps), so a visit shows the
// saved facts at once, "Updated 3 minutes ago · updating", and one read at
// a time per repository brings them up to date behind it; the needs part
// swaps the new plan in. A visit or an event starts a read, never a timer.
// Saving the team and every other action never use it: they decide from
// fresh data.
const (
	teamFresh    = 5 * time.Minute
	teamMaxAge   = 15 * time.Minute
	teamTimeout  = 30 * time.Second
	teamCoalesce = 15 * time.Second
)

// teamPageFacts are the git-host facts of one repository's Agents page.
type teamPageFacts struct {
	// Plan is "What this repository needs"; PlanOK is false when the
	// router couldn't make one.
	Plan   agentplan.Plan
	PlanOK bool
	// Logins are the people who can approve (reviewer accounts left out)
	// when the git host answered (Known), read with Reviewers: a visit
	// whose settings name other reviewers doesn't use them.
	Logins    []string
	Reviewers []string
	Known     bool
}

// teamSnap is the Agents page's snapshot.
var teamSnap = &snapPage[teamPageFacts]{
	page:     "team",
	job:      "team-facts",
	fresh:    teamFresh,
	maxAge:   teamMaxAge,
	timeout:  teamTimeout,
	coalesce: teamCoalesce,
	cache:    func(s *Server) *snapCache[teamPageFacts] { return &s.teamFacts },
	read:     readTeamFacts,
	// A read that made no plan would replace a good one.
	keep:   func(d teamPageFacts) bool { return d.PlanOK },
	encode: encodeTeamFacts,
	decode: decodeTeamFacts,
}

// readTeamFacts reads repo's facts from the router and the git host.
func readTeamFacts(s *Server, ctx context.Context, repo string) (teamPageFacts, bool) {
	if s.readTeamFactsFn != nil {
		return s.readTeamFactsFn(ctx, repo)
	}
	var f teamPageFacts
	if s.Router == nil {
		return f, false
	}
	// A wait above 0 reads fresh, up to the read's own limit.
	f.Plan, f.PlanOK, _ = s.agentsPlan(ctx, repo, teamTimeout)
	if cfg, err := s.Router.ConfigOf(repo); err == nil {
		f.Reviewers = cfg.Merge.Reviewers
		f.Logins, f.Known = s.approverLogins(ctx, repo, f.Reviewers)
	}
	return f, false
}

type teamFactsKey struct{}

// teamFactsOf is the saved facts a Team visit's page is drawn from (set by
// teamFactsFor); nil for anything else: an action, a refresh.
func teamFactsOf(ctx context.Context) *teamFactsView {
	v, _ := ctx.Value(teamFactsKey{}).(*teamFactsView)
	return v
}

// teamFactsView is the facts for one visit: Has is false on a first visit
// (nothing saved yet: the page shows a placeholder and asks for the plan).
type teamFactsView struct {
	teamPageFacts
	Has      bool
	Updating bool // a read runs behind the facts shown (they need a refresh)
}

// teamFactsFor is repo's facts for a visit on r: the last read at once,
// however old, never waiting for the git host. updated says how old they
// are ("… 3 minutes ago · updating") for facts a minute old or more.
func (s *Server) teamFactsFor(r *http.Request, repo string) (v *teamFactsView, updated string) {
	res, has := teamSnap.entryFor(s, r, repo)
	if !has {
		return &teamFactsView{}, ""
	}
	v = &teamFactsView{teamPageFacts: res.d, Has: true, Updating: res.updating || res.age >= teamFresh}
	if res.age < time.Minute || !res.saved && !res.updating {
		return v, ""
	}
	updated = "What it needs is from " + agoText(res.age)
	if res.updating {
		updated += " · updating"
	}
	return v, updated
}

// teamApprovers is how many people can approve besides whoever opens a
// pull request (approversForRules), for the recommended team. On a visit
// drawn from saved facts the git host is not asked: the saved list counts
// while its reviewers are the ones in force, else the count the kept
// state holds (withKeptHost).
func (s *Server) teamApprovers(ctx context.Context, repo string, reviewers []string) (n int, ok bool) {
	v := teamFactsOf(ctx)
	if v == nil {
		return s.approversForRules(ctx, repo, reviewers)
	}
	if v.Has && v.Known && sameFold(v.Reviewers, reviewers) {
		return max(len(v.Logins)-1, 0), true
	}
	return s.approversForRules(withKeptHost(ctx), repo, reviewers)
}

// WaitTeamReads waits for the reads of the Team's facts in flight (tests).
func (s *Server) WaitTeamReads() { s.teamFacts.WG.Wait() }

// teamFactsGob encodes and decodes the saved data (snapGob).
var teamFactsGob = newSnapGob[teamPageFacts]()

var (
	encodeTeamFacts = teamFactsGob.encode
	decodeTeamFacts = teamFactsGob.decode
)
