package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/par"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/several"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/wspages"
	"github.com/mergepace/mergepace/internal/wording"
)

// The pages of a workspace and what their side panels hold beside questions
// (docs/design/lean/README.md, "Pages"). The questions are the repository's
// own (panels.Build); what is here reads saved facts and hands them to the
// blocks of levels.html and people.html, whose forms post where they always
// did.

// levelPageKey holds the page a panel is drawn over, so it is read once.
type levelPageKey struct{}

func withLevelPage(r *http.Request, v *levelPage) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), levelPageKey{}, v))
}

// levelPageOver is the page kept for r's panel, nil for a panel asked for
// alone.
func levelPageOver(r *http.Request) *levelPage {
	v, _ := r.Context().Value(levelPageKey{}).(*levelPage)
	return v
}

// oldSettingsPage is GET on a workspace's old Rules and Team: Defaults, with
// the panel of what the address named (?change=, ?open=, ?audit=), after the
// check the page makes, so it never tells whether a workspace exists.
func oldSettingsPage(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if noCodeOrgOf(r) == nil && s.ownerSeen(r, r.PathValue("owner")) == "" {
			s.notFound(w, r)
			return
		}
		q, page := r.URL.Query(), "/"+orgTabDefaults
		switch {
		case q.Has("audit"):
			page = "/" + workspaceTabPath(orgTabLinked)
			q.Set("open", "ws4")
		case q.Get("change") != "":
			if id := wspages.PanelOf(levels.Setting(q.Get("change"))); id != "" {
				q.Set("open", id)
			}
		case q.Get("open") == agentRulesJump:
			q.Set("open", "addrule")
			page = "/" + orgTabKnowledge
			if q.Has("changes") {
				q.Set("open", "docs2")
			}
		case q.Has("try"):
			q.Set("open", "defaults")
		}
		q.Del("change")
		if page == "/"+orgTabDefaults && wspages.OnKnowledge(q.Get("open")) {
			page = "/" + orgTabKnowledge
		}
		movedTo(w, r, orgPageAt(r)+page, q)
	}
}

// oldProjectsPage is GET on a workspace's old Projects: Home, with the panel
// that groups its repositories.
func oldProjectsPage(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if noCodeOrgOf(r) == nil && s.ownerSeen(r, r.PathValue("owner")) == "" {
			s.notFound(w, r)
			return
		}
		q := r.URL.Query()
		q.Set("open", "group")
		movedTo(w, r, orgPageAt(r), q)
	}
}

