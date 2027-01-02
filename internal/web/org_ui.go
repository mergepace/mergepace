package web

import (
	"context"
	"html/template"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/needslist"
)

// menuLabel is a repository's status label in the repository menu.
type menuLabel struct{ Text, Tone string }

// menuStatus is the label on the right of repo in the repository menu: "Tests
// failing", "Paused", "N need you", "Checking setup" or "All good". The number is needs', the one list of
// what needs the person, less what is about the server and no repository, so
// it is the number the repository's row on Home has. A menu never reads the
// code host, so there is no label (the zero menuLabel) for a repository All
// repositories kept no numbers for, nor while needs isn't known (nil).
func (s *Server) menuStatus(repo string, needs *needslist.List) menuLabel {
	k, ok := s.orgLast.get(repo, s.Now())
	if !ok || !k.row.hasData {
		return menuLabel{}
	}
	if k.row.red {
		return menuLabel{"Tests failing", toneRed}
	}
	if word := s.pausedWord(context.Background(), repo); word != "" {
		return menuLabel{word, toneAmber}
	}
	if needs == nil {
		return menuLabel{}
	}
	n := 0
	for _, it := range needs.In(repo) {
		if !it.Server() {
			n++
		}
	}
	switch n {
	case 0:
		if k.row.setupUnread {
			return menuLabel{goingUnread, toneGrey}
		}
		return menuLabel{"All good", toneGreen}
	case 1:
		return menuLabel{"1 needs you", toneAmber}
	}
	return menuLabel{strconv.Itoa(n) + " need you", toneAmber}
}

// pausedWord is repo's state while it is paused: everything, or only starting
// agents; "" while it isn't, or can't be told. It reads only what is held in
// memory (settingsShown), and says nothing for Watch only, where no agent
// starts for another reason.
func (s *Server) pausedWord(ctx context.Context, repo string) string {
	st, ok := s.settingsShown(ctx, repo)
	switch {
	case !ok:
		return ""
	case st.PausedAt(s.Now()) != nil:
		return goingPaused
	case st.StartsPaused && st.ModeNow() != settings.ModeWatch:
		return goingNoStarts
	}
	return ""
}

// menuNeeds is the list the menu's numbers come from: the one the app bar's
// pill counts, or, where nobody signs in and there is no pill, one made here.
func menuNeeds(s *Server, r *http.Request, d pageData) *needslist.List {
	if d.Head.Bell != nil || s.Auth != nil {
		if d.Head.Bell == nil {
			return nil
		}
		return d.Head.Bell.list
	}
	needs := needsList(r.Context(), s, r, d.Repos, nil)
	return &needs
}

// The Organization page's pieces for the shared components (#4148).

// pillTone is the shared pill's tone for a "How it's going" tone.
func pillTone(t string) string {
	switch t {
	case toneRed:
		return toneBad
	case toneAmber:
		return toneWarn
	case toneGreen:
		return toneOK
	}
	return ""
}

// pillCell is a pill for a table cell.
func pillCell(text, tone string) template.HTML {
	c := "ui-pill"
	if t := pillTone(tone); t != "" {
		c += " " + t
	}
	return template.HTML(`<span class="` + c + `">` + template.HTMLEscapeString(text) + `</span>`)
}

// Pill is the group's "How it's going" word.
func (g orgGroup) Pill() *uiPill { return &uiPill{Text: g.Going, Tone: pillTone(g.Tone)} }

// Pill is the suggestion's badge.
func (o orgSuggestion) Pill() *uiPill { return &uiPill{Text: o.Label, Tone: pillTone(o.Tone)} }

// UI is the group's table of repositories for the shared table.
func (t orgTable) UI() *uiTable {
	u := &uiTable{Label: t.Label, Caption: "Slowest first · this week", Stack: true, RowHead: true,
		Head: []string{"Repository", "Needs you", "Working", "Time to merge, rounded up", "Biggest wait", "Usage of a merged pull request"}}
	if t.Rules {
		u.Head = append(u.Head, "Rules")
	}
	for _, r := range t.Rows {
		cells := []template.HTML{cellLink(r.Link, r.Name, false), cellText(r.Needs), cellText(r.Agents), cellText(r.TimeToMerge), cellText(r.BiggestWait), cellText(r.UsagePerMerged)}
		if t.Rules {
			cells = append(cells, cellText(r.Rules))
		}
		u.Rows = append(u.Rows, cells)
	}
	return u
}

// Count is how many repositories the workspace has, over every page.
func (g orgGroup) Count() string { return plural(len(g.all), "repository", "repositories") }

