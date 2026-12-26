package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
)

// The monthly merge cap on All repositories (#90, #91): each organization
// with a cap gets a line at the top ("240 of 300 merged agent pull
// requests this month · resets 1 Feb"), and a Needs-you item from 80% and
// once the cap is reached, with Upgrade when a plan provider is set. Both
// are read from saved counts and plans: no read of another service.

// OrgCapState reads where an organization stands against its monthly cap;
// nil when the server has no database (no line shows).
type OrgCapState func(ctx context.Context, org string, now time.Time) orglimits.CapState

// capDay is a date as the lines show it.
func capDay(t time.Time) string { return t.UTC().Format("2 Jan") }

// unreadLine is the line and item when the plan or the count can't be
// read: new work is held (fail closed), so it never shows "0 of N".
const unreadLine = "Mergepace couldn't read this workspace's plan or merge count just now: new work is held until it can"

// capLine is c's line, or "" with no cap.
func capLine(c orglimits.CapState) string {
	if c.Unread {
		return unreadLine
	}
	if !c.Capped() {
		return ""
	}
	line := fmt.Sprintf("%s of %s merged agent pull requests this month · resets %s", orglimits.Thousands(c.Used), orglimits.Thousands(c.Cap), capDay(c.MonthEnd))
	if c.Slowed {
		line += " · slower until " + capDay(c.MonthEnd)
	}
	return line
}

// capNeeds is c's Needs-you item: from 80% until the cap, and from the cap
// on. upgrade is where the item leads: the How much tab, which has the
// provider's action for an admin ("" when none). One item
// per organization: it is worked out from what is saved, not sent per
// merge.
func capNeeds(c orglimits.CapState, upgrade string) []orgNeed {
	switch {
	case c.Unread:
		return []orgNeed{{Text: c.Org + ": " + unreadLine + ". Merges, reviews and fixes go on.", red: true}}
	case !c.Capped() || !c.Near:
		return nil
	case c.Used < c.Cap:
		return []orgNeed{{Text: fmt.Sprintf("%s has used %s of %s merged agent pull requests this month. Nothing changes until %s; after that you get %d days at full pace.",
			c.Org, orglimits.Thousands(c.Used), orglimits.Thousands(c.Cap), orglimits.Thousands(c.Cap), orglimits.GraceDays), Link: upgrade}}
	case c.Slowed || c.GraceUntil.IsZero():
		return []orgNeed{{Text: fmt.Sprintf("%s is past %s merged agent pull requests: new work starts at Low (2 agents at once) until %s or an upgrade. Merges never stop.",
			c.Org, orglimits.Thousands(c.Cap), capDay(c.MonthEnd)), Link: upgrade}}
	}
	return []orgNeed{{Text: fmt.Sprintf("%s reached %s merged agent pull requests. Full pace until %s, then Low (2 agents at once) until %s or an upgrade. Merges never stop.",
		c.Org, orglimits.Thousands(c.Cap), capDay(c.GraceUntil), capDay(c.MonthEnd)), Link: upgrade}}
}

// upgradeLink is where Upgrade goes for repo's organization, or "" without
// a plan provider.
func (s *Server) upgradeLink(repo string) string {
	if s.Plans.Provider == nil || s.Plans.Store == nil || !strings.Contains(repo, "/") {
		return ""
	}
	return "/plans/upgrade?repo=" + url.QueryEscape(repo)
}

// payingAccount is what a plan provider knows sr's owner by: its code
// host and stable ID (plans.AccountRef), never its name, which can change
// and then be another account's. err is sr's own read error.
func payingAccount(sr store.Repository, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if sr.Host == "" || sr.OwnerID == "" {
		return "", errors.New("the code host gave no ID for this repository's owner")
	}
	return plans.AccountRef(sr.Host, sr.OwnerID), nil
}