// movedTo sends an old address on. For now only (303): a browser keeps a
// permanent redirect, and would go on to a page that an older version, put
// back, doesn't have.
func movedTo(w http.ResponseWriter, r *http.Request, to string, q url.Values) {
	if len(q) > 0 {
		to += "?" + q.Encode()
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// answerLevelPart answers a press made with script in place: the groups, the
// list of people, or the panel the press was made in. false for anything else.
func (s *Server) answerLevelPart(w http.ResponseWriter, r *http.Request, v *levelPage) bool {
	if !isHX(r) {
		return false
	}
	ctx, at := r.Context(), v.at
	switch {
	case at.projects != nil:
		v.Proj = s.buildProjectsView(ctx, r, at.c, v.CanGroup, v.Owner, at.projects)
		if at.projects.Msg != "" { // the groups on the page behind changed
			fillWorkspaceHome(ctx, s, r, v, at.c, at.repos, at.sp)
			v.Home.Swap = true
		}
		return s.renderHX(w, r, "levels", "projects-answer", v)
	case at.people != nil:
		s.fillLevelPeople(r, v, at.sp, at.people)
		peopleRows(ctx, s, r, v)
		if v.People.In == "" {
			return s.renderHX(w, r, "levels", "people", v)
		}
		sp := panelSpot{owner: at.sp.owner, base: at.sp.base()}
		f, _ := featureAt(v.People.In)
		p := buildPanel(s, withLevelPage(r, v), sp, f, panels.Result{})
		p.Row = nil
		v.People.Swap = true
		if behind, err := s.partial("levels", "people-behind", v); err == nil {
			p.Body += behind
		}
		return s.renderHX(w, r, "repo", "mp-panel", p)
	}
	return false
}

// fillWorkspacePage fills v's page from what is saved, for a level that could
// be read.
func fillWorkspacePage(ctx context.Context, s *Server, r *http.Request, v *levelPage) {
	at := v.at
	base := at.sp.base()
	switch v.Tab {
	case orgTabHome:
		v.State = nil // nothing to change here
		if at.sp.project == "" && mayInvite(ctx, s, r, at.c, v.CanEdit) {
			v.Head.Action = &ui.Action{Label: "Invite people", Href: base + "/people?open=people", Primary: true}
		}
		fillWorkspaceHome(ctx, s, r, v, at.c, at.repos, at.sp)
		if at.sp.project != "" {
			fillProjectHome(ctx, s, r, v, at.c, at.repos)
			// Its history stays readable here: a project's own changes are
			// kept at the project.
			v.Audit = s.levelAudit(ctx, r, at.c, auditPageAt(at.sp), v.CanEdit, v.Place)
		}
		v.Answer = v.Home.Answer
	case orgTabDefaults:
		fillDefaults(ctx, s, r, v)
	case orgTabKnowledge:
		fillWorkspaceKnowledge(ctx, s, r, v)
	case orgTabPeople:
		v.State = nil // the list says who may change it
		s.fillLevelPeople(r, v, at.sp, at.people)
		v.Roles = wspages.RoleRows()
		peopleRows(ctx, s, r, v)
	case orgTabLinked:
		v.State = nil // each panel says who may change what it holds
		v.Sections = workspaceRows(ctx, s, r, v, featurelist.Workspace)
	case orgTabDecisions:
		v.State = nil
		v.Decisions = s.orgDecisions(ctx, at.repos)
		v.Answer = orgDecisionsAnswer(len(at.repos))
	}
}

// peopleRows are the rows of People: those of the list's own section go in it,
// so one thing has one card.
func peopleRows(ctx context.Context, s *Server, r *http.Request, v *levelPage) {
	v.Sections = nil
	if v.People.Problem != "" {
		return
	}
	for _, sec := range workspaceRows(ctx, s, r, v, featurelist.People) {
		if sec.Title == "People" {
			v.People.Rows = sec.Rows
		} else {
			v.Sections = append(v.Sections, sec)
		}
	}
}

// ownPanels are about the workspace itself: an account that is in none (one
// that can't be read just now, too) has nothing to show in them.
var ownPanels = []string{"ws1", "ws2", "improve", "ws5"}

// workspaceRows are page p's rows, each with its value now.
func workspaceRows(ctx context.Context, s *Server, r *http.Request, v *levelPage, p featurelist.Page) []ui.Features {
	sp := panelSpot{owner: v.at.sp.owner, base: v.at.sp.base(), empty: v.at.c == nil}
	vals := &panelValues{s: s, r: r, ctx: ctx, sp: sp, base: s.Config}
	var out []ui.Features
	for _, sec := range featurelist.Sections(p) {
		sec.Features = slices.DeleteFunc(sec.Features, func(f featurelist.Feature) bool {
			_, ok := sp.feature(ctx, s, f.ID)
			return !ok || v.at.mo == nil && slices.Contains(ownPanels, f.ID) || f.ID == "improve" && len(improveRows(ctx, s, r, v)) == 0 ||
				f.ID == "plan" && v.at.c == nil && s.Plans.Provider == nil // no account, so no count
		})
		if len(sec.Features) == 0 {
			continue
		}
		rows := panels.Rows(sec, vals, sp.at(sec.Features[0]))
		for i, f := range sec.Features {
			workspaceRow(ctx, s, r, v, f, &rows.Rows[i])
		}
		out = append(out, rows)
	}
	return out
}

// improveRows is the switch of "Help improve Mergepace", for the workspace on
// v; none where the server counts nothing.
func improveRows(ctx context.Context, s *Server, r *http.Request, v *levelPage) []ui.Row {
	if v.at.mo == nil {
		return nil
	}
	return improveSwitch(s, v.at.mo).Row(ctx, s.orgPageRole(ctx, r, v.at.c, v.at.mo, false) >= access.Admin, v.at.sp.base()+"/"+workspaceTabPath(orgTabLinked))
}

// workspaceRow puts what f is now in its row, for the rows of Home, People and
// Workspace.
func workspaceRow(ctx context.Context, s *Server, r *http.Request, v *levelPage, f featurelist.Feature, row *ui.Row) {
	mo := v.at.mo
	switch f.ID {
	case "group":
		row.Value = "None"
		if v.Home != nil && v.Home.Projects > 0 {
			row.Value = plural(v.Home.Projects, "group", "groups")
		}
	case "several":
		row.Value = "Pick"
	case "newws":
		row.Value = "Add"
	case "people":
		row.Value, row.Data = "Invite", append(row.Data, ui.Field{Name: "parts", Value: "invite"}) // old links end in #invite
	case "sso":
		row.Value = "Off"
		if v.People != nil && v.People.Company != nil && v.People.Company.Set {
			row.Value, row.Tone = "On", ui.ToneOK
		}
	case "ws1":
		if mo != nil {
			row.Line, row.Value = mo.org.Name+", at "+workspaceSlugPath(mo.org.Slug)+".", mo.org.Name
		}
	case "ws2":
		if mo != nil {
			_, uid := s.userID(r)
			var names []string
			for _, a := range mo.accounts {
				names = append(names, accountWords(a, orgServed(v.at.c, a.Host), uid))
			}
			row.Value = strconv.Itoa(len(names))
			if len(names) > 0 {
				row.Line = upperFirst(strings.Join(names[:min(len(names), 3)], ", ")) + "."
			} else {
				row.Value, row.Tone = "Connect one", ui.ToneWarn
			}
		}
	case "plan":
		if v.at.c == nil {
			row.Line, row.Value = s.planWithoutAccount()
			row.Line += "."
			break
		}
		var c orglimits.CapState
		if s.OrgCapState != nil {
			c = s.OrgCapState(ctx, v.at.c.target.Owner, s.Now())
		}
		row.Value = capValue(c)
		if line := capLine(c); line != "" {
			row.Line = upperFirst(line) + "."
			if c.Near || c.Slowed || c.Unread {
				row.Tone = ui.ToneWarn
			}
		}
	case "ws4":
		row.Value = "Download"
	case "improve":
		if rows := improveRows(ctx, s, r, v); len(rows) > 0 {
			row.Line, row.Value = rows[0].Line, rows[0].Value
		}
	case "ws5":
		row.Value = "Delete"
	}
}

// fillDefaults fills Defaults: each default with how many of the
// repositories the person sees differ from it.
func fillDefaults(ctx context.Context, s *Server, r *http.Request, v *levelPage) {
	at := v.at
	changed := namesBySetting(s.changedIn(ctx, at.c, at.repos))
	fillFeatureSections(ctx, s, r, v, featurelist.Defaults, changed)
}

// fillFeatureSections adds the rows of every section of page to v, the
// values read once for all of them; changed says, per setting, where it
// differs (nil when not known).
func fillFeatureSections(ctx context.Context, s *Server, r *http.Request, v *levelPage, page featurelist.Page, changed map[levels.Setting][]string) {
	sp := panelSpot{owner: v.at.sp.owner, base: v.at.sp.base()}
	vals := readPanelValues(ctx, s, withLevelPage(r, v), sp)
	if vals.problem != "" {
		v.State = &levelState{Text: vals.problem}
	}
	for _, sec := range featurelist.Sections(page) {
		out := panels.Rows(sec, vals, sp.at(sec.Features[0]))
		for i, f := range sec.Features {
			defaultRow(ctx, s, v, vals, f, changed, &out.Rows[i])
		}
		v.Sections = append(v.Sections, out)
	}
}

func namesBySetting(in map[levels.Setting][]changedRepo) map[levels.Setting][]string {
	if in == nil { // not known
		return nil
	}
	out := make(map[levels.Setting][]string, len(in))
	for set, repos := range in {
		for _, r := range repos {
			out[set] = append(out[set], r.Name)
		}
	}
	return out
}

// addsUp are the settings a repository has beside its workspace's, never in
// their place: its own doesn't differ from the default.
var addsUp = []levels.Setting{levels.AgentRules, levels.References, levels.UsageBudgets}

// defaultRow puts what a default is, and who differs, in its row.
func defaultRow(ctx context.Context, s *Server, v *levelPage, vals *panelValues, f featurelist.Feature, changed map[levels.Setting][]string, row *ui.Row) {
	say := func(id string) string {
		held, _ := featureAt(id)
		return panels.Now(held, vals)
	}
	sets := slices.DeleteFunc(wspages.Settings(f), func(set levels.Setting) bool { return slices.Contains(addsUp, set) })
	row.Value, row.Tone = wspages.Differs(sets, changed, len(v.at.repos))
	switch f.ID {
	case "defaults":
		row.Line = "Every repository starts with " + say("level") + "."
	case "d4":
		if a, ok := vals.eff.Get(levels.Agents).Value.(levels.AgentRange); ok {
			now := strings.TrimSuffix(say("atonce"), strconv.Itoa(a.Most))
			row.Line = strings.TrimSuffix(now, ", ") + ", " + plural(a.Most, "agent", "agents") + " at once."
		}
	case "d2":
		if vals.problem == "" {
			row.Line = "When main breaks: " + lowerFirst(say("broken")) + ". When work is stuck: " + lowerFirst(say("stuck")) + "."
		}
	case "d3":
		if vals.problem == "" {
			row.Line = "Every repository starts with " + wording.AndList(startsWith(f, vals)) + "."
		}
	case "d5":
		own, _ := v.at.c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
		row.Value, row.Tone = "None yet", ""
		if len(own) > 0 {
			row.Value = plural(len(own), "rule", "rules")
		}
	case wsDecisionsID:
		row.Value, row.Tone = workspaceDecisionsCount(ctx, s, v), ""
	case "d6":
		row.Value, row.Tone = "None connected", ""
		if db := s.connectionStore(); db != nil {
			if n := docsConnected(ctx, s, db, v.at.c); n > 0 {
				row.Value = strconv.Itoa(n) + " connected"
			}
		}
	}
}

// startsWith are the agents a new repository starts with: builders and
// reviewers, who are always there, and each other job that is on.
func startsWith(f featurelist.Feature, vals *panelValues) []string {
	out := []string{"builders", "reviewers"}
	for _, id := range f.Holds {
		held, _ := featureAt(id)
		if held.Switch != "" && panels.Now(held, vals) != "Off" {
			name := held.Name
			if name[1:2] == strings.ToLower(name[1:2]) { // not "AI helper"
				name = lowerFirst(name)
			}
			out = append(out, "the "+name)
		}
	}
	return out
}

// defaultMore is what a default's panel holds under its questions.
type defaultMore struct {
	Post string
	// Locks ask whether repositories may change each value.
	Locks []defaultLock
	// Who are the repositories that differ; Seen says there are some to
	// compare.
	Who  []uiRow
	Seen bool
}

type defaultLock struct {
	ID, Setting, Q, Now string
	Version             int64
	// Choices are nil for somebody who may not change it.
	Choices *uiChoices
}

// lockWords are the answers in a word, where nobody can change them here.
func lockWords(l levels.Lock) string {
	switch l {
	case levels.Locked:
		return "No"
	case levels.Stricter:
		return "Only to be stricter"
	}
	return "Yes"
}

// defaultMoreOf is it for feature f's panel p.
func defaultMoreOf(ctx context.Context, s *Server, v *levelPage, vals *panelValues, f featurelist.Feature, post string) defaultMore {
	c := v.at.c
	out := defaultMore{Post: post, Seen: len(v.at.repos) > 0}
	var sets []levels.Setting
	for _, set := range f.Settings {
		if !slices.Contains([]levels.Setting{levels.AgentRules, levels.References}, set) {
			sets = append(sets, set)
		}
	}
	for _, set := range sets {
		d, _ := levels.Lookup(set)
		now := ownLock(c, set)
		q := defaultLock{ID: strings.ReplaceAll(string(set), ".", "-"), Setting: string(set), Version: c.own.Version(set), Q: "Can repositories change it?", Now: lockWords(now)}
		if len(sets) > 1 {
			q.Q = "Can repositories change it: " + orgRowName(set) + "?"
		}
		byGrant := !v.CanEdit && c.grant && grantSetting(d)
		if x := vals.Value(string(set)); vals.problem == "" && (v.CanEdit || byGrant) && (x.Locked == "" || x.Kept) {
			q.Choices = levelLock{Q: q.Q, Locks: lockChoices(d, now, byGrant)}.LockChoices()
		}
		out.Locks = append(out.Locks, q)
	}
	changed := s.changedIn(ctx, c, v.at.repos)
	out.Seen = out.Seen && changed != nil
	seen := map[string]bool{}
	for _, set := range sets {
		if slices.Contains(addsUp, set) {
			out.Seen = false
			continue
		}
		for _, repo := range changed[set] {
			if !seen[repo.Name] {
				seen[repo.Name] = true
				out.Who = append(out.Who, uiRow{Title: repo.Name, Href: repoPath(repo.Name) + "/panel/" + f.ID, Line: "Has its own. Open it to use the workspace value."})
			}
		}
	}
	return out
}

// workspacePanel fills p, feature f's panel in the workspace at sp, with what
// isn't one of its questions.
func workspacePanel(ctx context.Context, s *Server, r *http.Request, sp panelSpot, f featurelist.Feature, vals *panelValues, at panels.Page, p *ui.Panel) {
	v := levelPageOver(r)
	if v == nil {
		var missing bool
		if mo := noCodeOrgOf(r); mo != nil {
			v = noCodePage(mo, orgTabLinked)
		} else if v, missing = openLevel(ctx, s, r, levelSpot{owner: sp.owner}, orgTabDefaults); missing {
			p.Problem = levelReadFailedText
			return
		}
	}
	draw := func(name string, data any) {
		html, err := s.partial("levels", name, data)
		if err != nil {
			s.Log.Error("workspace panel", "panel", f.ID, "err", err)
			p.Problem = "Something went wrong here. Close it and open it again."
			return
		}
		p.Body += html
	}
	if v.at.c == nil && !sp.empty { // it can't be read just now: v says why
		if v.State != nil {
			p.Problem = v.State.Text
		}
		p.Save, p.Second = nil, nil
		return
	}
	if savesSetting(f) && v.at.c != nil {
		if len(f.Asks) > 0 {
			draw("default-more", defaultMoreOf(ctx, s, v, vals, f, at.Post))
		}
		holder := f
		if h, ok := wspages.Holder(f.ID); ok {
			holder = h
			if p.Back == nil {
				p.Back = &ui.Action{Label: "Back", Href: at.Open(h.ID), Get: at.Panel(h.ID)}
			}
		}
		row := panels.Row(holder, vals, at)
		defaultRow(ctx, s, v, vals, holder, namesBySetting(s.changedIn(ctx, v.at.c, v.at.repos)), &row)
		p.Row = &row
	}
	switch f.Page {
	case featurelist.Home, featurelist.People, featurelist.Workspace:
		placePanel(ctx, s, r, v, f, p, draw)
	default:
		heldPanel(ctx, s, r, v, vals, f, p, draw)
	}
}

// placePanel is workspacePanel for a row of Home, People or Workspace.
func placePanel(ctx context.Context, s *Server, r *http.Request, v *levelPage, f featurelist.Feature, p *ui.Panel, draw func(string, any)) {
	c, mo, sp := v.at.c, v.at.mo, v.at.sp
	workspaceRow(ctx, s, r, v, f, p.Row)
	only := func() { p.Locked, p.Save, p.Fields = orgOwnerOnlyText, nil, nil }
	if mo == nil && slices.Contains(ownPanels, f.ID) {
		only()
		p.Locked = "Mergepace can't tell just now which workspace this account is in. Try again in a minute."
		return
	}
	switch f.ID {
	case "group":
		v.Proj = s.buildProjectsView(ctx, r, c, v.CanGroup, v.Owner, v.at.projects)
		draw("projects", v)
	case "several":
		severalPanel(ctx, s, r, v, p, draw)
	case "newws":
		form := &newOrgView{Failed: newOrgNotAllowedText}
		if _, ok := s.newOrgMaker(r); ok {
			form = newOrgForm(s, r, "", "")
			form.Post = newOrgPath
			if r.URL.Query().Get("empty") != "1" {
				form.installFirst() // no free account: install first, as New workspace does
			}
		}
		draw("new-org-form", &levelPage{NewOrg: form})
	case "people", "sso":
		if v.People == nil {
			s.fillLevelPeople(r, v, sp, v.at.people)
		}
		draw("people-"+map[string]string{"people": "invite", "sso": "sso"}[f.ID], v)
	case "ws1":
		name, failed := ownName(ctx, s, r, v)
		if name == nil {
			only()
			p.Now = mo.org.Name + ", at " + workspaceSlugPath(mo.org.Slug)
			return
		}
		p.Problem = failed
		p.Fields = []ui.PanelField{{Name: "name", Label: "Name", Value: name.Name}, {Name: "slug", Label: "Address, after /w/", Value: name.Slug, Hint: "The old address keeps leading here for 90 days."}}
		p.Save = &ui.Action{Label: "Save", Post: sp.base() + "/name", Fields: []ui.Field{{Name: panelField, Value: p.Self}}}
	case "ws2":
		v.Linked = s.buildLinked(ctx, r, c, mo, sp, v.at.own)
		draw("linked", v)
	case "plan":
		if c != nil {
			repo := ""
			if len(v.at.repos) > 0 {
				repo = v.at.repos[0]
			}
			p.Rows = s.howMuchCapRows(ctx, c.target.Owner, repo, v.CanEdit)
		}
		if c == nil {
			p.Now, _ = s.planWithoutAccount()
		} else if len(p.Rows) == 0 {
			p.Now = "No monthly cap"
		}
		if s.Plans.Provider != nil { // one plan for each workspace, on Settings
			p.Save = &ui.Action{Label: "See plans", Href: "/settings#plan"}
		}
	case "ws4":
		v.Recent = s.orgRecentChanges(ctx, r, c, v.at.repos, v.CanEdit)
		v.Audit = s.levelAudit(ctx, r, c, auditPageAt(sp), v.CanEdit, v.Place)
		draw("ws-history", v)
	case "improve":
		if p.Rows = improveRows(ctx, s, r, v); len(p.Rows) == 0 {
			p.Now = "This server counts nothing, so there is nothing to change."
		}
		if res := v.at.own; res != nil {
			p.Problem = res.failed
			if res.done != "" {
				p.Rows = append([]ui.Row{{Title: res.done}}, p.Rows...)
			}
		}
	case "ws5":
		lines, may := ownDelete(ctx, s, r, v)
		if !may {
			only()
			return
		}
		for _, l := range lines {
			p.Rows = append(p.Rows, ui.Row{Title: l})
		}
		p.Cost = "Nothing changes on the code host. Deleting what is kept about the repositories goes on in the background."
		if res := v.at.own; res != nil && res.failed != "" {
			p.Problem = res.failed
		}
	}
}

// heldPanel is workspacePanel for what Defaults holds beside its questions.
func heldPanel(ctx context.Context, s *Server, r *http.Request, v *levelPage, vals *panelValues, f featurelist.Feature, p *ui.Panel, draw func(string, any)) {
	c, mo, sp, repos := v.at.c, v.at.mo, v.at.sp, v.at.repos
	switch f.ID {
	case "defaults":
		text := "Nothing merges while tests fail: this server always holds it."
		if floor, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge); !ok || !testsGuard(floor) {
			text = "This server lets a workspace merge without passing tests."
		}
		p.Cost = text
		if v.Try = s.levelTry(ctx, r, c, repos, r.URL.Query().Get("try"), v.Place); v.Try != nil {
			v.Try.Page = v.Page
			draw("level-try", v.Try)
		}
	case "level":
		p.Cost = levelMergeOwnHint
		if res := vals.eff.Get(levels.Merge); s.builtInMerge(res) {
			if rules, ok := res.Value.(mergerule.Policy); ok {
				if _, solo := riskyByReviewerAgent(rules); solo {
					p.Cost += " " + levelMergeSoloHint
				}
			}
		}
	case "helper":
		p.Cost = learnNeverText
		p.Rows = append(p.Rows, ui.Row{Title: "Who it asks now", Value: s.recoveryHelperInUse(ctx, c, vals.eff.Get(levels.RecoveryHelper).Value)},
			ui.Row{Title: "Your own model key", Line: "Typed once, kept sealed.", Action: &ui.Action{Label: "Add a model key", Href: modelKeyPage(c.target.Owner)}})
	case "d4":
		shown := v.CanEdit || s.levelUsageShown(r, c, repos)
		if shown {
			v.Usage = s.levelUsageOf(r, repos)
		}
		v.Shared = sharedBudgetRows(ctx, s.Log, c, shown)
		draw("ws-usage", v)
	case "d5":
		p.Rows = append(p.Rows, ui.Row{Title: "Decisions", Line: "What people decided in these repositories, for agents to read.", Action: &ui.Action{Label: "Open", Aria: "Open Decisions", Href: sp.base() + "/" + orgTabDecisions}})
		v.Coverage = s.levelCoverage(ctx, r, v, c, repos)
		v.Repeated = s.levelRepeatedOf(ctx, r, v, c, repos)
		draw("ws-gaps", v)
	case "d6":
		if mo == nil {
			p.Now = "This account is in no workspace yet, so there is nowhere to connect one."
			return
		}
		v.Linked = &linkedView{Docs: workspaceDocs(ctx, s, r, c, mo, s.orgPageRole(ctx, r, c, mo, false), sp.base()+"/"+workspaceTabPath(orgTabLinked), v.at.own)}
		draw("workspace-docs", v)
	case wsDecisionsID:
		workspaceDecisionsPanel(ctx, s, r, v, p)
	case "addrule", "docs2":
		if v.AgentRules = s.levelAgentRules(ctx, r, v, c, repos); v.AgentRules != nil {
			v.AgentRules.In = f.ID
		}
		draw("ws-agent-rules", v)
	}
}

// ownName is the workspace's name and address for its Owner to change, or
// what was typed when a change was refused (failed says why); nil for anyone
// else.
func ownName(ctx context.Context, s *Server, r *http.Request, v *levelPage) (n *orgNameView, failed string) {
	mo, res := v.at.mo, v.at.own
	if s.orgPageRole(ctx, r, v.at.c, mo, false) < access.Owner {
		return nil, ""
	}
	if res != nil && res.rename {
		return &orgNameView{Name: res.name, Slug: res.slug}, res.failed
	}
	return &orgNameView{Name: mo.org.Name, Slug: mo.org.Slug}, ""
}

// ownDelete is what goes with the workspace, and whether the person may
// delete it: its Owner, signed in (without sign-in nobody can be checked as
// owning every account connected to it).
func ownDelete(ctx context.Context, s *Server, r *http.Request, v *levelPage) (lines []string, may bool) {
	mo := v.at.mo
	if s.Auth == nil || s.orgPageRole(ctx, r, v.at.c, mo, false) < access.Owner {
		return nil, false
	}
	lines = []string{"Its groups, its settings and every setting below it, and their history", "Its people's roles, connections and launchers, and their secrets"}
	if n := len(mo.accounts); n > 0 {
		lines = append(lines, "What Mergepace keeps about the repositories of its "+plural(n, "connected account", "connected accounts")+", which are disconnected")
	}
	return lines, true
}

// noCodePage is a page of mo, a workspace with no connected account.
func noCodePage(mo *levelWorkspace, tab string) *levelPage {
	sp := levelSpot{owner: mo.org.Slug, slug: mo.org.Slug}
	page := workspacePageOf(tab)
	return &levelPage{Owner: mo.org.Name, Tab: tab, Heading: "Workspace: " + mo.org.Name, Place: "workspace " + mo.org.Name, Head: wspages.Head(page),
		Tabs: wspages.Tabs(sp.base(), page, 0), Page: sp.base() + "/" + orgTabDefaults, Post: sp.base() + "/rules", at: levelAt{sp: sp, mo: mo}}
}

// auditPageAt is the address of a page of Everything changed here, up to its
// cursor.
func auditPageAt(sp levelSpot) string {
	if sp.project != "" {
		return sp.base() + "?"
	}
	return fmt.Sprintf("%s/%s?open=ws4&", sp.base(), workspaceTabPath(orgTabLinked))
}

// movedKnowledge is the part of a link to Defaults that is on Knowledge now:
// a panel that page holds (?open=d5, d6, addrule, docs2, r2, files, code) or
// a connection (?connect=, ?signin=). It is what the person came to see.
func movedKnowledge(q url.Values) bool {
	return wspages.OnKnowledge(q.Get("open")) || q.Has("connect") || q.Has("signin")
}

// defaultsPage is GET on a workspace's Defaults. What moved to its Knowledge
// page leads there, with the rest of the address kept, after the check the
// page makes, so the redirect never tells whether a workspace exists.
func defaultsPage(s *Server) http.HandlerFunc {
	page := s.ownerPage(orgTabDefaults)
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if !movedKnowledge(q) {
			page(w, r)
			return
		}
		if noCodeOrgOf(r) == nil && s.ownerSeen(r, r.PathValue("owner")) == "" {
			s.notFound(w, r)
			return
		}
		if !wspages.OnKnowledge(q.Get("open")) {
			q.Set("open", "d6")
		}
		movedTo(w, r, orgPageAt(r)+"/"+orgTabKnowledge, q)
	}
}