// Short are the workspace's repositories in short, under its name: the
// name, the agents working and what needs the person, the one that needs
// them most first. The week's numbers
// are in the fold under them (Table).
func (g orgGroup) Short() []uiRow {
	if g.Held {
		return g.heldRows
	}
	rows := make([]uiRow, 0, len(g.Rows))
	list := slices.Clone(g.Rows)
	if g.order != nil {
		// The order the waiting page showed (keepOrder); one it didn't show goes last.
		at := func(r orgRow) int {
			if i, ok := g.order[strings.ToLower(r.Name)]; ok {
				return i
			}
			return len(g.order)
		}
		slices.SortStableFunc(list, func(a, b orgRow) int { return at(a) - at(b) })
	} else {
		slices.SortStableFunc(list, func(a, b orgRow) int { return orgNeedsOf(b) - orgNeedsOf(a) })
	}
	for _, r := range list {
		row := uiRow{Title: r.Name[strings.IndexByte(r.Name, '/')+1:], Href: r.Link, Line: "No agents working"}
		if r.agents > 0 {
			row.Line = plural(r.agents, "agent", "agents") + " working"
		}
		switch n := orgNeedsOf(r); {
		case r.red:
			row.Pill = &uiPill{Text: "Tests failing on main", Tone: toneBad}
		case r.Going == goingPaused || r.Going == goingNoStarts:
			row.Pill = &uiPill{Text: r.Going, Tone: pillTone(r.Tone)}
			if n > 0 {
				row.Line += " · " + strconv.Itoa(n) + " need you"
			}
		case n == 1:
			row.Pill = &uiPill{Text: "1 needs you", Tone: toneWarn}
		case n > 1:
			row.Pill = &uiPill{Text: strconv.Itoa(n) + " need you", Tone: toneWarn}
		default:
			row.Pill = &uiPill{Text: r.Going, Tone: pillTone(r.Tone)}
		}
		if !r.hasData {
			row.Line = ""
		}
		rows = append(rows, row)
	}
	return rows
}

// Shapes says whether the held card shows shapes where its parts come: not
// once the check failed, as nothing is coming.
func (g orgGroup) Shapes() bool { return g.Held && !g.failed }

// FindShow are Find's Show choices, switched off while the list is checked,
// as the rest of Find is.
func (d orgData) FindShow() *uiChoices {
	c := d.ShowChoices()
	if len(d.Checking) > 0 {
		for i := range c.Items {
			c.Items[i].Disabled = true
		}
	}
	return c
}

// Again is the failed check's Try again: the page the person is on, with
// what they searched or picked.
func (d orgData) Again() string { return d.View.href() }

// StatusCard is the card that opens the page: the answer, its one line and
// the one filled button, which opens the repository that needs people most.
func (d orgData) StatusCard() *uiStatus {
	a := d.Answer
	c := &uiStatus{ID: "answer", Title: a.Lead, Text: strings.TrimSpace(a.Rest + " " + a.Still), Tone: toneWarn}
	if a.OpenRepo == "" {
		c.Tone = toneOK
		if d.Loading > 0 {
			c.Tone = ""
		}
		return c
	}
	c.Action = &uiAction{Label: "Open " + a.OpenRepo, Href: a.OpenLink, Primary: true}
	return c
}

// NeedsRows are the "Needs you" lines for the shared rows.
func (d orgData) NeedsRows(list []orgNeed) []uiRow {
	rows := make([]uiRow, 0, len(list))
	for _, n := range list {
		rows = append(rows, uiRow{Title: n.Text, Href: n.Link})
	}
	return rows
}

// BudgetNotice is the usage budget hold, with its one link.
func (d orgData) BudgetNotice() *uiNotice {
	b := d.BudgetHeld
	return &uiNotice{Tone: toneWarn, Text: b.Title + ". " + b.Text, Action: &uiAction{Label: "See the budget", Href: b.Href}}
}

// NoDBNotice says the wait times need a database.
func (o orgStats) NoDBNotice() *uiNotice {
	n := &uiNotice{Tone: toneWarn, Text: "Wait times and suggestions need a database. Without one, Mergepace can't keep the numbers they're made from. Whoever runs this server sets DATABASE_URL."}
	if o.HostingDoc != "" {
		n.Action = &uiAction{Label: "How ↗", Href: o.HostingDoc}
	}
	return n
}

// PartsTable is "Where the time went", one row per waiting part.
func (o orgStats) PartsTable() *uiTable {
	t := &uiTable{Label: "Waiting for", RowHead: true, Head: []string{"Waiting for", "Time and share of all waiting"}}
	for _, p := range o.Parts {
		label := p.Hours + " · " + p.Share
		t.Rows = append(t.Rows, []template.HTML{cellText(p.Name), cellBar(p.Seconds, p.Max, label, p.Biggest)})
	}
	return t
}

// orgGaps is a group's "3 repositories miss required files" line with the
// repositories it names folded under it (docs/design/projects, "Finding the
// gaps" › Organization and project). A warning only: it blocks nothing.
type orgGaps struct {
	Title string
	Rows  []uiRow
}

