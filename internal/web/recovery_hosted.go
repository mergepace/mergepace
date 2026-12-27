package web

import (
	"context"
	"strings"
)

// noHostedChecks is why the hosted model isn't asked when the plan has no
// checks (a used-up month says so where the checks are counted).
const noHostedChecks = "this workspace's plan doesn't include hosted model checks; add your own model key under Agents › AI helper to have a model help"

// planUnread is why the hosted model isn't asked when the plan couldn't be
// read (fail closed).
const planUnread = "Mergepace couldn't read this workspace's plan just now, so the hosted model isn't asked; add your own model key under Agents › AI helper to have a model help"

// hostedChecksAMonth is how many checks a month repo's organization may
// make with the hosted model (#91): the server's setting (def) without a
// plan provider, or for an organization the server file makes unlimited;
// otherwise its saved plan's HostedChecks (no saved plan, or one that
// can't be read: 0, fail closed, and the rules still tell). why says so
// when it is 0.
func (s *Server) hostedChecksAMonth(ctx context.Context, repo string, def int) (int, string) {
	if s.Plans.Provider == nil || s.Plans.Store == nil {
		return def, ""
	}
	org := strings.ToLower(ownerOf(repo))
	if s.orgCaps().Unlimited(org) {
		return def, ""
	}
	p, has, err := s.Plans.Store.PlanOf(ctx, org)
	if err != nil {
		return 0, planUnread
	}
	if !has || p.HostedChecks <= 0 {
		return 0, noHostedChecks
	}
	return p.HostedChecks, ""
}
