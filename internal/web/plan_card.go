package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/mergepace/mergepace/internal/integration/plans"
)

// The organization's plan, shown on its How much tab whenever the server
// sells plans (#91): its name and one link to change it (Upgrade) or to
// manage it at the provider (Manage plan), not only from 80% of the cap.
// Upgrade with no plan named lets an admin pick any plan and billing period
// the provider lists.

// planCardView is the How much tab's plan card.
type planCardView struct {
	Name, Link, Button string
}

// planChoice is one plan an admin can pick on the Upgrade page.
type planChoice struct {
	Label, Link string
}

// planChoices is the provider's plans for repo, each with its Upgrade
// link; nil when the provider lists none.
func (s *Server) planChoices(_ context.Context, repo string) []planChoice {
	ch, ok := s.Plans.Provider.(plans.Chooser)
	if !ok || s.upgradeLink(repo) == "" {
		return nil
	}
	var out []planChoice
	for _, c := range ch.Choices() {
		if c.Key == "" || c.Label == "" {
			continue
		}
		q := url.Values{"repo": {repo}, "plan": {c.Key}}
		out = append(out, planChoice{Label: c.Label, Link: "/plans/upgrade?" + q.Encode()})
	}
	return out
}

// planCard is org's card (repo: one of its repositories, for the link), or
// nil without a plan provider. A plan that can't be read shows no card:
// the cap line says so.
func (s *Server) planCard(ctx context.Context, org, repo string) *planCardView {
	link := s.upgradeLink(repo)
	if link == "" {
		return nil
	}
	p, has, err := s.Plans.Store.PlanOf(ctx, org)
	if err != nil {
		return nil
	}
	c := &planCardView{Name: "Free", Link: link, Button: "Upgrade"}
	if has && strings.TrimSpace(p.Name) != "" {
		c.Name = p.Name
	}
	if p.Paid {
		c.Button = "Manage plan"
	}
	return c
}

// planChoicesView is the Upgrade page.
type planChoicesView struct {
	Org     string
	Choices []planChoice
}

// renderPlanChoices is the Upgrade page that lists the provider's plans.
func (s *Server) renderPlanChoices(w http.ResponseWriter, r *http.Request, org, repo string) {
	d := s.openPageData(r)
	d.Title = "Choose a plan for " + org
	d.PlanChoices = &planChoicesView{Org: org, Choices: s.planChoices(r.Context(), repo)}
	s.render(w, "plans", "layout.html", d)
}