// withRulesGaps fills the "Rules" column of the repositories on the page
// and each group's line about missing required files, for a person who may
// see them: live code host write on a repository of the group (the Setup
// rows' own rule, levelCoverageSeen). It reads only what is saved: the
// saved rules at each level and each repository's last Setup result
// (Setup.Latest), the same data as the Setup rows. Nothing is read from the
// code host per repository, and a repository whose rules or Setup result
// can't be read shows "—" and is left out of the count (never counted as
// missing).
func (s *Server) withRulesGaps(ctx context.Context, r *http.Request, d *orgData) {
	if s.Settings == nil {
		return
	}
	ctx = keptIDsOnly(ctx)
	var login string
	var id int64
	if s.Auth != nil {
		u := s.Auth.Current(r)
		if u == nil {
			return
		}
		login, id = u.Login, u.ID
	}
	server := agentrules.Server(s.serverAgentRules())
	for i := range d.Groups {
		g := &d.Groups[i]
		if mayInviteTo(ctx, s, r, g.owner, g.Plain) {
			g.Invite = g.Link + "/people?open=people"
		}
		if !s.orgGroupWritable(ctx, g.all, login, id) {
			continue
		}
		g.Rules = true
		for j := range g.Rows {
			g.Rows[j].Rules = s.orgRulesCell(ctx, g.Rows[j].Name, server, login, id)
		}
		g.Gaps = s.orgGroupGaps(ctx, g.all)
	}
}

// mayInviteTo says whether the person on r sees Invite people for the
// workspace of owner, by the roles its own page goes by (mayInvite); never
// for the one plain list, which has no such button.
func mayInviteTo(ctx context.Context, s *Server, r *http.Request, owner string, plain bool) bool {
	if plain || s.Auth == nil || !s.levelsOn(ctx) {
		return false
	}
	c := &levelCall{db: s.levelsStore()}
	if c.db == nil || s.readOrgLevel(ctx, r, c, owner) != nil {
		return false
	}
	return mayInvite(ctx, s, r, c, s.canEditLevel(ctx, r, c.target, false).OK)
}

// orgGroupWritable says login has live code host write on one of the first
// levelRulesAsked repositories of the group (with sign-in off, everyone).
func (s *Server) orgGroupWritable(ctx context.Context, repos []string, login string, id int64) bool {
	if s.Auth == nil {
		return true
	}
	for _, repo := range repos[:min(len(repos), levelRulesAsked)] {
		if s.liveWrite(ctx, repo, login, id, false) == nil {
			return true
		}
	}
	return false
}

// orgRulesCell is what repo gets, by level: "Org 3 · Project 1 · Here 2",
// "Basic rules only" (or "Server rules only" when the server's own are
// changed), "—" when its rules can't be read. It mirrors the viewer's
// read-level answer: on a repository that isn't private, the organization's
// and project's rules count only for a viewer with live write there.
func (s *Server) orgRulesCell(ctx context.Context, repo string, server agentrules.Level, login string, id int64) string {
	lv, ok := s.rulesLevels(ctx, repo, server)
	if !ok {
		return "—"
	}
	rules := agentrules.ForAnswers(agentrules.Stack(lv...))
	above := func(r agentrules.Rule) bool {
		return r.From.Level == agentrules.LevelOrganization || r.From.Level == agentrules.LevelProject
	}
	if slices.ContainsFunc(rules, above) {
		private, known := s.repoPrivate(ctx, repo)
		if !(known && private) && (s.Auth == nil || s.liveWrite(ctx, repo, login, id, false) != nil) {
			rules = slices.DeleteFunc(slices.Clone(rules), above)
		}
	}
	if text, only := onlyServerRules(rules); only {
		if strings.HasPrefix(text, "Only the basic rules") || text == "No rules apply here yet." {
			return "Basic rules only"
		}
		return "Server rules only"
	}
	var org, project, here int
	for _, r := range rules {
		switch r.From.Level {
		case agentrules.LevelOrganization:
			org++
		case agentrules.LevelProject:
			project++
		case agentrules.LevelRepository:
			here++
		}
	}
	var parts []string
	for _, p := range []struct {
		from string
		n    int
	}{{"from the workspace", org}, {"from the group", project}, {"of its own", here}} {
		if p.n > 0 {
			parts = append(parts, strconv.Itoa(p.n)+" "+p.from)
		}
	}
	if len(parts) == 0 {
		return "Basic rules only"
	}
	return "Rules: " + strings.Join(parts, ", ")
}

// orgGroupGaps is the group's "N repositories miss required files" line
// from each repository's saved Setup result, the count levelCoverage makes
// for a level's page. Nil when none misses a file.
func (s *Server) orgGroupGaps(ctx context.Context, repos []string) *orgGaps {
	if s.Setup == nil {
		return nil
	}
	var rows []uiRow
	for _, repo := range repos[:min(len(repos), levelCoverageMax)] {
		saved, checked, ok := s.Setup.Latest(repo)
		if !ok || checked.IsZero() {
			continue
		}
		if files, ok := s.requiredMissing(ctx, repo, saved); ok && len(files) > 0 {
			rows = append(rows, uiRow{Title: repo, Href: setupAt(repo), Line: "Missing: " + strings.Join(files, ", ")})
		}
	}
	if len(rows) == 0 {
		return nil
	}
	return &orgGaps{Title: plural(len(rows), "repository", "repositories") + " miss required files", Rows: rows}
}
