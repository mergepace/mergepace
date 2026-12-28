package web

// Trusted CI statuses on the Merging page (#5884, #5888; design
// docs/design/projects/README.md, "Trusted CI statuses"). One fold under
// Merge safety lists the repository's ci.trusted_statuses pairs: a commit
// status name and the account that posts it, whose success counts even
// when that account made commits in the pull request. An admin adds or
// removes a pair; adding one is looser, so its "Looser:" line is shown
// first and nothing is saved until the yes button. The fold saves at the
// repository's level through the code the settings API uses
// (checkLevelChange, then commitLevelChange), so the page and PUT
// /api/v1/levels/settings/ci.trusted_statuses can't drift: the admin
// asked fresh, locks from above, the version read and the "Looser:" lines
// are the API's. Drawn from saved settings only: opening the page asks
// the code host for nothing.

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/looser"
)

// ciStatusesPost is POST /r/{owner}/{name}/rules/ci-statuses.
const ciStatusesPost = "rules/ci-statuses"

// ciStatusesJump is the fold's id: an address that ends with it opens it.
const ciStatusesJump = "ci-statuses"

// The fold's actions (field act).
const (
	ciActAdd    = "add"
	ciActRemove = "remove"
)

// Texts of the fold.
const (
	ciOnlyAdmins  = "Only the repository's admins can change which CI statuses are trusted."
	ciNoLevels    = "Trusted CI statuses need settings saved at levels, which this server doesn't have on yet. Whoever runs it sets that up."
	ciUnreadText  = "Nothing was saved: the trusted CI statuses can't be read right now. Try again in a minute."
	ciStaleText   = "Nothing was saved: the trusted CI statuses changed while you were looking. The list now shows what is in force; choose again."
	ciNoneText    = "None: a green status from someone who made commits in the pull request never counts."
	ciWhatItDoes  = "Normally Mergepace ignores a green status from anyone who wrote or committed in the pull request, your agents' accounts too, so an agent can't mark its own work as passed. If your CI posts its status with the same account your agents use (for example a self-hosted CI that posts with your token), add that status here. Only the listed status and account count; every other status from a commit author is still ignored."
	ciNameMissing = "Nothing was saved: type the status name your CI posts, such as ci."
	ciByMissing   = "Nothing was saved: type the account that posts the status."
	ciLookupDown  = "Nothing was saved: the account couldn't be looked up on the code host right now. Try again in a minute."
)

// statusAccount is the ID of the account by that posts a trusted status, or why
// (with its code) nothing can be saved for it.
func statusAccount(ctx context.Context, s *Server, by string) (id int64, why string, code int) {
	err := errors.New("no code host")
	if s.GitHub != nil {
		id, err = s.GitHub.UserID(ctx, by)
	}
	switch {
	case errors.Is(err, github.ErrNoSuchAccount):
		return 0, "Nothing was saved: there's no account " + by + ". Type the account that posts the status.", http.StatusUnprocessableEntity
	case err != nil:
		return 0, ciLookupDown, http.StatusServiceUnavailable
	}
	return id, "", 0
}

// ciPair is one trusted status as the fold shows it.
type ciPair struct {
	Name, By string
	ByID     int64
	// Text is "ci by octo-ci".
	Text string
}

// ciAsk is the "Looser:" question of an added pair: the yes button saves the same
// pair; Keep leaves the list as it is.
type ciAsk struct {
	Lines    []string
	Name, By string
	// Key is what the yes button sends back to confirm exactly these lines.
	Key string
}

// ciResult is what a post just left: the Saved line, a question, a
// problem, or a list that changed meanwhile.
type ciResult struct {
	Saved bool
	// What is "Added ci by octo-ci" or "Removed ci by octo-ci".
	What    string
	Ask     *ciAsk
	Problem string
	Stale   bool
	// Unchanged: it was already that way.
	Unchanged bool
	// Name and By are the fields as they were sent, kept on a problem.
	Name, By string
}

// ciStatusesView is the Trusted CI statuses fold.
type ciStatusesView struct {
	Repo string
	// Summary is the fold's always-visible hint, beside its title "Trusted
	// CI statuses": "none", "not available" or "ci by octo-ci".
	Summary string
	Pairs   []ciPair
	// Own: the list in force is this repository's own (Remove shows).
	Own     bool
	CanEdit bool
	// Locked is "Locked by organization acme. …": no form. Note is
	// another reason there is no form.
	Locked, Note string
	Marker       levelMarker
	Version      int64
	Open         bool
	Res          *ciResult
	// Name and By prefill the add form (after a problem).
	Name, By string
	// What is the fold's one explaining paragraph; Empty is the line of
	// an empty list.
	What, Empty string
}

// ciStatusesOf is the list a resolved ci.trusted_statuses holds: one
// that isn't a usable list trusts no status (fail closed).
func ciStatusesOf(v any) []config.TrustedStatus {
	l, _ := v.([]config.TrustedStatus)
	return config.TrustedStatusesIn(l)
}

// SavedUI is "Added ci by octo-ci", nil when nothing was saved.
func (v *ciStatusesView) SavedUI() *uiSaved {
	if v.Res == nil || !v.Res.Saved || v.Res.Unchanged {
		return nil
	}
	return &uiSaved{What: v.Res.What}
}

// NoticeUI is what the fold says when nothing was saved.
func (v *ciStatusesView) NoticeUI() *uiNotice {
	r := v.Res
	switch {
	case r == nil:
		return nil
	case r.Saved && r.Unchanged:
		return &uiNotice{Text: "Nothing changed: it was already that way."}
	case r.Stale:
		return &uiNotice{Tone: toneWarn, Text: ciStaleText}
	case r.Problem != "":
		return &uiNotice{Tone: toneBad, Text: r.Problem}
	}
	return nil
}

// LooserUI is the question before an added pair: its "Looser:" lines,
// then the yes button and Keep the list as it is.
func (v *ciStatusesView) LooserUI() *uiLooser {
	if v.Res == nil || v.Res.Ask == nil {
		return nil
	}
	a := v.Res.Ask
	post := "/r/" + v.Repo + "/" + ciStatusesPost
	return (&uiLooser{ID: "ci-statuses-looser", Lines: a.Lines,
		Use: &uiAction{Post: post, Primary: true, Target: "#" + rulesBodyID, Fields: []uiField{
			{Name: "v", Value: strconv.FormatInt(v.Version, 10)}, {Name: "act", Value: ciActAdd}, {Name: "name", Value: a.Name}, {Name: "by", Value: a.By}, {Name: "confirm", Value: a.Key}}},
		Keep: &uiAction{Href: "/r/" + v.Repo + "/rules#" + ciStatusesJump}}).In(looser.Of("ci.trusted_statuses"))
}