// workspaceKnowledge is what a workspace's Knowledge page shows beside its
// rows (docs/design/knowledge/README.md, "The pages"): the box, and what the
// repositories below it added.
type workspaceKnowledge struct {
	// Box is the box (the repository's own, knowledge.Box); nil for a person
	// who may not change the workspace's rules.
	Box *knowledge.Box
	// Page is the page's own address, for the search and See all.
	Page    string
	Further wspages.Further
	// All: See all was pressed.
	All bool
}

// workspaceKnowledgeAdd is GET /w/{slug}/knowledge/add: where the text of
// "What should agents know?" goes on, as knowledge.Guess reads it: a link or a
// file is a document, a sentence is a rule, or a decision for everyone when
// the person says so (its panel, wsDecisionsID, with the text filled in). It
// saves nothing.
func workspaceKnowledgeAdd(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if noCodeOrgOf(r) == nil && s.ownerSeen(r, r.PathValue("owner")) == "" {
			s.notFound(w, r)
			return
		}
		text := strings.TrimSpace(r.URL.Query().Get(knowledge.TextField))
		id, q := knowledge.Open(text, r.URL.Query().Get(knowledge.AsField), "", true)
		switch id {
		case knowledge.AddressID: // a workspace takes an address in its documents panel
			id = "docs2"
		case "dec": // a decision for everyone: its own panel (#1547)
			id = wsDecisionsID
		}
		if isHX(r) { // the panel itself, in place of the page
			movedTo(w, r, orgPageAt(r)+"/panel/"+id, q)
			return
		}
		q.Set("open", id)
		movedTo(w, r, orgPageAt(r)+"/"+orgTabKnowledge, q)
	}
}

