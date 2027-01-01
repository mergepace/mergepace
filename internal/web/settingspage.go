package web

// The Settings page (docs/design/lean, "Pages"): what reaches a person and
// how they sign in, then the repository they came from, then help. Every row
// opens its side panel (panelroutes.go), and settingsPanel below fills the
// ones that hold more than a setting: the account, the emails and digests,
// recent changes, setup, the data and Stop using. Account, Setup, Stop using
// and the digest's page lead here from their old addresses. The plan, which
// the website and the cap's notices link to (#plan), is a section of its own
// on a server that sells plans.

import (
	"context"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/planpick"
	"github.com/mergepace/mergepace/internal/setupcheck"

	"github.com/mergepace/mergepace/internal/web/help"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/weekrows"
	"github.com/mergepace/mergepace/internal/web/yoursettings"
)

// settingsView is the Settings page: sections of rows, and the plan's.
type settingsView struct {
	Head     ui.PageHead
	Notice   *uiNotice
	You      *ui.Features
	Plan     *ui.Section
	Here     *ui.Features
	HereHint string
	// HereLink leads from Settings, opened from a repository, to the
	// repository's own page.
	HereLink *ui.Action
	Help     *ui.Features
	// OfRepo marks the repository's own page, which is no Settings.
	OfRepo bool
}

// repoPanels are the panels of a repository's own page (/r/{owner}/{name}/setup):
// they left Settings, which holds only what is the person's.
var repoPanels = []string{"setup", "changes", "data", "leave"}

// settingsAt is the address of panel's page, open: the repository's own page
// for its Setup, changes, data and Stop using; otherwise Settings, with repo
// as the one it was opened from, or the person's with "".
func settingsAt(repo, panel string) string {
	if validRepo(repo) && slices.Contains(repoPanels, panel) {
		return repoPath(repo) + "/setup?open=" + panel
	}
	if !validRepo(repo) {
		return "/settings?open=" + panel
	}
	return "/settings?repo=" + repo + "&open=" + panel
}

// setupAt is repo's setup, where every "finish setup" leads.
func setupAt(repo string) string { return settingsAt(repo, "setup") }

// changesAt is what changed in repo, each change with its Undo.
func changesAt(repo string) string { return settingsAt(repo, "changes") }

