package web

import (
	"bytes"
	"context"
	"encoding/gob"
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

type rulesSnapKey struct{}

// rulesSnapOf is the saved facts a Rules visit's page is drawn from (set
// by rulesFromSavedWith); nil for anything else: an action, a fresh build.
func rulesSnapOf(ctx context.Context) *rulesSnapView {
	v, _ := ctx.Value(rulesSnapKey{}).(*rulesSnapView)
	return v
}

// rulesSnapView is the facts for one visit. Has is false when nothing is
// saved yet; Updating says a read runs behind the facts shown, and Updated
// is the line saying how old they are ("" for a minute or less).
type rulesSnapView struct {
	rulesPageFacts
	Has      bool
	Updating bool
	Updated  string
}

// rulesSnapFor is repo's facts for a visit on r: the last read at once,
// however old, never waiting for the git host.
func (s *Server) rulesSnapFor(r *http.Request, repo string) *rulesSnapView {
	res, has := rulesSnap.entryFor(s, r, repo)
	if !has || res.unreadable {
		return &rulesSnapView{}
	}
	if !res.saved && res.age < time.Minute {
		// This copy's own build from moments ago: the page builds as always
		// (it is quick, its reads are kept). Data a copy found saved (a new
		// copy, a deploy, a restart) answers at once, and so does its own
		// after a pause: its reads are due again, so a build isn't quick.
		return &rulesSnapView{}
	}
	// This copy's own always asks for the build that would have been waited
	// for, so what is shown is never the last word.
	v := &rulesSnapView{rulesPageFacts: res.d, Has: true, Updating: res.updating || !res.saved}
	if res.age >= time.Minute {
		v.Updated = "Updated " + agoText(res.age)
		if v.Updating {
			v.Updated += " · updating"
		}
	}
	return v
}

// plainRulesLoad says r is the Rules page's plain load or its own refresh
// (the body alone): the only visits the saved list answers. A save, "Show
// all" or a link naming a part reads fresh.
func plainRulesLoad(r *http.Request) bool {
	if r.Method != http.MethodGet || !onlyRefresh(r) {
		return false
	}
	t := r.Header.Get("HX-Target")
	return t == "" || t == rulesBodyID
}

// rulesSavedPRs is the list a page drawn from kept state shows: the saved
// one, when it was decided under the rules shown (policy). "" for the line
// and a nil list otherwise: the page says it is reading them.
func (s *Server) rulesSavedPRs(ctx context.Context, repo string, policy mergerule.Policy) (*rulesPRList, string) {
	v := rulesSnapOf(ctx)
	if v == nil || !v.Has {
		return nil, ""
	}
	if !samePolicy(v.Policy, policy) {
		rulesSnap.stale(s, repo) // the rules changed since: read again
		return nil, ""
	}
	l := v.PRs
	return &l, v.Updated
}

// samePolicy says whether a and b are the same rules, as saved: compared
// as their saved bytes, so an empty list and none are the same.
func samePolicy(a, b mergerule.Policy) bool {
	var x, y bytes.Buffer
	if gob.NewEncoder(&x).Encode(a) != nil || gob.NewEncoder(&y).Encode(b) != nil {
		return false
	}
	return bytes.Equal(x.Bytes(), y.Bytes())
}

// WaitRulesReads waits for the reads of the Rules facts in flight (tests).
func (s *Server) WaitRulesReads() { s.rulesSnapFacts.WG.Wait() }

// rulesFactsGob encodes and decodes the saved data (snapGob).
var rulesFactsGob = newSnapGob[rulesPageFacts]()

var (
	encodeRulesFacts = rulesFactsGob.encode
	decodeRulesFacts = rulesFactsGob.decode
)

// rulesSnapPut keeps the list a plain load of the page built as repo's
// saved facts, decided under policy.
func (s *Server) rulesSnapPut(repo string, policy mergerule.Policy, l *rulesPRList) {
	c := *l
	c.CanFollow, c.Followed = false, nil // each viewer's own
	rulesSnap.put(s, repo, rulesPageFacts{Policy: policy, PRs: c})
}

// rulesPressAnswer says r is a save's answer drawn as the Rules page: a
// post that sent no unsaved rule lines (not a preview, not "Show all"). It
// answers from the saved list instead of reading the code host again
// (#846).
func rulesPressAnswer(r *http.Request, mf *mergeForm) bool {
	return !mf.Dirty && mf.Problem == "" && afterSaveAnswer(r) && r.PostFormValue("all") != "1"
}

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

// rulesAfterPress is the list a save's answer shows: the one kept when it
// was decided under policy (the rules shown), with how old it is. With
// none kept, or kept for other rules, the list is nil and a read starts
// behind the answer. again is where the page asks for the new list while
// one is being read, as a visit does.
func rulesAfterPress(s *Server, r *http.Request, repo string, policy mergerule.Policy) (l *rulesPRList, updated, again string) {
	// The new page says what was saved too, with its Undo (#1132).
	q := r.URL.Query()
	q.Set("refreshed", "1")
	again = repoPath(repo) + "/rules?" + q.Encode()
	res, has := rulesSnap.entryFor(s, r, repo)
	if !has || res.unreadable || !samePolicy(res.d.Policy, policy) {
		rulesSnap.stale(s, repo) // the rules changed, or nothing is kept: read again
		return nil, "", again
	}
	c := res.d.PRs
	if res.age >= time.Minute {
		updated = "Updated " + agoText(res.age)
		if res.updating {
			updated += " · updating"
		}
	}
	if !res.updating {
		again = ""
	}
	return &c, updated, again
}

// rulesFreshKey marks an action whose answer shows the list of pull
// requests as it just changed it, so it is read again, not kept.
type rulesFreshKey struct{}

// freshListAnswer is r marked so a Rules answer reads the list again.
func freshListAnswer(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), rulesFreshKey{}, true))
}