// fillWorkspaceKnowledge fills Knowledge: the rows of what everyone gets, and
// "Further down", worked out from the rules and documents already saved for
// the repositories the person sees. It reads no repository one by one and
// asks the code host nothing.
func fillWorkspaceKnowledge(ctx context.Context, s *Server, r *http.Request, v *levelPage) {
	at := v.at
	fillFeatureSections(ctx, s, r, v, featurelist.WorkspaceKnowledge, nil)
	k := &workspaceKnowledge{Page: at.sp.base() + "/" + orgTabKnowledge}
	if v.CanEdit && !at.c.grant {
		base := at.sp.base()
		k.Box = &knowledge.Box{To: k.Page + "/add", Pick: &ui.Action{Label: "Browse files and pages", Href: k.Page + "?open=docs2", Get: base + "/panel/docs2", Target: "#panel"}}
	}
	q := r.URL.Query()
	k.All = q.Get("all") != ""
	own := s.repeatedOwn(at.repos)
	added := make([]wspages.Added, 0, len(at.repos))
	used := receiptUses(ctx, s, at.repos) // one query for every repository the person sees
	for _, repo := range at.repos {
		o := own[repo]
		a := wspages.Added{Name: repo, Docs: len(o.refs), Href: knowledgePath(repo), Sent: used[strings.ToLower(repo)].Runs}
		for _, b := range o.rules {
			if !b.IsPrinciple() {
				a.Rules++
			}
		}
		added = append(added, a)
	}
	k.Further = wspages.FurtherDown(added, q.Get("find"), k.All)
	v.Knowledge = k
}