// settingsMovedTo leads an old address to to (settingsAt), with the rest of
// its query.
func settingsMovedTo(w http.ResponseWriter, r *http.Request, to string) {
	q := r.URL.Query()
	q.Del("open")
	q.Del("repo")
	if rest := q.Encode(); rest != "" {
		to += "&" + rest
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// settingsRepo is the repository the page names (?repo=, from the app bar
// on its pages), when the person may open it, asked as every repository
// page asks (canSee); "" otherwise, so the page names nothing they can't.
// The request for a panel about the person says it in the address of the
// page it is on.
func (s *Server) settingsRepo(r *http.Request) string {
	q := r.URL.Query()
	if r.URL.Path != "/settings" {
		if at, err := url.Parse(hxBackTo(r)); err == nil && at.Path == "/settings" {
			q = at.Query()
		}
	}
	repo := s.cleanRepo(q.Get("repo"))
	if !validRepo(repo) || s.companyOnly(r) || !s.canSee(r, repo) {
		return ""
	}
	return repo
}

// companyOnly says the session on r signed in only through a company: it has
// no repositories, and Settings holds its account alone.
func (s *Server) companyOnly(r *http.Request) bool {
	who, ok := s.accountWho(r)
	return ok && who.companyOnly()
}

// settingsPage is GET /settings.
func (s *Server) settingsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	repo := s.settingsRepo(r)
	if open := r.URL.Query().Get("open"); repo != "" && slices.Contains(repoPanels, open) && r.Method == http.MethodGet {
		// Their old address, from before they left Settings.
		settingsMovedTo(w, r, settingsAt(repo, open))
		return
	}
	if repo != "" {
		s.rememberRepo(w, r, repo)
	}
	v := &settingsView{Head: ui.PageHead{Title: "Settings", Line: "What reaches you, and how do you sign in?"}}
	if repo == "" && r.URL.Query().Get("repo") != "" {
		v.Notice = uiMsg{}.Warn("You can't open that repository, or Mergepace can't check it just now. Below is what is yours.")
	}
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	for _, sec := range featurelist.Sections(featurelist.Settings) {
		out := settingsSection(ctx, s, r, panelSpot{from: repo}, sec)
		if sec.Name == "You" {
			v.You = &out
		} else {
			v.Help = &out
		}
	}
	if s.Plans.Provider != nil && !s.companyOnly(r) {
		v.Plan = s.settingsPlanSection(w, r)
	}
	if repo != "" {
		v.HereHint = "Setup, what changed, its data and Stop using Mergepace are on the page of " + repo + "."
		v.HereLink = &ui.Action{Label: "Open " + repo, Href: repoPath(repo) + "/setup"}
	}
	d := s.page(r, pageData{Title: "Settings", Repo: repo, Help: settingsGuides[r.URL.Query().Get("open")], SettingsView: v})
	if d.Help == "" {
		d.Help = "/docs/how-to/settings"
	}
	if repo != "" { // paused and away show here too
		d.Pause, d.Away = s.pauseBannerFor(r, repo, false), s.awayBlockFor(r, repo)
		if d.Away != nil {
			d.Away.NoLink = true
		}
	}
	s.render(w, "settingspage", "layout.html", d)
}

// settingsSection is sec's rows at sp for the person on r, those there is
// something of here only.
func settingsSection(ctx context.Context, s *Server, r *http.Request, sp panelSpot, sec featurelist.Section) ui.Features {
	pv := &panelValues{s: s, r: r, ctx: ctx, sp: sp, base: s.Config} // no row here says a setting
	out := panels.Rows(sec, pv, sp.at(sec.Features[0]))
	rows := out.Rows[:0]
	for i, f := range sec.Features {
		if _, ok := sp.feature(ctx, s, f.ID); ok && settingsHas(s, r, f.ID) {
			settingsRow(ctx, s, r, sp, f, &out.Rows[i])
			rows = append(rows, out.Rows[i])
		}
	}
	out.Rows = rows
	return out
}

// repoSetupPage is GET /r/{owner}/{name}/setup: the repository's own light
// page, with Setup, what changed here, its data and Stop using Mergepace. The
// frame comes from what is saved; each panel reads behind its own row.
func (s *Server) repoSetupPage(w http.ResponseWriter, r *http.Request, repo string) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
	defer cancel()
	v := &settingsView{OfRepo: true, Head: ui.PageHead{Title: "Setup for " + repo, Line: "What is left to set up here, what changed, and how to stop."}}
	sp := panelSpot{repo: repo, base: repoPath(repo)}
	for _, sec := range featurelist.Sections(featurelist.Repository) {
		out := settingsSection(ctx, s, r, sp, sec)
		out.Title, v.Here = repo, &out
	}
	d := s.page(r, pageData{Title: "Setup for " + repo, Repo: repo, Help: settingsGuides[r.URL.Query().Get("open")], SettingsView: v})
	if d.Help == "" {
		d.Help = "/docs/reference/setup-in-detail"
	}
	d.Pause, d.Away = s.pauseBannerFor(r, repo, false), s.awayBlockFor(r, repo)
	if d.Away != nil {
		d.Away.NoLink = true
	}
	s.render(w, "settingspage", "layout.html", d)
}

// settingsGuides are the guides of the panels that have one of their own, for
// the Help link while they are open.
var settingsGuides = map[string]string{
	"told": "/docs/how-to/get-told-on-github", "signin": "/docs/what-mergepace-keeps", "delme": "/docs/what-mergepace-keeps",
	"setup": "/docs/reference/setup-in-detail", "leave": "/docs/how-to/stop-using", "changes": "/docs/how-to/see-and-undo-a-change",
}

