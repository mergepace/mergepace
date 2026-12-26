package web

// The Settings page (docs/design/app, "Screens › Settings"; mockup
// Settings.dc.html; #198): one page from the app bar, in sections:
// Notifications, Account, Workspace (each of the person's workspaces,
// leading to its Settings › Workspace page, #235), Plan (only where a plan
// provider is set), Repository (export, stop using), Server (admins of a
// self-hosted server) and Help. Each row leads to the page or dialog that already does it
// (the account page, Needs you, the digest, Going away, Stop using, the
// server admin page), so every confirmation stays where it is and nothing
// new is decided here. It reads what is kept (kept access, saved settings
// and counts) and asks only what every repository page asks (canSee,
// canEdit).

import (
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/planpick"

	"github.com/mergepace/mergepace/internal/web/help"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// settingsView is the Settings page.
type settingsView struct {
	Head     ui.PageHead
	Sections []settingsSection
}

// settingsSection is one section: its link in the list and its card.
type settingsSection struct {
	ID, Name string
	Section  ui.Section
}

// settingsRepo is the repository the page names (?repo=, from the app bar
// on its pages), when the person may open it, asked as every repository
// page asks (canSee); "" otherwise, so the page names nothing they can't.
func (s *Server) settingsRepo(r *http.Request) string {
	repo := s.cleanRepo(r.URL.Query().Get("repo"))
	if !validRepo(repo) || !s.canSee(r, repo) {
		return ""
	}
	return repo
}

// settingsPage is GET /settings.
func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	repo := s.settingsRepo(r)
	d := s.page(r, pageData{Title: "Settings", Repo: repo, Help: "/docs/how-to/settings"})
	v := &settingsView{Head: ui.PageHead{Title: "Settings"}}
	add := func(id, name, line string, rows []uiRow) {
		body, err := s.partial("settingspage", "rows", rows)
		if err != nil {
			s.Log.Error("settings page", "section", id, "err", err)
		}
		v.Sections = append(v.Sections, settingsSection{ID: id, Name: name,
			Section: ui.Section{ID: id, Title: name, Line: line, Body: body}})
	}
	admin := repo != "" && s.canEdit(r.Context(), r, repo)
	add("notifications", "Notifications", "What reaches you, and how.", s.settingsNotifications(r, repo, admin))
	who := s.user(r)
	accountLine := "This server has no sign-in, so there is no account to change."
	if who != "" {
		accountLine = "Signed in as " + who + "."
	}
	add("account", "Account", accountLine, settingsAccount(who, d.Head.SettingsURL))
	add("workspace", "Workspace", "Each workspace's name and address, connected accounts and plan, and deleting it.", s.settingsWorkspaces(r, d))
	if s.Plans.Provider != nil {
		// A plan picked on the website (internal/planpick) comes first,
		// and is forgotten once shown.
		var picked plans.Choice
		secure := s.pwSecure(r)
		if ck, err := r.Cookie(planpick.CookieName(secure)); err == nil {
			picked, _ = planpick.Read(s.Plans.Provider, ck.Value, s.Now())
		}
		rows, pickedShown := s.settingsPlan(r, picked)
		if pickedShown {
			setPickedPlan(w, secure, "", -1)
		}
		add("plan", "Plan", "Each workspace's plan and its merged agent pull requests this month. Only a workspace's admins can change its plan.", rows)
	}
	repoLine := "Open Settings from a repository's page to download its data or stop using Mergepace there."
	if repo != "" {
		repoLine = repo
	}
	add("repository", "Repository", repoLine, settingsRepository(repo, admin))
	if !s.Hosted && s.serverAdmin(r) {
		add("server", "Server", "Only whoever runs this server sees this.", []uiRow{
			{Title: "Workspaces on this server", Line: "Who uses it and how close each is to its limits.", Action: &uiAction{Label: "Open", Href: "/admin/workspaces"}}})
	}
	add("help", "Help", "Guides and support.", s.settingsHelp(r))
	d.SettingsView = v
	s.render(w, "settingspage", "layout.html", d)
}