// Set up several (internal/web/several): what a repository's own Setup turns
// on, for the ticked repositories of a workspace.

// severalView is the panel (template "several"): the question and the list,
// or after a press the repositories it goes on with (Going) or what it did in
// one of them (Did).
type severalView struct {
	Post     string
	Thing    several.Thing
	Ask      *ui.Choices
	List     several.List
	Going    []string
	LeftOver string
	// Runs: each line of Going asks for its own answer. Without script it has
	// a button instead.
	Runs bool
	Did  []ui.Row
}

// severalKey holds what a press left for the panel (a severalView).
type severalKey struct{}

// severalThings are what can be turned on in the repositories of v on this
// server, from what is known here: no read of a code host.
func severalThings(ctx context.Context, s *Server, v *levelPage) (out []several.Thing) {
	if slices.ContainsFunc(v.at.repos, func(repo string) bool { return s.canSaveWork(ctx, repo) }) && s.Setup != nil {
		out = append(out, several.SavedWork)
	}
	if s.Setup != nil && s.changeHostOf() != nil && slices.ContainsFunc(v.at.repos, func(repo string) bool { return sourceElsewhere(s.Router, repo) == nil }) {
		out = append(out, several.TokenCounts)
	}
	return out
}

// severalShown is whether Home has the row: for the workspace's members, with
// two repositories or more. Which of them the person may change is asked where
// the list is read.
func severalShown(ctx context.Context, s *Server, v *levelPage) bool {
	return v.CanGroup && len(v.at.repos) > 1 && len(severalThings(ctx, s, v)) > 0
}