// settingsHas leaves out what there is nothing of here: an account, on a
// server without sign-in.
func settingsHas(s *Server, r *http.Request, id string) bool {
	if id != "signin" && id != "delme" {
		return true
	}
	_, ok := s.accountWho(r)
	return ok
}

// settingsRow says in f's row what is in force, from what is kept.
func settingsRow(ctx context.Context, s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, row *ui.Row) {
	word := func(value string) { row.Value = value }
	switch f.ID {
	case "told":
		_, person := s.notifyPerson(r)
		if card := newEmailCard(ctx, s, person, nil); card != nil {
			yoursettings.Email(card.Saved, card.Off || person == 0).Put(row)
		}
	case "signin":
		places := -1
		if s.Auth != nil && s.Auth.CanSignOutEverywhere() {
			if list, err := s.Auth.SignIns(ctx, r); err == nil {
				places = len(list)
			}
		}
		yoursettings.SignedIn(s.user(r), places).Put(row)
		if places < 0 {
			word("Open")
		}
	case "delme":
		word("Delete")
	case "changes":
		word("Open")
		if rc := s.recentChangesFor(ctx, sp.repo); rc != nil && rc.Problem == "" {
			var at []time.Time
			for _, c := range rc.List {
				at = append(at, c.At)
			}
			yoursettings.Changed(at, s.Now(), len(at) < recentChangesKept).Put(row)
		}
	case "setup":
		word("Open")
		if s.Setup != nil {
			st, known := s.frameSetupState(ctx, sp.repo)
			say := yoursettings.Setup(known, st.Count)
			if own := hostInfo(s.Router, sp.repo); own != nil && !known {
				say = yoursettings.Say{Value: "Not yet", Line: "Mergepace can't check " + own.Title + " yet. Everything else works without it."}
			}
			say.Put(row)
		}
	case "data":
		word("Download")
	case "leave":
		word("Stop")
	case "down":
		word("Read")
	case "help":
		word("Open")
	}
}

// panelBodyKey holds what a handler drew for the panel of the page it answers
// with (settingsAgain).
type panelBodyKey struct{}

// settingsAgain answers a form posted without script with Settings (or, for
// the repository's own panels, its page), panel id open: res is what the press did, and body the panel's own content where the
// handler drew it with more to say than the panel by itself ("" otherwise).
func settingsAgain(s *Server, w http.ResponseWriter, r *http.Request, repo, id string, res panels.Result, body template.HTML) {
	ctx := context.WithValue(r.Context(), panelResultKey{}, res)
	if body != "" {
		ctx = context.WithValue(ctx, panelBodyKey{}, body)
	}
	page := r.Clone(ctx)
	page.Method, page.Body, page.ContentLength = http.MethodGet, http.NoBody, 0
	page.Form, page.PostForm = nil, nil
	page.URL, _ = url.Parse(settingsAt(repo, id))
	page.RequestURI = page.URL.RequestURI()
	if slices.Contains(repoPanels, id) && validRepo(repo) {
		s.repoSetupPage(w, page, repo)
		return
	}
	s.settingsPage(w, page)
}

// drawn is a part of page's templates as a panel's body; a template that
// fails is logged and says so in the panel.
func drawn(s *Server, p *ui.Panel, page, name string, data any) template.HTML {
	body, err := s.partial(page, name, data)
	if err != nil {
		s.Log.Error("drawing a panel of Settings", "panel", p.ID, "part", name, "err", err)
		p.Problem = "Mergepace can't show this just now. Try again in a minute."
	}
	return body
}

// panelPage is r as a page of repo's of its own ("/setup"), without the
// panel's own words in the query, for what the panel's body is drawn from.
func panelPage(r *http.Request, path string) *http.Request {
	at := r.Clone(r.Context())
	q := r.URL.Query()
	q.Del("open")
	q.Del("repo")
	at.URL = &url.URL{Path: path, RawQuery: q.Encode()}
	return at
}