// settingsHref is the app bar's Settings link: naming the repository the
// person is on, so its Repository section shows.
func settingsHref(repo string) string {
	if !validRepo(repo) {
		return "/settings"
	}
	return "/settings?repo=" + url.QueryEscape(repo)
}

// settingsWorkspacesMax is the most workspaces Settings › Workspace lists.
const settingsWorkspacesMax = 20

// settingsWorkspaces is the Workspace rows (#235; docs/design/workspace,
// "Screens"): each of the person's workspaces as the switcher lists them
// (d.Head.Owners, from what is kept: the page never waits on the code
// host), the one of the page they came from first, each leading to its
// Settings › Workspace page; then New workspace, for someone signed in.
// A code account in no workspace has no such page: its row says so.
func (s *Server) settingsWorkspaces(r *http.Request, d pageData) []uiRow {
	none, seen := map[string]bool{}, map[string]bool{}
	for _, repo := range d.Repos {
		o, _, _ := strings.Cut(repo, "/")
		if k := strings.ToLower(o); !seen[k] && len(seen) < headerOrgsMax {
			seen[k] = true
			if c, in := workspaceKeptIn(r.Context(), s, repo); !in {
				none[c.Link] = true
			}
		}
	}
	list := slices.Clone(d.Head.Owners)
	if len(d.Head.Path) > 0 {
		here := d.Head.Path[0].Link
		if i := slices.IndexFunc(list, func(c crumb) bool { return c.Link == here }); i > 0 {
			first := list[i]
			list = slices.Insert(slices.Delete(list, i, i+1), 0, first)
		}
	}
	var rows []uiRow
	for _, w := range list {
		if !strings.HasPrefix(w.Link, "/w/") {
			continue
		}
		if len(rows) == settingsWorkspacesMax {
			rows = append(rows, uiRow{Title: "More workspaces", Line: "Open the others from the switcher at the top."})
			break
		}
		if none[w.Link] {
			loose := uiRow{Title: w.Text, Line: "Not in a workspace yet. An owner of it can connect it from a workspace's settings, or start a new workspace with it."}
			if d.Head.NewOrg != "" {
				loose.Action = &uiAction{Label: "New workspace", Href: d.Head.NewOrg, Aria: "Make a new workspace for " + w.Text}
			}
			rows = append(rows, loose)
			continue
		}
		rows = append(rows, uiRow{Title: w.Text, Line: "Name and address, connected accounts, plan, and deleting it.",
			Action: &uiAction{Label: "Open", Href: w.Link + "/settings", Aria: "Open the settings of workspace " + w.Text}})
	}
	if len(rows) == 0 {
		rows = append(rows, uiRow{Title: "No workspace yet", Line: "A workspace holds your team's repositories, people and rules."})
	}
	if d.Head.NewOrg != "" {
		rows = append(rows, uiRow{Title: "New workspace", Line: "Its name, then where its code is.", Action: &uiAction{Label: "New workspace", Href: d.Head.NewOrg}})
	}
	return rows
}

// onlyAdmins is said where a row's change is for the repository's admins.
const onlyAdmins = "Only the repository's admins can change this. Ask one of them."

func (s *Server) settingsNotifications(r *http.Request, repo string, admin bool) []uiRow {
	rows := []uiRow{{Title: "Needs you", Line: "What needs you across your repositories, and the pull requests you follow. The pill in the bar counts them.",
		Action: &uiAction{Label: "Open", Href: "/notifications"}}}
	digest := uiRow{Title: "Daily digest", Line: "What happened since the last digest time, in numbers.",
		Action: &uiAction{Label: "See it", Href: "/account/digest"}}
	if admin {
		digest.Line += " Its admins choose when it is sent."
		digest.Also = []*uiAction{{Label: "See it", Href: "/account/digest"}}
		digest.Action = &uiAction{Label: "Change", Href: repoPath(repo) + "/rules?open=" + moreJump + "#digest"}
	}
	rows = append(rows, digest)
	away := uiRow{Title: "Going away", Line: "Only urgent alerts until the day you pick. Nothing gets looser: rules and budgets stay as they are."}
	switch b := s.awayBlockFor(r, repo); {
	case repo == "":
		away.Line += " Open Settings from a repository's page to set it there."
	case b != nil && b.On:
		away.Line = "Away until " + b.Day + ". Only urgent alerts are sent."
		away.Action = &uiAction{Label: "Open", Href: repoPath(repo) + "/today"}
	case admin && b != nil && b.Form:
		away.Action = &uiAction{Label: "Set dates", Href: awayOpenHref(repo)}
	default:
		away.Line += " " + onlyAdmins
	}
	return append(rows, away)
}

