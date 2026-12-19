package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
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

// capLine is c's line, or "" with no cap.
func capLine(c orglimits.CapState) string {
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
// on. upgrade is the Upgrade link ("" without a plan provider). One item
// per organization: it is worked out from what is saved, not sent per
// merge.
func capNeeds(c orglimits.CapState, upgrade string) []orgNeed {
	switch {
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

// upgradeLink is where Upgrade goes for org, or "" without a plan provider.
func (s *Server) upgradeLink(org string) string {
	if s.Plans.Provider == nil || s.Plans.Store == nil || org == "" {
		return ""
	}
	return "/plans/" + org + "/upgrade"
}

// planUpgrade is GET /plans/{org}/upgrade: it sends the person to the plan
// provider's checkout for org (?price= the plan picked), read only on this press (never while a page
// draws). 404 without a provider.
func (s *Server) planUpgrade(w http.ResponseWriter, r *http.Request) {
	org := strings.TrimSpace(r.PathValue("org"))
	if s.Plans.Provider == nil || s.Plans.Store == nil || org == "" || strings.Contains(org, "/") {
		http.NotFound(w, r)
		return
	}
	// The plan picked (the provider's own key; "" for its default). The
	// provider refuses one it doesn't know.
	price := strings.TrimSpace(r.URL.Query().Get("price"))
	to, err := s.Plans.Provider.Checkout(r.Context(), org, price)
	if err != nil || !strings.HasPrefix(to, "https://") {
		http.Error(w, "The plan page couldn't be opened just now. Try again in a minute.", http.StatusBadGateway)
		return
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// orgCapLines adds each of orgs' cap line, from 80% on (a warning, not
// noise on every visit), to limits (keyed lower case) and
// returns its Needs-you items, worst first.
func (s *Server) orgCapLines(ctx context.Context, orgs []string, limits map[string][]string) (map[string][]string, []orgNeed) {
	if s.OrgCapState == nil {
		return limits, nil
	}
	var needs []orgNeed
	now := s.Now()
	for _, org := range orgs {
		c := s.OrgCapState(ctx, org, now)
		if line := capLine(c); line != "" && (c.Near || c.Slowed) {
			if limits == nil {
				limits = map[string][]string{}
			}
			limits[strings.ToLower(org)] = append(limits[strings.ToLower(org)], org+": "+line)
		}
		needs = append(needs, capNeeds(c, s.upgradeLink(org))...)
	}
	return limits, needs
}
