package web

// Trusted CI statuses on the Merging page (#5884, #5888; design
// docs/design/projects/README.md, "Trusted CI statuses"). One fold under
// Merge safety lists the repository's ci.trusted_statuses pairs: a commit
// status name and the account that posts it, whose success counts even
// when that account made commits in the pull request. An admin adds or
// removes a pair; adding one is looser, so its "Looser:" line is shown
// first and nothing is saved until Use it. The fold saves at the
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
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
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

// ciAsk is the "Looser:" question of an added pair: Use it saves the same
// pair; Keep leaves the list as it is.
type ciAsk struct {
	Lines    []string
	Name, By string
	// Key is what Use it sends back to confirm exactly these lines.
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

// ciPairsText is the pairs in words: "ci by octo-ci, build by ci-bot".
func ciPairsText(list []config.TrustedStatus) string {
	parts := make([]string, 0, len(list))
	for _, t := range list {
		parts = append(parts, ciPairText(t))
	}
	return strings.Join(parts, ", ")
}

func ciPairText(t config.TrustedStatus) string { return t.Name + " by " + t.By }

// ciStatusesOf is the list a resolved ci.trusted_statuses holds: one
// that isn't a usable list trusts no status (fail closed).
func ciStatusesOf(v any) []config.TrustedStatus {
	l, _ := v.([]config.TrustedStatus)
	return config.TrustedStatusesIn(l)
}

// ciStatusesViewFor builds the fold, with res what a post just left (nil
// when the page is only shown).
func (s *Server) ciStatusesViewFor(r *http.Request, repo string, res *ciResult) *ciStatusesView {
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	v := &ciStatusesView{Repo: repo, Res: res, What: ciWhatItDoes, Empty: ciNoneText}
	if v.Res == nil {
		v.Res = &ciResult{}
	}
	c := s.undoCall(ctx, r, repo)
	if c == nil {
		v.Summary, v.Note = "not available", ciNoLevels
		return v
	}
	eff, err := s.resolveCall(c)
	if err != nil {
		v.Summary, v.Note = "not available", "The trusted CI statuses can't be read right now. Reload in a minute."
		return v
	}
	v.Version = c.own.Version(levels.TrustedStatuses)
	got := eff.Get(levels.TrustedStatuses)
	list := ciStatusesOf(got.Value)
	for _, t := range list {
		v.Pairs = append(v.Pairs, ciPair{Name: t.Name, By: t.By, ByID: t.ByID, Text: ciPairText(t)})
	}
	v.Own = c.own.Level.Settings[levels.TrustedStatuses].IsSet()
	if len(list) == 0 {
		v.Summary = "none"
	} else {
		v.Summary = ciPairsText(list)
	}
	v.CanEdit = s.canEdit(ctx, r, repo) && s.settingsReady()
	if l := got.LockedBy; l != nil && levelRank(l.Kind) < levelRank(levels.Repo) {
		v.Marker = repoMarkerOn(repo, orgTabRules, got.From, l)
		v.Locked = v.Marker.From + ". " + v.Marker.Note
	} else if got.Set && len(list) > 0 {
		v.Marker = repoMarkerOn(repo, orgTabRules, got.From, nil)
	}
	v.Name, v.By = v.Res.Name, v.Res.By
	// Setup's row (rules_ci_setup.go) links here with the pair filled in:
	// nothing is saved until Add and then Use it.
	prefill := v.Name == "" && v.By == "" && r.URL.Query().Get(ciPrefillName) != ""
	if prefill {
		v.Name, v.By = strings.TrimSpace(r.URL.Query().Get(ciPrefillName)), strings.TrimSpace(r.URL.Query().Get(ciPrefillBy))
	}
	v.Open = prefill || v.Res.Saved || v.Res.Ask != nil || v.Res.Problem != "" || v.Res.Stale || rulesJump(r) == ciStatusesJump
	return v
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
// then Use it and Keep the list as it is.
func (v *ciStatusesView) LooserUI() *uiLooser {
	if v.Res == nil || v.Res.Ask == nil {
		return nil
	}
	a := v.Res.Ask
	post := "/r/" + v.Repo + "/" + ciStatusesPost
	return &uiLooser{ID: "ci-statuses-looser", Lines: a.Lines,
		Use: &uiAction{Label: "Use it", Post: post, Primary: true, Target: "#" + rulesBodyID, Fields: []uiField{
			{Name: "v", Value: strconv.FormatInt(v.Version, 10)}, {Name: "act", Value: ciActAdd}, {Name: "name", Value: a.Name}, {Name: "by", Value: a.By}, {Name: "confirm", Value: a.Key}}},
		Keep: &uiAction{Label: "Keep the list as it is", Href: "/r/" + v.Repo + "/rules#" + ciStatusesJump}}
}

// ciStatusesRoutes adds the fold's post.
func (s *Server) ciStatusesRoutes(mux *http.ServeMux) {
	mux.Handle("POST /r/{owner}/{name}/"+ciStatusesPost, s.settingsUI(s.saveCIStatuses))
}

// ciBack shows the Rules page with the fold holding res; an htmx press
// gets the page's body (rulesBodyWriter), with code as its status.
func (s *Server) ciBack(w http.ResponseWriter, r *http.Request, repo string, code int, res ciResult) {
	sf := s.formFor(r, repo)
	if sf != nil {
		sf.CIStatuses = s.ciStatusesViewFor(r, repo, &res)
	}
	mf := s.newMergeForm(r, repo)
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.renderRules(w, r, repo, mf, sf)
}

// saveCIStatuses is POST /r/{owner}/{name}/rules/ci-statuses: Add (a
// status name and an account), Remove (one pair of this repository's
// own), and Use it after the "Looser:" question (confirm). The admin check
// is made again here, whatever the page showed.
func (s *Server) saveCIStatuses(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" {
		http.Error(w, "This address is for the pages. Set trusted CI statuses with PUT /api/v1/levels/settings/ci.trusted_statuses.", http.StatusForbidden)
		return
	}
	w = s.hxRulesBody(w, r)
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
		return
	}
	name, by := strings.TrimSpace(r.PostFormValue("name")), strings.TrimPrefix(strings.TrimSpace(r.PostFormValue("by")), "@")
	act := r.PostFormValue("act")
	fail := func(code int, problem string) {
		s.ciBack(w, r, repo, code, ciResult{Problem: problem, Name: name, By: by})
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	c := s.undoCall(ctx, r, repo)
	if c == nil {
		fail(http.StatusServiceUnavailable, ciNoLevels)
		return
	}
	if ed := s.mayEditLevel(ctx, r, c.target); !ed.OK {
		if ed.Failed {
			w.Header().Set("Retry-After", "60")
			fail(http.StatusServiceUnavailable, ed.Why)
			return
		}
		why := ed.Why
		if why == "" {
			why = ciOnlyAdmins
		}
		fail(http.StatusForbidden, why)
		return
	}
	d, _ := levels.Lookup(levels.TrustedStatuses)
	version, err := strconv.ParseInt(r.PostFormValue("v"), 10, 64)
	switch {
	case act != ciActAdd && act != ciActRemove:
		fail(http.StatusUnprocessableEntity, "Nothing was saved: choose Add or Remove.")
		return
	case err != nil:
		fail(http.StatusUnprocessableEntity, ciStaleText)
		return
	case version != c.own.Version(levels.TrustedStatuses):
		s.ciBack(w, r, repo, http.StatusConflict, ciResult{Stale: true})
		return
	}
	eff, err := s.resolveCall(c)
	if err != nil {
		w.Header().Set("Retry-After", "60")
		fail(http.StatusServiceUnavailable, ciUnreadText)
		return
	}
	// The list this repository changes: its own, or the one in force
	// when it has none yet (an added pair keeps those that came from
	// above, so adding one never drops another).
	cur := ciStatusesOf(eff.Get(levels.TrustedStatuses).Value)
	if own := c.own.Level.Settings[levels.TrustedStatuses]; own.IsSet() {
		cur = ciStatusesOf(own.Value)
	}
	pair := config.TrustedStatus{Name: name, By: by}
	idx := slices.IndexFunc(cur, func(t config.TrustedStatus) bool { return t.Name == name && strings.EqualFold(t.By, by) })
	var next []config.TrustedStatus
	var what string
	if act == ciActRemove {
		if idx < 0 {
			s.ciBack(w, r, repo, http.StatusOK, ciResult{Saved: true, Unchanged: true})
			return
		}
		next = slices.Delete(slices.Clone(cur), idx, idx+1)
		what = "Removed " + ciPairText(cur[idx])
	} else {
		switch {
		case name == "":
			fail(http.StatusUnprocessableEntity, ciNameMissing)
			return
		case by == "":
			fail(http.StatusUnprocessableEntity, ciByMissing)
			return
		case idx >= 0:
			s.ciBack(w, r, repo, http.StatusOK, ciResult{Saved: true, Unchanged: true})
			return
		}
		// The account is kept by its ID, so a renamed login someone else
		// takes never counts. Read only now that an admin pressed Add (and
		// again on Use it), never when the page opens; no ID, nothing saved.
		id, why, code := statusAccount(ctx, s, by)
		if code != 0 {
			if code == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", "60")
			}
			fail(code, why)
			return
		}
		pair.ByID = id
		next = append(slices.Clone(cur), pair)
		if err := config.TrustedStatusesError(next); err != nil {
			fail(http.StatusUnprocessableEntity, "Nothing was saved: "+err.Error())
			return
		}
		what = "Added " + ciPairText(pair)
	}
	change := store.Change{Setting: d.Setting, Op: store.SetValue, Value: next, Version: version}
	ck, p := s.checkLevelChange(ctx, c, d, change)
	if p != nil {
		fail(p.code, "Nothing was saved: "+p.detail)
		return
	}
	// Anything that gets looser is asked about first; Use it sends back a
	// key of the lines it was shown, so a change made above since the
	// question asks again rather than saving what wasn't shown.
	lines := ck.allLooser()
	if key := undoKey(lines); len(lines) > 0 && r.PostFormValue("confirm") != key {
		s.ciBack(w, r, repo, http.StatusOK, ciResult{Ask: &ciAsk{Lines: lines, Name: name, By: by, Key: key}})
		return
	}
	if p, retry := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
		if retry {
			w.Header().Set("Retry-After", "60")
		}
		if p.detail == (&store.ConflictError{}).Error() {
			s.ciBack(w, r, repo, http.StatusConflict, ciResult{Stale: true})
			return
		}
		fail(p.code, "Nothing was saved: "+p.detail)
		return
	}
	who := s.user(r)
	for _, l := range lines {
		s.Log.Info("settings change", "repo", repo, "by", who, "change", l)
	}
	s.Log.Info("settings saved", "repo", repo, "by", who, "setting", string(d.Setting))
	s.afterSettings(repo)
	s.ciBack(w, r, repo, http.StatusOK, ciResult{Saved: true, What: what})
}
