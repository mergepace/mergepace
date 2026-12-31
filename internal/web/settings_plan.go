package web

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/planpick"
)

// Settings › Plan (docs/design/app/README.md, "Settings"; mockup
// docs/design/app/mockups/Settings.dc.html): on a server that sells
// plans, one row for each organization of the person's repositories, with
// how much of its monthly cap it used on which plan, and Upgrade (or
// Manage plan once it pays: changing, cancelling and invoices are on the
// provider's page). Read from saved counts and plans only; the button
// checks the person is an admin when pressed (planUpgrade), as on All
// repositories.

// freePlan is the name of the plan of a workspace that pays for none.
const freePlan = "Free"

// capLeft is how many merged pull requests c has left this month.
func capLeft(c orglimits.CapState) int { return max(c.Cap-c.Used, 0) }

// capValue is c in a word, for the Plan row: what is left of the cap, and
// "Capped" only once it is reached.
func capValue(c orglimits.CapState) string {
	switch {
	case c.Unread:
		return "Unknown"
	case !c.Capped():
		return "No cap"
	case capLeft(c) == 0:
		return "Capped"
	}
	return orglimits.Thousands(capLeft(c)) + " left"
}

// planWithoutAccount is the plan of a workspace with no connected account:
// it pays for none yet, and its merges count once it has one.
func (s *Server) planWithoutAccount() (line, value string) {
	if n := s.orgCaps().CapOf("", plans.Plan{}, false); n > 0 {
		return fmt.Sprintf("%s: %s merged agent pull requests a month, once an account is connected", freePlan, orglimits.Thousands(n)), freePlan
	}
	return "This workspace's plan isn't known until an account is connected", "Not known yet"
}

// planRowsMax is how many organizations the section lists.
const planRowsMax = 20

// planRowView is one organization's row in Settings › Plan.
type planRowView struct {
	Org, Text string
	// Link and Button are the plan page and its button ("" when the plan
	// can't be read, or when the server file lifts the cap, or when
	// Choices offers each plan instead).
	Link, Button string
	// Choices are the plans the provider sells (plans.Chooser), for an
	// organization that doesn't pay yet: the first is the row's button,
	// the rest are folded under "Other plans".
	Choices []planChoiceView
	// Note tells the owners when the workspace pays for two plans, and
	// which one to cancel.
	Note *uiNotice
}

// payingTwice is the notice on a row when org's workspace pays for more
// than one plan (name: the one in use), or nil when it pays once.
func payingTwice(org, name string, st plans.Standing) *uiNotice {
	switch {
	case st.From != "" && st.From != org && st.Own.Paid:
		return &uiNotice{Tone: toneWarn, Text: fmt.Sprintf("You pay twice: this workspace uses %s's %s, so %s's own plan isn't used. Cancel it with Manage plan to pay once.", st.From, name, org)}
	case st.From == org && len(st.AlsoPaid) > 0:
		return &uiNotice{Tone: toneWarn, Text: fmt.Sprintf("You pay twice: this workspace uses this plan, and %s also pays for one it doesn't use. Cancel that one with Manage plan on its row.", strings.Join(st.AlsoPaid, ", "))}
	}
	return nil
}

// planChoiceView is one plan's button in a row (Key: the provider's own).
type planChoiceView struct{ Key, Label, Link string }

// planUnreadRow is a row's text when the plan or count can't be read: no
// button, since it might be a paying organization.
const planUnreadRow = "Mergepace couldn't read this workspace's plan just now. Reload this page in a minute."

// planRowsFor is the Plan section's rows for repos' organizations, or nil
// when the server sells no plans.
func (s *Server) planRowsFor(ctx context.Context, repos []string) []planRowView {
	if s.Plans.Provider == nil || s.Plans.Store == nil || s.OrgCapState == nil {
		return nil
	}
	repoOf := map[string]string{}
	var orgs []string
	for _, r := range repos {
		o, name, ok := strings.Cut(r, "/")
		o = strings.ToLower(o)
		if !ok || o == "" || name == "" || repoOf[o] != "" {
			continue
		}
		repoOf[o] = r
		orgs = append(orgs, o)
	}
	sort.Strings(orgs)
	if len(orgs) > planRowsMax {
		orgs = orgs[:planRowsMax]
	}
	now := s.Now()
	rows := make([]planRowView, 0, len(orgs))
	for _, org := range orgs {
		rows = append(rows, s.planRow(ctx, org, repoOf[org], s.OrgCapState(ctx, org, now)))
	}
	return rows
}