// settingsPanel fills f's panel, one of Settings.
func settingsPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, at panels.Page, p *ui.Panel) {
	settingsRow(ctx, s, r, sp, f, p.Row)
	body, given := r.Context().Value(panelBodyKey{}).(template.HTML)
	switch f.ID {
	case "told":
		toldPanel(ctx, s, r, sp, p)
	case "signin":
		if who, ok := s.accountWho(r); ok && !given {
			body = signInBody(s, r, p, who)
		}
		p.Body, p.Final = body, false
		if l := s.appSettingsURL(); l != "" && !s.companyOnly(r) {
			p.Rows = []ui.Row{{Title: "Your " + hostName + " account", Line: "Mergepace sees only the repositories you allow.", Action: &ui.Action{Label: "Manage on " + hostName, Href: l}}}
			p.RowsLast = true
		}
	case "delme":
		deletePanel(s, r, at, p, body)
	case "changes":
		changesPanel(ctx, s, r, sp, at, p)
	case "setup":
		p.About = "Is Mergepace set up?"
		if !given {
			body = drawn(s, p, "setup", "setuppart", s.setupView(panelPage(r, repoPath(sp.repo)+"/setup"), sp.repo, setupProblem{}))
		}
		p.Body = body
	case "data":
		p.About = "The Report's numbers, as one JSON file."
		// The Report has the file once its numbers are read.
		p.Save = &ui.Action{Label: "Download it on the Report", Href: weekrows.At(repoPath(sp.repo), 0, "download")}
	case "leave":
		if !given {
			body = drawn(s, p, "stopusing", "stopblock", leavePage(ctx, s, r, sp.repo))
		}
		p.Body, p.Final = body, false
		if !given && !panelWaits(r) { // who may delete the organization's data
			panelLive(s, r, at.Panel(f.ID), p)
		}
	case "down":
		p.Save = &ui.Action{Label: "Open the guide", Href: "/docs/how-to/when-mergepace-is-down"}
	case "help":
		p.Rows = s.settingsHelp(r)
		if l := s.reportURL(r); l != "" {
			p.Save = &ui.Action{Label: "Report a problem", Href: l}
		}
	}
}

// deletePanel lists what goes with the account (goes, when the handler that
// refused drew it) and asks for its name. The handler checks the name and
// asks for a new sign-in again.
func deletePanel(s *Server, r *http.Request, at panels.Page, p *ui.Panel, goes template.HTML) {
	who, ok := s.accountWho(r)
	if !ok {
		p.Locked = "This server has no sign-in, so there is no account to delete."
		return
	}
	// What goes was read by the press that was refused: not again.
	v := &accountView{Login: who.Login, CanDelete: s.accountStore() != nil}
	if goes == "" || who.companyOnly() {
		v = s.newAccountView(r, who)
	}
	s.methodsOn(r, who, v, false)
	if !v.CanDelete || v.Login == "" {
		p.Locked = "Deleting your account needs Mergepace's database, and this server has none, or it can't be read just now. Ask whoever runs it."
		return
	}
	if goes == "" {
		goes = drawn(s, p, "account", "deletegoes", v)
	}
	p.Body, p.BodyFirst = goes, true
	p.Fields = []ui.PanelField{{Name: confirmFields["account"].field, Label: "Type " + v.Login + " to delete it", Wrong: p.Problem != ""}}
	p.Save = &ui.Action{Label: "Delete my account", Post: confirmFields["account"].post, Fields: []ui.Field{{Name: panelField, Value: at.Self}}}
}

// signInBody is who is signed in and how: the sign-ins, where they are signed
// in, and Sign out everywhere, each answering in its own place (account.go).
func signInBody(s *Server, r *http.Request, p *ui.Panel, who accountWho) template.HTML {
	v := s.newAccountView(r, who)
	q := r.URL.Query()
	if n, ok := signedOutNotes[q.Get("signed-out")]; ok {
		v.SignedOut, v.SignOutFailed = n.line, n.failed
	}
	v.EverywhereOpen = q.Get("everywhere") == "1"
	s.methodsOn(r, who, v, true)
	return drawn(s, p, "account", "signinpanel", v)
}