// severalPanel fills the panel. Its first answer reads no code host: the list
// asks for itself, or is read here for a browser without script (list=1).
func severalPanel(ctx context.Context, s *Server, r *http.Request, v *levelPage, p *ui.Panel, draw func(string, any)) {
	base := v.at.sp.base()
	if press, ok := r.Context().Value(severalKey{}).(severalView); ok {
		press.Post = base + "/several"
		p.About = ""
		p.Back = &ui.Action{Label: "Back", Href: base + "?open=several", Get: base + "/panel/several"}
		draw("several", press)
		return
	}
	offered := severalThings(ctx, s, v)
	thing, ok := several.Pick(r.URL.Query().Get(several.FieldThing), offered)
	if !ok || !severalShown(ctx, s, v) {
		p.Locked = "This is for a workspace with two repositories or more on " + hostName + ", and for its members."
		return
	}
	list := several.List{From: base + "/several", Plain: base + "?open=several&list=1", Wait: true}
	if r.URL.Query().Get("list") == "1" {
		list = readSeveral(ctx, s, r, v, thing)
	}
	draw("several", severalView{Post: base + "/several", Thing: thing, Ask: several.Ask(thing, offered), List: list})
}

// severalLevel is the workspace r's address is about, for the list and the
// press; nil when there is none for the person, or it can't be read, and r is
// answered.
func severalLevel(ctx context.Context, s *Server, w http.ResponseWriter, r *http.Request) *levelPage {
	owner := s.ownerSeen(r, r.PathValue("owner"))
	if owner == "" || noCodeOrgOf(r) != nil {
		s.notFound(w, r)
		return nil
	}
	v, missing := openLevel(ctx, s, r, levelSpot{owner: owner}, orgTabHome)
	switch {
	case missing:
		s.notFound(w, r)
		return nil
	case v.at.c == nil:
		http.Error(w, "Nothing changed: "+levelReadFailedText, http.StatusServiceUnavailable)
		return nil
	}
	return v
}