// settingsAccount is the Account rows; hostSettings is where the person
// manages what Mergepace may see on the code host ("" hides the row).
func settingsAccount(who, hostSettings string) []uiRow {
	if who == "" {
		return nil
	}
	rows := []uiRow{
		{Title: "Your account", Line: "How you sign in and where you're signed in.", Action: &uiAction{Label: "Open", Href: "/account"}},
	}
	if hostSettings != "" {
		rows = append(rows, uiRow{Title: "Your " + hostName + " account", Line: "Mergepace sees only the repositories you allow.",
			Action: &uiAction{Label: "Manage on " + hostName, Href: hostSettings}})
	}
	return append(rows,
		uiRow{Title: "Sign out everywhere", Line: "Every browser, this one too, and the agent apps you connected. Asks first.",
			Action: &uiAction{Label: "Sign out everywhere", Href: "/account?open=everywhere#everywhere", Danger: true}},
		uiRow{Title: "Delete your account", Line: "Removes your sign-ins, keys and connections. Asks first and lists what goes.",
			Action: &uiAction{Label: "Delete", Href: "/account?open=delete#delete-account", Danger: true}})
}

// settingsPlan is the Plan rows: each organization of the person's
// repositories, as the account page lists them (settings_plan.go), with
// the plan picked on the website first where a row offers it
// (picked; none when its Key is ""); shown says it did.
func (s *Server) settingsPlan(r *http.Request, picked plans.Choice) (rows []uiRow, shown bool) {
	views := s.planRowsFor(r.Context(), s.repoListOf(r, true).repos)
	if picked.Key != "" {
		shown = pickedPlanFirst(views, picked)
	}
	if rows := planUIRows(views); len(rows) > 0 {
		return rows, shown
	}
	return []uiRow{{Title: "Your workspaces' plans", Line: "They show here once Mergepace can read them. Reload this page in a minute."}}, false
}

func settingsRepository(repo string, admin bool) []uiRow {
	if repo == "" {
		return nil
	}
	stop := uiRow{Title: "Stop using Mergepace here", Line: "Agents stop taking work. You choose what to delete. Asks first."}
	if admin {
		stop.Action = &uiAction{Label: "Stop", Href: repoPath(repo) + "/stop", Danger: true}
	} else {
		stop.Line += " " + onlyAdmins
	}
	return []uiRow{
		{Title: "Download its data", Line: "Its numbers and pull requests, as one file, from the Report.", Action: &uiAction{Label: "Open", Href: weekrows.At(repoPath(repo), 0, "download")}},
		stop,
	}
}

func (s *Server) settingsHelp(r *http.Request) []uiRow {
	rows := []uiRow{
		{Title: "Read the docs", Line: "Guides for every page of the app.", Action: &uiAction{Label: "Open docs", Href: "/docs"}},
		{Title: "What's new", Line: "What changed in Mergepace, week by week.", Action: &uiAction{Label: "Open", Href: "/docs/whats-new"}},
	}
	if l := s.reportURL(r); l != "" {
		rows = append(rows, uiRow{Title: "Report a problem", Line: "Tell whoever runs Mergepace what went wrong, with the page you were on.", Action: &uiAction{Label: "Report", Href: l}})
	}
	if _, id := s.userID(r); s.Auth != nil && id > 0 {
		// Every signed-in person gets the row: the page shows only the
		// workspaces they're an admin of.
		rows = append(rows, uiRow{Title: "Help from Mergepace", Line: "What whoever runs Mergepace did in the workspaces you're an admin of, and why.",
			Action: &uiAction{Label: "Open", Href: help.FromPath}})
	}
	return rows
}