// toldPanel is what reaches the person: their emails, the digest of their
// repositories, and, from a repository, going away, its status issue and
// where its digest is sent.
func toldPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, p *ui.Panel) {
	p.About, p.Locked = "", ""
	_, person := s.notifyPerson(r)
	card := newEmailCard(ctx, s, person, nil)
	if card != nil && person == 0 {
		card.Off = true
	}
	if card != nil && p.Problem != "" {
		card.Problem, p.Problem = p.Problem, ""
	}
	p.Body = drawn(s, p, "needs", "emailme", pageData{Notes: &notesPage{Email: card}})
	if _, on := s.connectables().Lookup(digest.Name); on {
		fold := map[string]any{"ID": "your-digest", "Title": "Your digest", "Hint": "What happened since the last daily digest, in numbers", "Class": "ui-fold",
			"Href": "/account/digest/part", "Show": "/account/digest/part"}
		if r.URL.Query().Get("digest") == "1" {
			fold["Open"] = true
			fold["Body"] = drawn(s, p, "digest", "digest-part", s.keptView("", s.myReposNow(r), "/account/digest/part"))
		}
		p.Body += drawn(s, p, "needs", "lazyfold", fold)
	}
	if sp.from == "" {
		return
	}
	admin := s.canEdit(ctx, r, sp.from)
	p.RowsLast = true
	p.Rows = append(p.Rows, awayRow(s, r, sp.from, admin))
	if row, ok := statusIssueRow(s, sp.from, admin); ok {
		p.Rows = append(p.Rows, row)
	}
	if card := s.digestCard(r, sp.from, admin); card != nil {
		p.Body += drawn(s, p, "settingspage", "digest-card", card)
	}
}

// awayRow is going away from repo, which has its own dialog on Today.
func awayRow(s *Server, r *http.Request, repo string, admin bool) ui.Row {
	away := ui.Row{Title: "Go away", Line: "Only urgent alerts until the day you pick. Nothing gets looser: rules and budgets stay as they are."}
	switch b := s.awayBlockFor(r, repo); {
	case b != nil && b.On:
		away.Line = "Away until " + b.Day + ". Only urgent alerts are sent."
		away.Action = &ui.Action{Label: "Open", Href: repoPath(repo) + "/today", Aria: "Open Go away"}
	case admin && b != nil && b.Form:
		away.Action = &ui.Action{Label: "Set dates", Href: awayOpenHref(repo)}
	default:
		away.Line += " " + onlyAdmins
	}
	return away
}

// statusIssueRow is whether Mergepace keeps an issue in repo with what is
// stuck. The repository's settings file says so: an admin's press opens a
// pull request that turns it on.
func statusIssueRow(s *Server, repo string, admin bool) (ui.Row, bool) {
	if !s.statusIssuesOn() {
		return ui.Row{}, false
	}
	a, known := s.statusIssue.getAlerts(repo)
	row := ui.Row{Title: "An issue on " + hostName, Line: "One issue in " + repo + " that says what is stuck, kept up to date.", Value: "Off"}
	switch {
	case !known || a.On == setupcheck.NotRead:
		row.Value = ""
		row.Line += " Mergepace hasn't read yet whether it is on."
	case a.On == setupcheck.Yes:
		row.Value = "On"
		row.Line += " " + config.FileName + " turns it on."
	case admin:
		row.Action = &ui.Action{Label: "Turn it on", Href: setupAt(repo) + "#setup-" + setupcheck.KeyStatusIssue, Aria: "Turn on the issue on " + hostName}
	default:
		row.Line += " " + onlyAdmins
	}
	return row, true
}

