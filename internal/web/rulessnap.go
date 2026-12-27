package web

import (
	"context"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/mergerule"
)

// The Rules page on the shared page snapshot (#6220, #6045). What needs the
// git host (the open pull requests and what the rules mean for each, from
// their CI and reviews) is saved per repository as page "rules"
// (page_snaps). A plain visit gets the last saved list at once, "Updated 3
// minutes ago · updating", and one read at a time per repository brings it
// up to date behind it; the page asks again by itself and swaps the new
// list in. A visit or an event starts a read, never a timer. With nothing
// saved the page answers as it always did ("Updating the rest from …").
//
// The list is kept with the rules it was decided under and is shown only
// while those are still the rules in force: a saved rule that changed since
// leaves it unused (fail closed). Saving a rule, Undo and every other
// action never use it: they read fresh.
const (
	rulesFresh    = 2 * time.Minute
	rulesMaxAge   = 10 * time.Minute
	rulesSnapWait = 60 * time.Second
	rulesCoalesce = 15 * time.Second
)

// rulesPageFacts is one repository's saved Rules facts.
type rulesPageFacts struct {
	// Policy is the rules the list was decided under (saved rules with the
	// found entries joined in, as the page decides).
	Policy mergerule.Policy
	// PRs is the list for those rules ("Show all" off).
	PRs rulesPRList
}

// rulesSnap is the Rules page's snapshot.
var rulesSnap = &snapPage[rulesPageFacts]{
	page:     "rules",
	job:      "rules-facts",
	fresh:    rulesFresh,
	maxAge:   rulesMaxAge,
	timeout:  rulesSnapWait,
	coalesce: rulesCoalesce,
	cache:    func(s *Server) *snapCache[rulesPageFacts] { return &s.rulesSnapFacts },
	read:     readRulesFacts,
	// A list that couldn't be read would replace a good one.
	keep:   func(d rulesPageFacts) bool { return !d.PRs.Err },
	encode: encodeRulesFacts,
	decode: decodeRulesFacts,
}

// readRulesFacts reads repo's open pull requests as the page lists them
// under the saved rules. A rule set that can't be read is unreadable.
func readRulesFacts(s *Server, ctx context.Context, repo string) (rulesPageFacts, bool) {
	saved, err := s.policyChecked(ctx, repo)
	if err != nil {
		return rulesPageFacts{}, true
	}
	policy := s.policyWithFound(ctx, repo, saved)
	l := s.rulesPRs(ctx, repo, policy, false, false)
	if l == nil {
		return rulesPageFacts{}, true
	}
	l.CanFollow, l.Followed = false, nil // each viewer's own
	return rulesPageFacts{Policy: policy, PRs: *l}, false
}

// WaitRulesReads waits for the reads of the Rules facts in flight (tests).
func (s *Server) WaitRulesReads() { s.rulesSnapFacts.WG.Wait() }

// rulesFactsGob encodes and decodes the saved data (snapGob).
var rulesFactsGob = newSnapGob[rulesPageFacts]()

var (
	encodeRulesFacts = rulesFactsGob.encode
	decodeRulesFacts = rulesFactsGob.decode
)

// asSaveAnswer is r marked as the answer to a save of a setting
// (afterSaveAnswer); other actions, such as marking a check not run, show
// what they changed from a fresh read.
func asSaveAnswer(r *http.Request) *http.Request {
	if fresh, _ := r.Context().Value(rulesFreshKey{}).(bool); fresh {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), rulesPressKey{}, true))
}

// afterSaveAnswer says r is the answer to a save of a setting: the
// "Set for you" controls (renderSet), or the Rules page a save's redirect
// is read as (rulesBodyWriter).
func afterSaveAnswer(r *http.Request) bool {
	pressed, _ := r.Context().Value(rulesPressKey{}).(bool)
	return pressed
}

// rulesPressKey marks the Rules page a save's answer is drawn as.
type rulesPressKey struct{}

// rulesFreshKey marks an action whose answer shows the list of pull
// requests as it just changed it, so it is read again, not kept.
type rulesFreshKey struct{}

// freshListAnswer is r marked so a Rules answer reads the list again.
func freshListAnswer(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), rulesFreshKey{}, true))
}