// mayPayFor says whether the signed-in person administers repo's owner, read
// fresh (fail closed): only they may start or change its plan.
func (s *Server) mayPayFor(r *http.Request, repo string) bool {
	if s.planAdmin != nil {
		return s.planAdmin(r, repo)
	}
	if s.Auth == nil {
		return false
	}
	u := s.Auth.Current(r)
	if u == nil || u.ID <= 0 {
		return false
	}
	sr, err := s.levelsRepo(r.Context(), repo, s.readRepoID(r.Context(), repo))
	if err != nil {
		return false
	}
	yes, err := s.isOwnerAdmin(r.Context(), u.ID, u.Login, ownerIDOf(s, sr), repo, true)
	return err == nil && yes
}

// planUpgrade is GET /plans/upgrade?repo=owner/name[&plan=]: for an admin
// of repo's owner, it sends them to the plan provider (its checkout, or its
// portal when the organization already pays), read only on this press,
// never while a page draws. With no repo it opens Settings › Plan. 404
// without a provider, 403 for anyone else.
func (s *Server) planUpgrade(w http.ResponseWriter, r *http.Request) {
	repo := strings.TrimSpace(r.URL.Query().Get("repo"))
	if repo == "" {
		// Opened on its own (a bookmark, a link cut short): Settings lists
		// each organization's plan with its own button.
		http.Redirect(w, r, "/settings#plan", http.StatusSeeOther)
		return
	}
	org, name, ok := strings.Cut(repo, "/")
	if s.Plans.Provider == nil || s.Plans.Store == nil || !ok || org == "" || name == "" || strings.Contains(name, "/") {
		http.NotFound(w, r)
		return
	}
	if !s.mayPayFor(r, repo) {
		http.Error(w, "Only an admin of "+org+" can change its plan. Ask one of them.", http.StatusForbidden)
		return
	}
	// An organization that already pays changes or cancels its plan at the
	// portal: a second checkout would start a second subscription (the
	// saved plan is set by the provider's webhook; a plan that can't be
	// read opens nothing, fail closed).
	// One plan per workspace (#804): an account whose workspace's plan is
	// paid through another of its accounts starts no checkout either.
	st, err := s.Plans.planStanding(r.Context(), strings.ToLower(org))
	if err != nil {
		http.Error(w, "The plan page couldn't be opened just now. Try again in a minute.", http.StatusBadGateway)
		return
	}
	if !st.Own.Paid && st.Plan.Paid && st.From != "" && st.From != strings.ToLower(org) {
		http.Error(w, org+"'s workspace already pays for its plan through "+st.From+". An admin of "+st.From+" changes it on Settings › Plan.", http.StatusConflict)
		return
	}
	// The plan picked (the provider's own key; "" for its default). The
	// provider refuses one it doesn't know.
	plan := strings.TrimSpace(r.URL.Query().Get("plan"))
	var to string
	account, err := payingAccount(s.levelsRepo(r.Context(), repo, s.readRepoID(r.Context(), repo)))
	switch {
	case err != nil:
	case st.Own.Paid || st.Plan.Paid:
		to, err = s.Plans.Provider.Portal(r.Context(), account)
	default:
		to, err = s.Plans.Provider.Checkout(r.Context(), account, plan)
	}
	if err != nil || !strings.HasPrefix(to, "https://") {
		http.Error(w, "The plan page couldn't be opened just now. Try again in a minute.", http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// orgCapLines (repoOf: one repository of each org, for Upgrade) adds each
// of orgs' cap line, from 80% on (a warning, not
// noise on every visit), to limits (keyed lower case) and
// returns its Needs-you items, worst first.
func (s *Server) orgCapLines(ctx context.Context, orgs []string, repoOf map[string]string, limits map[string][]string) (map[string][]string, []orgNeed) {
	if s.OrgCapState == nil {
		return limits, nil
	}
	var needs []orgNeed
	now := s.Now()
	for _, org := range orgs {
		c := s.OrgCapState(ctx, org, now)
		if line := capLine(c); line != "" && (c.Near || c.Slowed || c.Unread) {
			if limits == nil {
				limits = map[string][]string{}
			}
			limits[strings.ToLower(org)] = append(limits[strings.ToLower(org)], org+": "+line)
		}
		link := ""
		if c.Capped() && c.Near && repoOf[org] != "" {
			link = s.howMuchLink(ctx, repoOf[org])
		}
		needs = append(needs, capNeeds(c, link)...)
	}
	return limits, needs
}