// changesPanel is the last changes in the repository, the newest of each
// setting with Undo: the panel's own save path puts it back (panelSave.undo),
// with every check and the "Looser:" question.
func changesPanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, at panels.Page, p *ui.Panel) {
	rc := s.recentChangesFor(ctx, sp.repo)
	switch {
	case rc == nil:
		p.Locked = "This server keeps no history of settings: it has no database."
		return
	case rc.Problem != "":
		p.Problem = rc.Problem
		return
	case len(rc.List) == 0:
		p.Now = rc.None
		return
	}
	may := s.canEdit(ctx, r, sp.repo)
	var more []ui.Row
	for i, c := range rc.List {
		row := ui.Row{Title: c.What + ": " + c.Change, Times: true, LineHTML: cells(cellText(c.Who+" · "), when(c.At))}
		if c.Restore != "" && may {
			back := url.Values{"s." + c.Setting: {strconv.FormatInt(c.Version, 10)}}
			if c.Rule != "" {
				back.Set("r."+c.Setting, c.Rule) // that one rule, no other
			}
			row.Action = &ui.Action{Label: "Undo", Aria: "Undo: " + c.What + " " + c.Change, Post: at.Post, Target: "#panel",
				Fields: []ui.Field{{Name: panels.UndoField, Value: back.Encode()}}}
		}
		if i < recentChangesShown {
			p.Rows = append(p.Rows, row)
		} else {
			more = append(more, row)
		}
	}
	if len(more) > 0 {
		p.Body = drawn(s, p, "settingspage", "rows-more", more)
	}
	if !may {
		p.Locked = onlyAdmins
	}
}

// changesUndo is the feature whose panel puts back any setting: What changed
// here lists them all.
func changesUndo(f featurelist.Feature) featurelist.Feature {
	for _, d := range levels.Defs() {
		f.Asks = append(slices.Clip(f.Asks), featurelist.Ask{Key: string(d.Setting)})
	}
	return f
}

// settingsPlanSection is each workspace's plan. A plan picked on the website
// (internal/planpick) comes first, and is forgotten once shown.
func (s *Server) settingsPlanSection(w http.ResponseWriter, r *http.Request) *ui.Section {
	var picked plans.Choice
	secure := s.pwSecure(r)
	if ck, err := r.Cookie(planpick.CookieName(secure)); err == nil {
		picked, _ = planpick.Read(s.Plans.Provider, ck.Value, s.Now())
	}
	rows, pickedShown := s.settingsPlan(r, picked)
	if pickedShown {
		setPickedPlan(w, secure, "", -1)
	}
	body, err := s.partial("settingspage", "rows", rows)
	if err != nil {
		s.Log.Error("settings page", "section", "plan", "err", err)
	}
	return &ui.Section{ID: "plan", Title: "Plan", Line: "Each workspace's plan and its merged agent pull requests this month. Only an admin of the account its code is in can change its plan.", Body: body}
}

// settingsHref is the app bar's Settings link: naming the repository the
// person is on, so its Repository section shows.
func settingsHref(repo string) string {
	if !validRepo(repo) {
		return "/settings"
	}
	return "/settings?repo=" + url.QueryEscape(repo)
}

// onlyAdmins is said where a row's change is for the repository's admins.
const onlyAdmins = "Only the repository's admins can change this. Ask one of them."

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

// settingsHelp is what the help panel lists.
func (s *Server) settingsHelp(r *http.Request) []uiRow {
	rows := []uiRow{
		{Title: "Read the docs", Line: "Guides for every page of the app.", Action: &uiAction{Label: "Open docs", Href: "/docs"}},
		{Title: "What's new", Line: "What changed in Mergepace, week by week.", Action: &uiAction{Label: "Open", Href: "/docs/whats-new"}},
	}
	if _, id := s.userID(r); s.Auth != nil && id > 0 {
		// Every signed-in person gets the row: the page shows only the
		// workspaces they're an admin of.
		rows = append(rows, uiRow{Title: "Help from Mergepace", Line: "What whoever runs Mergepace did in the workspaces you're an admin of, and why.",
			Action: &uiAction{Label: "Open", Href: help.FromPath}})
	}
	if !s.Hosted && s.serverAdmin(r) {
		rows = append(rows, uiRow{Title: "Workspaces on this server", Line: "Who uses it and how close each is to its limits. Only whoever runs this server sees this.",
			Action: &uiAction{Label: "Open", Href: "/admin/workspaces", Aria: "Open the workspaces on this server"}})
	}
	return rows
}
