package web

import (
	"context"
	"strings"
)

// The monthly merge cap on the How much tab (#92): this month's merged
// agent pull requests against the organization's cap and, when a plan
// provider is set and the person is an admin, its one action (Upgrade, or
// Manage plan), as the Plan section of Settings draws it (planRow,
// planUIRows). It is read from saved counts and plans (OrgCapState,
// PlanOf): no call to a provider or the code host while the page draws;
// the provider is asked only when the person presses the button.

// howMuchCapRows is the tab's cap row, or nil: no cap set (nothing to
// show), or no way to read it. org is the organization; repo one of its
// repositories ("" when none is known), which the button names; admin says
// the person may change settings here, who alone gets the button (and
// /plans/upgrade asks again when pressed).
func (s *Server) howMuchCapRows(ctx context.Context, org, repo string, admin bool) []uiRow {
	if s.OrgCapState == nil || org == "" {
		return nil
	}
	c := s.OrgCapState(ctx, org, s.Now())
	if !c.Capped() && !c.Unread {
		return nil
	}
	row := planRowView{Org: org, Text: capLine(c)}
	if s.Plans.Provider != nil && s.Plans.Store != nil {
		row = s.planRow(ctx, org, repo, c)
	}
	if !admin {
		row.Link, row.Button, row.Choices = "", "", nil
	}
	if c.Capped() && !c.Unread {
		row.Text = strings.TrimSpace(row.Text)
	}
	rows := planUIRows([]planRowView{row})
	rows[0].Title = "Merged this month"
	return rows
}

// howMuchLink is where a cap sentence points: the How much tab of repo's
// organization, built from kept IDs only.
func (s *Server) howMuchLink(ctx context.Context, repo string) string {
	return s.orgPageKept(ctx, repo) + "/" + workspaceTabPath(orgTabHowMuch) + "#cap"
}