// planRow is org's row (repo: one of its repositories, for the button).
// The plan is the one org's workspace uses (#804: one plan per workspace,
// its accounts' merges counted together).
func (s *Server) planRow(ctx context.Context, org, repo string, c orglimits.CapState) planRowView {
	row := planRowView{Org: org}
	if s.orgCaps().Unlimited(org) {
		row.Text = "No monthly cap on this server."
		return row
	}
	st, err := s.Plans.planStanding(ctx, org)
	if err != nil || c.Unread {
		row.Text = planUnreadRow
		return row
	}
	p := st.Plan
	name := p.Name
	if !st.Has || name == "" {
		name = freePlan
	}
	if c.Capped() {
		row.Text = fmt.Sprintf("%s of %s merged agent pull requests used this month on %s, %s left · resets %s. Merges in public repositories don't count.",
			orglimits.Thousands(c.Used), orglimits.Thousands(c.Cap), name, orglimits.Thousands(capLeft(c)), capDay(c.MonthEnd))
	} else {
		row.Text = "No monthly cap on " + name + "."
	}
	other := st.Has && st.From != "" && st.From != org
	if other && p.Paid && !st.Own.Paid {
		// Paid through another account of the workspace: no button here,
		// since a checkout would start a second subscription.
		row.Text += " Paid through " + st.From + ": an admin of " + st.From + " changes it from its row."
		return row
	}
	row.Link, row.Button = s.upgradeLink(repo), "Upgrade"
	if st.Own.Paid || p.Paid {
		row.Button = "Manage plan"
		row.Text += " Changing, cancelling and invoices are on the plan page."
		row.Note = payingTwice(org, name, st)
		return row
	}
	// An organization that doesn't pay yet picks its plan here, every
	// plan and billing period the provider sells.
	if row.Link != "" {
		for _, c := range planpick.Offered(s.Plans.Provider) {
			q := url.Values{"plan": {c.Key}, "repo": {repo}}
			row.Choices = append(row.Choices, planChoiceView{Key: c.Key, Label: c.Label, Link: "/plans/upgrade?" + q.Encode()})
		}
		if len(row.Choices) > 0 {
			row.Link, row.Button = "", ""
		}
	}
	return row
}

// planUIRows is the Plan section's rows as the shared rows part draws them.
func planUIRows(rows []planRowView) []uiRow {
	out := make([]uiRow, 0, len(rows))
	for _, r := range rows {
		u := uiRow{Title: r.Org, Line: r.Text, Note: r.Note}
		if r.Link != "" {
			u.Action = &uiAction{Label: r.Button, Href: r.Link}
		}
		// One next action (the mockup's "Move to Team"): the provider's
		// first plan; the others are folded under "Other plans".
		if len(r.Choices) > 0 {
			u.Action = &uiAction{Label: r.Choices[0].Label, Href: r.Choices[0].Link}
		}
		if rest := r.Choices[min(len(r.Choices), 1):]; len(rest) > 0 {
			links := make([]uiLink, len(rest))
			for i, c := range rest {
				links[i] = uiLink{Label: c.Label, Href: c.Link}
			}
			u.Fold = &uiFold{Summary: "Other plans", Extra: htmlLinks(links)}
		}
		out = append(out, u)
	}
	return out
}

// pickedPlanFirst puts the plan picked on the website first in each row
// that offers it, so it is the row's button, with a note saying who
// confirms it (internal/planpick). It says whether any row offered it.
func pickedPlanFirst(rows []planRowView, picked plans.Choice) bool {
	used := false
	for i := range rows {
		if planpick.First(rows[i].Choices, func(c planChoiceView) string { return c.Key }, picked.Key) {
			rows[i].Note = &uiNotice{Text: planpick.RowNote(picked.Label, rows[i].Org)}
			used = true
		}
	}
	return used
}