// severalList is GET /w/{owner}/several: the list to tick. It may wait for the
// code host, as nothing else of the panel does.
func severalList(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(codehost.ReadTimeout))
		defer cancel()
		v := severalLevel(ctx, s, w, r)
		if v == nil {
			return
		}
		thing, ok := several.Pick(r.URL.Query().Get(several.FieldThing), severalThings(ctx, s, v))
		if !ok || !isHX(r) { // the page has it open
			http.Redirect(w, r, v.at.sp.base()+"?open=several&list=1", http.StatusSeeOther)
			return
		}
		s.renderHX(w, r, "levels", "several-list", readSeveral(ctx, s, r, v, thing))
	}
}

// readSeveral reads the list for thing, a few repositories at a time. What
// can't be read counts as the strictest: no access, or public.
func readSeveral(ctx context.Context, s *Server, r *http.Request, v *levelPage, thing several.Thing) several.List {
	names := slices.Clone(v.at.repos)
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	names = names[:min(len(names), several.Listed)]
	repos := make([]several.Repo, len(names))
	par.Each(ctx, len(names), 6, func(ctx context.Context, i int) error {
		repos[i] = severalRepo(ctx, s, r, names[i], thing)
		return nil
	})
	l := several.Rows(thing, repos, len(v.at.repos))
	l.From = v.at.sp.base() + "/several"
	return l
}

