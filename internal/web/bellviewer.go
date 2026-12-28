package web

import (
	"context"
	"html/template"
	"net/http"
	"strings"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// personNeeds are the Needs-you items that are the person's on r and no
// repository's cards have: their unconfirmed "Looser:" changes in repos
// (looserRows), and what only this viewer sees (viewerItems). It never reads
// the code host: access comes from the answers already kept.
func personNeeds(ctx context.Context, s *Server, r *http.Request, repos []string) []needslist.Item {
	ctx = withKeptHost(keptIDsOnly(ctx))
	on := map[string]bool{}
	for _, repo := range repos {
		on[strings.ToLower(repo)] = true
	}
	var out []needslist.Item
	for _, n := range s.looserRows(ctx, r, func(it notify.Item) bool { return on[strings.ToLower(it.Repo)] }) {
		out = append(out, looserItem(n))
	}
	return append(out, viewerItems(ctx, s, r, repos)...)
}

// viewerItems are the items that aren't one repository's: the finished
// token-key rotation (for a server admin) and GitHub calls running low (for
// an admin of a repository it is about; repositories of one installation
// share the same text, so together they are one item).
func viewerItems(ctx context.Context, s *Server, r *http.Request, repos []string) []needslist.Item {
	var out []needslist.Item
	if name := s.rotationNeedFor(r); name != "" {
		it := rowItem("", rotationRow(name))
		it.ID, it.Shared = needslist.ID("rotation"), true
		out = append(out, it)
	}
	if len(repos) > orgReposMax {
		repos = repos[:orgReposMax]
	}
	from := len(out)
	owner := map[string]string{} // by text, the first owner by name: the ID is the same whatever the order
	for _, repo := range repos {
		need := s.apiLimitNeedFor(ctx, repo)
		if need == nil {
			continue
		}
		if !limitShown(ctx, s, r, repo) {
			continue
		}
		out = append(out, limitItem(repo, need))
		if o := strings.ToLower(ownerOf(repo)); owner[need.Text] == "" || o < owner[need.Text] {
			owner[need.Text] = o
		}
	}
	for i := from; i < len(out); i++ {
		out[i].ID = needslist.ID("limit", owner[out[i].Why])
	}
	return out
}

// limitShown says whether the person on r is told that GitHub calls run low
// in repo: an admin of it. Today asks; where the code host isn't asked, or
// can't answer, the last answer it gave decides, however old, so every page
// says the same (lastRoles). The item only tells: whatever it leads to checks
// access itself.
func limitShown(ctx context.Context, s *Server, r *http.Request, repo string) bool {
	if s.Auth == nil {
		return true
	}
	if !keptHost(ctx) {
		if ok, err := s.editAccess(ctx, r, repo, false); err == nil {
			return ok
		}
	}
	u := s.Auth.Current(r)
	if u == nil || s.App == nil {
		return false
	}
	ok, _ := access.Checker{Roles: lastRoles{s}}.Shown(ctx, access.Who{Login: u.Login, AccountID: u.ID}, access.EditSettings, access.Repo(repo))
	return ok
}

// lastRoles answers with the last access answer Mergepace has, without
// asking. A newer answer replaces it and an event that access changed drops
// it (dropAccessFacts); with none it can't say, which counts as no. Only for
// whether an item is shown, never for what a person may do.
type lastRoles struct{ s *Server }

func (l lastRoles) Role(_ context.Context, who access.Who, level access.Level, _ bool) (access.Role, error) {
	l.s.permMu.Lock()
	defer l.s.permMu.Unlock()
	e, ok := l.s.permsCache().Get(permKey(who.Login, who.AccountID, level.Name, false))
	if !ok {
		return access.None, errNoKeptRole
	}
	return access.FromCodeHost(e.perm), nil
}

// limitItem is GitHub calls running low as repo tells it.
func limitItem(repo string, need *apiLimitNeed) needslist.Item {
	it := rowItem(repo, apiLimitRow(need))
	it.Why, it.Shared = need.Text, true
	return it
}

// looserItem is an unconfirmed "Looser:" change as an item: Undo, or Keep it.
func looserItem(n noteRow) needslist.Item {
	it := rowItem(n.Repo, noteUIRows([]noteRow{n})[0])
	it.ID, it.Why = looserItemID(n.Item), "Mergepace may do more than before. Keep it, or undo it."
	return it
}

// looserItemID is the ID of the item of a "Looser:" notice.
func looserItemID(n notify.Item) string { return needslist.ID(notify.KindSettingsLooser, n.Key) }

// rowItem is a Needs-you row of repo as an item: all it says and each of its
// answers, but "Why", as the item's title leads to its page. A row answered
// in a form of Today's own is answered where its other button leads.
func rowItem(repo string, row uiRow) needslist.Item {
	it := needslist.Item{Repo: repo, Title: row.Title, Why: row.Line, Href: row.Href, Pill: row.Pill, Details: row.Details, Looser: row.Loosens}
	if it.Why == "" && len(row.Details) > 0 {
		it.Why, it.Details = row.Details[0], row.Details[1:]
	}
	if a := row.Action; a != nil && a.Form != "" {
		it.Why, row.Action = "Answer in Setup, and Mergepace adds them.", nil
		if len(row.Also) > 0 {
			row.Action, row.Also = row.Also[0], row.Also[1:]
		}
	}
	use := func(a *uiAction) *uiAction {
		if a == nil {
			return nil
		}
		c := *a.In(row.Include)
		c.Primary = false // the page that draws it picks its one filled button
		return &c
	}
	it.Do = use(row.Action)
	for _, a := range row.Answers {
		b := use(a)
		b.Primary = a.Primary // the recommended answer is filled on its own card
		it.Answers = append(it.Answers, b)
	}
	if row.Whole != "" {
		it.Fold = &uiFold{Summary: "The whole question", Extra: template.HTML(`<p>` + template.HTMLEscapeString(row.Whole) + `</p>`)}
	}
	var also []*uiAction
	if f := row.Fold; f != nil {
		if f.Looser != nil {
			also, it.Looser = append(also, use(f.Looser.Use)), f.Looser.Lines
		}
		if f.Extra != "" {
			it.Fold = &uiFold{Summary: f.Summary, Extra: f.Extra}
		}
	}
	for _, a := range row.Also {
		if a.Label != needWhy("").Label {
			also = append(also, use(a))
		}
	}
	if len(also) > 0 {
		it.Else, it.More = also[0], also[1:]
	}
	if it.Href == "" && it.Do != nil && it.Do.Post == "" {
		it.Href = it.Do.Href
	}
	// What the button posts tells apart two rows with the same words.
	parts := []string{strings.ToLower(repo), row.ID, it.Title, it.Href}
	if it.Do != nil {
		parts = append(parts, it.Do.Post)
		for _, f := range it.Do.Fields {
			parts = append(parts, f.Name, f.Value)
		}
	}
	it.ID = needslist.ID(parts...)
	return it
}
