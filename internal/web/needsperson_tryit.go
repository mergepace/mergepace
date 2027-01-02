package web

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/web/reviewkindsui"
	"github.com/mergepace/mergepace/internal/wording"
)

// Try the app's rows in Needs you (docs/design/kinds/tryit.md, "When it
// can't try"; #1524), from what is saved only:
//   - a pull request a needed Try the app holds because it couldn't start
//     the app: why, with the buttons every needed kind has (connect an
//     agent, or approve as a person);
//   - after CouldntRow pull requests in a row it couldn't try, one row for
//     the repository. The kind never turns itself off.

// couldntTryNeed is, on a pull request's row, the needed kinds that hold
// its head because their reviewer couldn't try it, and the newest reason.
// Why is the run's own words: outside text, shown quoted.
type couldntTryNeed struct {
	Kinds []string
	Head  string
	Why   string
}

// couldntTryNeedOf is ans's couldntTryNeed, or nil: only when needed kinds
// hold its head (kindsHeld, readable) and each of them that waits couldn't
// try that head. A kind that asked for changes, or waits for its first
// review, is the other rows' to say.
func couldntTryNeedOf(ans mergeAnswer) *couldntTryNeed {
	if !ans.kindsHeld || ans.kindsUnread {
		return nil
	}
	waiting := approvals.Waiting(ans.kindLines)
	if len(waiting) == 0 {
		return nil
	}
	n := &couldntTryNeed{Head: ans.Head}
	var newest time.Time
	for _, k := range waiting {
		r, ok := couldntTryOf(ans.kindAsks, k)
		if !ok {
			return nil
		}
		n.Kinds = append(n.Kinds, strings.TrimSpace(k))
		if r.At.After(newest) {
			newest, n.Why = r.At, r.Findings
		}
	}
	return n
}

// couldntTryRow is p's Needs you row, r being its usual one, while a
// needed kind couldn't try it (p.CouldntTry): connect an agent that can
// start the app, or approve it as a person.
func (d liveData) couldntTryRow(p overviewPull, r uiRow) uiRow {
	n := p.CouldntTry
	kinds := wording.AndList(n.Kinds)
	r.Title = "Get the " + kinds + " " + wording.Plural(len(n.Kinds), "review", "reviews") + " of"
	r.Line = "It couldn't start the app on " + short(n.Head) + ", so this pull request waits."
	r.Details = []string{"Why, as the agent said it: " + message.Quote(n.Why, 300),
		"Connect an agent that can run a program (and open a browser, when the app has pages), or approve it yourself on GitHub: a person's approval counts for the " + kinds + " review."}
	r.Action = needLink("Connect an agent", addFor(d.Repo, launcher.RoleReviewer))
	r.Also = []*uiAction{{Label: "Approve on GitHub ↗", Href: p.Link}}
	return r
}

// couldntTryStreak is the repository's row after CouldntRow pull requests
// in a row Try the app couldn't try: those pull requests, newest first,
// and the newest one's reason (outside text).
type couldntTryStreak struct {
	PRs []int
	Why string
}

// couldntTryWindow is how far back the Try the app starts are read for the
// row.
const couldntTryWindow = 14 * 24 * time.Hour

// couldntTryStreakFor reads repo's Try the app starts of the last
// couldntTryWindow, newest first, and for at most CouldntRow+1 pull
// requests what was saved for them, only while Try the app is on: nil unless its newest CouldntRow pull
// requests are each one it couldn't try. Anything that can't be read shows
// no row.
func couldntTryStreakFor(ctx context.Context, s *Server, repo string) *couldntTryStreak {
	if s.Launch.Store == nil || s.Approvals == nil {
		return nil
	}
	kinds, err := kindReadsOf(ctx, s, repo).kinds(repo)
	if err != nil || !slices.ContainsFunc(kinds, func(k reviewkinds.Kind) bool { return reviewkinds.IsTryIt(k.Name) }) {
		return nil // off: nothing read
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, s.Now().Add(-couldntTryWindow))
	if err != nil {
		return nil
	}
	slices.SortStableFunc(starts, func(a, b launcher.Start) int { return b.At.Compare(a.At) }) // newest first
	var tries []reviewkinds.Tried
	for _, st := range starts {
		if st.Role == launcher.RoleReviewer && reviewkinds.IsTryIt(st.Kind) && st.PR > 0 {
			tries = append(tries, reviewkinds.Tried{PR: st.PR, Head: st.Head})
		}
	}
	var why string
	prs := reviewkinds.CouldntInARow(tries, func(pr int, head string) bool {
		asks, err := s.Approvals.Requests(ctx, repo, pr)
		if err != nil {
			return false
		}
		r, ok := approvals.NewestCouldntTry(asks, reviewkinds.TryItName)
		if ok && why == "" {
			why = r.Findings
		}
		return ok && strings.EqualFold(r.SHA, head)
	})
	if len(prs) < reviewkinds.CouldntRow {
		return nil
	}
	return &couldntTryStreak{PRs: prs, Why: why}
}

// couldntTryStreakRow is the repository's row for n: it says so, and opens
// Try the app's panel. It holds nothing of its own: each pull request it
// holds has its own row.
func (d liveData) couldntTryStreakRow(n couldntTryStreak) uiRow {
	refs := make([]string, len(n.PRs))
	for i, pr := range n.PRs {
		refs[i] = "#" + strconv.Itoa(pr)
	}
	return uiRow{Title: "Help " + reviewkinds.TryItName + " start your app", Pill: &uiPill{Text: "Check", Tone: toneWarn},
		Line: "It couldn't start it on the last " + strconv.Itoa(len(n.PRs)) + " pull requests: " + wording.AndList(refs) + ".",
		Details: []string{"Why, the last time, as the agent said it: " + message.Quote(n.Why, 300),
			"Check the “" + reviewkinds.StartHeading + "” steps in " + reviewkinds.GuideFile + " on the default branch, and that the reviewer's connection can run a program. It keeps trying each new pull request; it never turns itself off."},
		Action: needLink("Open "+reviewkinds.TryItName, agentsAt(d.Repo, reviewkindsui.ID(reviewkinds.TryItName)))}
}