// severalRepo is what is known about repo for thing. For saved work the script
// is looked for only where the setting is on: without it saving isn't on.
func severalRepo(ctx context.Context, s *Server, r *http.Request, repo string, thing several.Thing) several.Repo {
	x := several.Repo{Name: repo, Can: sourceElsewhere(s.Router, repo) == nil}
	if thing == several.SavedWork {
		x.Can = s.canSaveWork(ctx, repo)
	}
	if !x.Can {
		return x
	}
	may, err := s.editAccess(ctx, r, repo, false)
	if x.May = may && err == nil; !x.May {
		return x
	}
	change := usageChangeName
	if thing == several.SavedWork {
		change = saveChangeName
		private, known := s.repoPrivate(ctx, repo)
		x.Private = private && known
		lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil || lv == nil || !levels.SaveWorkOn(lv.eff, s.Config) {
			return x
		}
		x.On, _ = s.saveScriptOnMain(ctx, repo, true)
		x.Half = !x.On
	} else {
		x.On = s.usageHookOnMain(ctx, repo)
	}
	if s.Router != nil && !x.On {
		pulls, _, _ := s.Router.CachedOpenPulls(repo)
		for _, pr := range pulls {
			if pr.Branch == mergerule.SetupBranchPrefix+change {
				x.PR = pr.Number
			}
		}
	}
	return x
}

// severalPress is POST /w/{owner}/several. With the ticked repositories it
// answers at once with a line for each; every line then sends its own
// repository (repo), which does what the button on that repository's Setup
// does, with every check it makes.
func severalPress(s *Server) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, levelPageForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, formTooLarge, http.StatusRequestEntityTooLarge)
			return
		}
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "Only a person can do this, not an access key. An admin does it on the workspace's Home.", http.StatusForbidden)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), pageWait(heldSaveWait))
		defer cancel()
		v := severalLevel(ctx, s, w, r)
		if v == nil {
			return
		}
		thing := several.Thing(r.PostFormValue(several.FieldThing))
		if !slices.Contains(severalThings(ctx, s, v), thing) {
			http.Error(w, "Nothing changed: pick what to turn on. Reload the page.", http.StatusUnprocessableEntity)
			return
		}
		if r.PostFormValue(several.FieldOne) == "" && r.PostFormValue(several.FieldListed) != string(thing) {
			// The ticks were made in the other thing's list, which may not
			// say what this one does (who can read unfinished edits).
			if !isHX(r) {
				http.Redirect(w, r, v.at.sp.base()+"?open=several&list=1&"+several.FieldThing+"="+string(thing), http.StatusSeeOther)
				return
			}
			http.Error(w, "Nothing changed: the list was still being read. Look at the ticks and press again.", http.StatusConflict)
			return
		}
		one, picked := r.PostFormValue(several.FieldOne), r.PostForm[several.FieldPick]
		if one != "" {
			picked = []string{one}
		}
		start, left := several.Start(picked, v.at.repos)
		if len(start) == 0 {
			text := "Nothing changed: tick at least one repository."
			if len(picked) > 0 {
				text = "Nothing changed: that repository isn't in this workspace. Reload the page."
			}
			http.Error(w, text, http.StatusUnprocessableEntity)
			return
		}
		out := severalView{Thing: thing, Going: start, LeftOver: several.LeftOver(left), Runs: isHX(r)}
		if one != "" {
			out = severalView{Thing: thing, Did: []ui.Row{severalOne(s, r, start[0], thing).Row()}}
			if s.renderHX(w, r, "levels", "row", out.Did[0]) {
				return
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), severalKey{}, out))
		if !isHX(r) {
			s.renderLevelTab(w, r, v.at.sp, orgTabHome, http.StatusOK, nil, "several", nil, nil, nil)
			return
		}
		if sp, ok := workspaceSpot(s, r); ok {
			if f, ok := sp.feature(ctx, s, "several"); ok {
				renderPanel(s, w, r, sp, f, panels.Result{})
			}
		}
	}
}

// severalOne turns thing on in repo as its own Setup button does (setupAction):
// who presses is asked fresh from the code host. It goes on when the browser
// leaves, so no branch is left without its pull request.
func severalOne(s *Server, r *http.Request, repo string, thing several.Thing) several.Did {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Minute)
	defer cancel()
	r = r.WithContext(ctx)
	did := several.Did{Repo: repo, Setup: setupAt(repo)}
	may, problem := s.mayEdit(ctx, r, repo)
	switch {
	case problem != "":
		did.Why = problem
		return did
	case !may:
		did.Why = "Only the repository's admins can do this."
		return did
	}
	var opened changeOpened
	if thing == several.SavedWork {
		opened, _, did.Why = s.saveWorkPress(r, repo, s.user(r))
	} else {
		var err error
		if opened, err = s.addUsageReport(r, repo, s.user(r)); err != nil {
			var stop *changeStop
			if !errors.As(err, &stop) {
				s.Log.Warn("setup: adding the usage report", "repo", repo, "err", err)
				stop = &changeStop{changeFailed}
			}
			did.Why = stop.Error()
		}
	}
	did.Number, did.URL, did.Updated, did.Same = opened.Number, opened.URL, opened.Updated, opened.Same
	return did
}
