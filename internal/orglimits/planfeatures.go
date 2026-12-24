package orglimits

import (
	"context"
	"fmt"
	"strings"

	"github.com/mergepace/mergepace/internal/integration/plans"
)

// What a plan includes (#719, owner 2026-12-23): on a server that sells
// plans, a plan says whether it includes company sign-in and the audit log
// download. A server that sells no plans changes nothing: both stay
// available to everyone.

// Inclusion is the answer to "does this workspace's plan include it?".
// The zero value is Unread, so an answer never worked out refuses (fail
// closed).
type Inclusion int

const (
	// Unread: the plan can't be read just now; neither yes nor no.
	Unread Inclusion = iota
	// Included: yes.
	Included
	// NotIncluded: no.
	NotIncluded
)

// Includes says whether org's workspace's plan (org: any of its accounts,
// any case) includes f:
//   - no plan provider on this server (plan nil): yes;
//   - the server file says `unlimited` for org: yes;
//   - otherwise what its saved plan says; no saved plan: no;
//   - the plan can't be read: Unread.
func (l Limits) Includes(ctx context.Context, org string, f plans.Feature, plan PlanSource) Inclusion {
	if plan == nil || l.Unlimited(org) {
		return Included
	}
	if strings.TrimSpace(org) == "" {
		return NotIncluded
	}
	p, has, err := plan(ctx, org)
	switch {
	case err != nil:
		return Unread
	case has && p.Includes(f):
		return Included
	}
	return NotIncluded
}

// PlanLink is where people change their plan, for the words below.
const PlanLink = "/settings#plan"

// MissingText is what a page or a refused call says when org's plan
// doesn't include f (in is NotIncluded) or can't be read (Unread): what is
// missing and who can change it, or to try again. "" when in is Included.
// No plan name and no price.
func MissingText(org string, f plans.Feature, in Inclusion) string {
	switch in {
	case Included:
		return ""
	case NotIncluded:
		what := f.Words()
		return fmt.Sprintf("%s's plan doesn't include %s. An admin of %s can change the plan on Settings › Plan.", org, what, org)
	}
	return fmt.Sprintf("Mergepace couldn't read %s's plan just now, so it can't tell whether it includes %s. Try again in a minute.", org, f.Words())
}
