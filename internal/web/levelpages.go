package web

// The organization's page (#222; docs/design/ui/README.md, "Layout
// (amendment, 2026-11-20)" › After launch › Organization and project
// pages; docs/design/projects/README.md, "Screens" and "Locks"; mockup
// docs/design/ui/mockups/after-launch/OrgLevel.dc.html): /w/{owner} with
// the tabs Projects · Rules · How much. This file builds the page, its
// tabs and Rules: "Rules for every repository here" (Always, When tests
// pass, Merge safety, Risky files) and Recent changes here. Projects is
// projects.go (#223); How much is levelhowmuch.go (#3555), with the same
// rows, markers, Change and save path as Rules.
//
// A project's page (#224; the projects design's "Screens" and the mockup
// docs/design/ui/mockups/Levels.dc.html, page project) is the same page
// one level down: /w/{owner}/p/{project id} with the crumbs "Organization
// acme › Project Mobile app" and the tabs Rules · How much. Its markers
// name the organization ("From organization acme", "Locked by
// organization acme" with who can unlock, each a link to the organization's
// Rules), "Use the organization value" takes a value back, and the lock
// question asks "Can repositories in Mobile app change this?". It shows
// only to people who can see a repository in the project (an empty one, to
// the organization's admins).
//
// Every value shows its marker (levelmarker.html, shared by both pages):
// where it comes from ("Set here", "From this server", "Locked by this
// server") and what repositories below may do ("Repositories may set
// anything", "Only stricter", "Locked"). The level's admins get Change on
// each value: its choices and the lock question. Every change goes through
// the code the settings API uses (checkLevelChange then commitLevelChange
// for values and restores, planLock for locks), so the pages and
// /api/v1/levels/settings can't drift: the admin asked fresh, locks from
// above, the version read, and the same "Looser:" lines, asked before
// anything looser is saved. The store records who, when and before → after
// with every save; Recent changes here reads it. A save that finds the
// value changed meanwhile says when, in the design's words:
// "Someone else changed this at 14:02. Reload to see their change, then
// make yours again."
//
// "Try it" on both pages first asks which repository to try (one of the
// level's that the person can see), then shows the page's rules combined
// as they are for it, each with where its value comes from.
//
// Rules › More › Rules for agents (#4950; docs/design/projects, "Rules for
// agents add up", "Screens") is the repository's Merging page's section
// (rulesagents.go, the agent-rules-fold template) at this level: the
// rules from above read only, this level's own with Save and Discard,
// saved through the same checks (checkLevelChange, then
// commitLevelChange), so a lock above lets rules only be removed, in the
// design's words.

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
)

// The organization page's tabs.
const (
	orgTabHome     = "home"
	orgTabProjects = "projects"
	orgTabRules    = "rules"
	orgTabHowMuch  = "how-much"
)

// Words of the page.
const (
	// The words of where a value comes from (docs/design/workspace,
	// "Words" and "Screens"; #234): a page says so only where it matters.
	levelChangedHere    = "Changed here"
	levelSetByWorkspace = "Set by the workspace"
	levelWorkspaceNote  = "Only workspace admins can change this."
	levelLockedServer   = "Fixed on this server"
	levelServerNote     = "Whoever runs Mergepace can change it."
	useWorkspaceValue   = "Use the workspace value"

	// What repositories may do with a workspace's value.
	belowAnything = "Repositories may change this"
	belowStricter = "Only stricter in repositories"
	belowLocked   = levelSetByWorkspace

	levelsPageOffText = "Workspace settings aren't in use on this server yet. Each repository's rules are on its own Merging page."
	levelStaleText    = "Nothing was saved: this changed since you opened the page. Here it is as it is now; choose again if you still want to change it."
	levelMovedText    = "Something changed since this question was shown. Here it is again, as it is now."
	levelUnchanged    = "Nothing changed: it was already set that way."
	levelPickText     = "Nothing was saved: pick one of the choices."
)

// levelPageForm bounds a post of the page.
const levelPageForm = 64 << 10

// orgRuleSettings are the settings the Rules tab shows, in its order, with
// the group each is under.
var orgRuleSettings = []struct {
	group   string
	setting levels.Setting
}{
	{"mode", levels.Mode},
	{"tests-pass", levels.Merge},
	{"tests-pass", levels.RiskyFiles},
	{"safety", levels.StopAfterBreak},
	{"safety", levels.FreshBase},
	{"safety", levels.ApprovalCarriesOver},
	{"safety", levels.AutoRevert},
	{"safety", levels.RerunFailedOnMain},
	{"safety", levels.Reviewers},
	{"train", levels.Train},
	{"train", levels.TrainSize},
	{"train", levels.TrainsAtOnce},
	{"stuck", levels.RecoveryMode},
	{"stuck", levels.RecoveryHelper},
	{"stuck", levels.RecoveryAfter},
	{"stuck", levels.RecoveryActions},
	{"stuck", levels.RecoveryChecks},
	{"learn", levels.SuggestionsApply},
}

// orgRuleSetting reports whether s is one the Rules tab changes.
func orgRuleSetting(s levels.Setting) bool {
	return slices.ContainsFunc(orgRuleSettings, func(x struct {
		group   string
		setting levels.Setting
	}) bool {
		return x.setting == s
	})
}

// modeChoices are the mode's choices, stricter first, in the Words table's
// names (ui design, "Words").
var modeChoices = []choice{
	{settings.ModeWatch, "Watch only"},
	{settings.ModeHandOut, "Agents take tasks, people merge"},
	{settings.ModeFull, "Agents take tasks and merge"},
}

// trainChoices are merge.train's choices, stricter first: Mergepace's own
// merge train (launch design, "Merge train when the code host has no
// queue") batches ready pull requests only while the code host's queue is
// off.
var trainChoices = []choice{
	{config.TrainOff, "Off"},
	{config.TrainAuto, "Automatic"},
}

// trainsAtOnceChoices are merge.trains_at_once's choices (#1170), the
// default first.
var trainsAtOnceChoices = []choice{
	{config.TrainsAtOnceAuto, "Automatic: up to 2"},
	{"1", "1: one train at a time"},
	{"2", "2"},
	{"3", "3"},
	{"4", "4"},
}

// freshBaseOn is the value of the "On" choice of a yes-or-no rule ("Wait
// for a fresh base before merging", "An approval counts after main is
// merged in", "Undo the merge by itself"); freshBaseChoices are its
// choices.
const freshBaseOn = "on"

var freshBaseChoices = []choice{
	{freshBaseOn, "On"},
	{"off", "Off"},
}

// levelMarker is one value's marker (levelmarker.html): where it comes
// from, and what the levels below may do.
type levelMarker struct {
	// From is "Changed here" (a repository's page), "Set by the workspace"
	// or "Fixed on this server", "" when there is nothing to say; Note who
	// can change a value from above. Link, when set, is the page where the
	// value is set; Locked marks a lock from above.
	From, Note string
	Link       string
	Locked     bool
	// Below is what repositories may do with a workspace's value:
	// belowAnything, belowStricter or belowLocked.
	Below string
}

// levelChoice is one choice of a value or of the lock question.
type levelChoice struct {
	Value, Title, Text string
	On                 bool
}

// levelRow is one value on the page.
type levelRow struct {
	Setting string
	// ID is the row's anchor ("row-merge").
	ID          string
	Title, Hint string
	// Value is the value in words; Lines, when set, list it (the merge
	// rules' lines under "When tests pass").
	Value  string
	Lines  []string
	Marker levelMarker
	// Change is the address of the row's Change (empty: it can't be
	// changed here, or the person may not).
	Change string
	// Open: the row's Change is open. Choices or List is its value's
	// editor; Locks the lock question.
	Open    bool
	Choices []levelChoice
	List    bool
	Text    string
	Locks   []levelChoice
	Version int64
	// Steppers, Budget and Note are a How much row's editor
	// (levelhowmuch.go): its numbers, the usage budget's form, and what
	// the editor says beside them. Elsewhere marks a row that isn't a level
	// setting yet: its Value says where it is set, with no marker.
	Steppers  []stepper
	Budget    *levelBudgetForm
	Limit     *limitForm
	Note      string
	Elsewhere bool
	// ActionLink and ActionText are a link under the row's editor ("Add a
	// model key"); empty for none.
	ActionLink, ActionText string
	// Changed are the repositories the viewer can see that changed the
	// value (changedIn).
	Changed []changedRepo
	// UseParent: the value is set here and may be taken back to the level
	// above's; UseParentText says so ("Use this server's value", "Use the
	// organization value").
	UseParent     bool
	UseParentText string
	// LockQ is the lock question ("Can repositories in Mobile app change
	// this?").
	LockQ string
	// Post is where the row's forms post; Page the Rules tab's address.
	Post, Page string
	// Card is the card the answer to a button of the row replaces.
	Card string
}

// levelGroup is a heading of the Rules card and its rows.
type levelGroup struct {
	ID, Title, Hint string
	Rows            []levelRow
	// Fold: the group is a fold that says Now while it is closed (Open: drawn
	// open), as in a repository's More limits; Over is the heading above the
	// first of them.
	Fold, Open bool
	Now, Over  string
}

// levelAsk is a question asked before a save: the "Looser:" lines of a
// value or a restore, or the confirmation of a lock change.
type levelAsk struct {
	// Lines are what the question lists; Looser says some get looser.
	Lines  []string
	Looser bool
	// Fields are what "Use it" sends back, Key among them.
	Fields []levelField
	// Button is the confirming button's words; Keep the other choice's.
	Button, Keep string
	// Moved: the question changed since it was last shown.
	Moved bool
}

// levelField is one hidden field of a form.
type levelField struct{ Name, Value string }

// levelResult is what a post leaves for the page.
type levelResult struct {
	// Saved is the line that says what was saved ("Saved: X → Y").
	Saved string
	// Undo, when set, puts back what was there (the restore path).
	Undo []levelField
	Ask  *levelAsk
	// Ranges are boxes the question shows beside its lines (the ranges
	// "Try changes" may use); "Use it" sends them back.
	Ranges []stepper
	// RangesText are the ranges a level above locks, shown as words.
	RangesText []string
	Problem    string
	// Post is where the result's forms post; Page the Rules tab's address.
	Post, Page string
	// Target is the card the answer to Undo and Use it replaces.
	Target string
	// agentRules is what a post of Rules for agents left for that section
	// (levelAgentRulesSave): the section opens, with it applied.
	agentRules func(v *agentRulesView)
	// repeated is what a post of Move it left for Repeated rules
	// (levelRepeatedPost).
	repeated func(v *levelRepeated)
}

// levelState is a sentence the page says instead of, or beside, its
// controls, with its one next action.
type levelState struct {
	Text     string
	Link     string
	LinkText string
}

// levelCrumb is one link of the path above a project's page.
type levelCrumb struct{ Text, Link string }

// levelTab is one of the page's tabs.
type levelTab struct {
	Text, Link string
	On         bool
}

// levelPage is an organization's or a project's page.
type levelPage struct {
	uiMsg
	Owner   string
	Heading string
	// Place is how the page names the level in sentences: "organization
	// acme", "your account octo" or "project Mobile app".
	Place string
	Tab   string
	// Nav names the tabs ("Organization", "Project"); Crumbs is the path
	// above a project's heading.
	Nav    string
	Tabs   []levelTab
	Crumbs []levelCrumb
	// Answer is the answer card's sentence.
	Answer  string
	State   *levelState
	CanEdit bool
	// CanGroup is whether the person may group the workspace's repositories
	// (mayGroup): its members, not only those who may change its settings.
	CanGroup bool
	Groups   []levelGroup
	// Always is the line "Nothing merges while tests fail".
	Always *levelRow
	Recent *recentChanges
	// Audit is Rules › Everything changed here, under Recent changes.
	Audit *auditView
	Res   *levelResult
	// NewOrg is New organization (newWorkspacePage), in place of the tabs.
	NewOrg *newOrgView
	// Proj is the Projects tab (projects.go).
	Proj *projectsView
	// Post is where the Rules tab's forms post; Page is the Rules tab.
	Post, Page string
	// Try is the Rules tab's "Try it".
	Try *levelTry
	// People is the People tab (peoplepage.go).
	People *peopleView
	// AgentRules is Rules › More › Rules for agents (rulesagents.go).
	AgentRules *agentRulesView
	// Usage is How much's "Used, last 7 days" above its limits (usageui.go).
	Usage *levelUsage
	// Cap is How much's monthly merge cap row (levelhowmuch_cap.go).
	Cap []uiRow
	// Coverage is the two coverage lines under it (levelcoverage.go).
	Coverage *levelCoverage
	// Repeated is the rules set in several repositories here, with Move
	// it (levelrepeated.go).
	Repeated *levelRepeated
	// Linked is Settings › Workspace (#235): its name and address
	// (OrgName, for its Owner to change), its connected accounts, its
	// plan and, at the bottom, Delete this workspace (OrgDelete, for its
	// Owner).
	Linked    *linkedView
	OrgName   *orgNameView
	OrgDelete *orgDeleteOwnView
	// Home is the workspace's Home (org_home, org_view.go); MakeProject
	// leads to the form that makes a project, for whoever may.
	Home        *workspaceHome
	MakeProject string
	// ProjectHead is a project page's Add repositories, Rename and Delete,
	// for whoever may change them (org_view.go).
	ProjectHead *projectHead
	// Invite leads to the People tab's invite form, for whoever may
	// invite; "" leaves the button out.
	Invite string
	// Decisions is the organization's Decisions page (orgdecisions.go);
	// DecisionsLink leads there from its Rules tab.
	Decisions     *orgDecisionsView
	DecisionsLink string
}

// levelSpot is the level a page shows: an organization (project empty) or
// one of its projects.
type levelSpot struct {
	// owner is the organization's login as the person's repositories
	// spell it; project the project's ID.
	owner, project string
	// slug is the address of the workspace the
	// owner's code account is linked to (#5094): the page's links use it.
	// Empty: the owner's login is the address, as before.
	slug string
}

// base is the level's page.
func (sp levelSpot) base() string {
	org := orgPageOf(sp.slug, sp.owner)
	if sp.project == "" {
		return org
	}
	return org + "/p/" + sp.project
}

// renderOrg shows the page with res (what a post left) and the row
// open's Change open.
func (s *Server) renderOrg(w http.ResponseWriter, r *http.Request, owner, tab string, code int, res *levelResult, open string) {
	s.renderOrgWith(w, r, owner, tab, code, res, open, nil)
}

// renderOrgWith is renderOrg with what a post of the Projects tab left (pr).
func (s *Server) renderOrgWith(w http.ResponseWriter, r *http.Request, owner, tab string, code int, res *levelResult, open string, pr *projectsView) {
	if mo := noCodeOrgOf(r); mo != nil {
		s.renderNoCodeOrg(w, r, mo, tab, code, nil)
		return
	}
	seen := s.ownerSeen(r, owner)
	if seen == "" {
		s.notFound(w, r)
		return
	}
	s.renderLevel(w, r, levelSpot{owner: seen}, tab, code, res, open, pr)
}

// renderLevel shows sp's page on tab, with res (what a post of Rules
// left), the row open's Change open and pr (what a post of Projects left).
func (s *Server) renderLevel(w http.ResponseWriter, r *http.Request, sp levelSpot, tab string, code int, res *levelResult, open string, pr *projectsView) {
	s.renderLevelTab(w, r, sp, tab, code, res, open, pr, nil, nil)
}

// renderLevelTab is renderLevel with what a change on the People tab
// (pres) or of the organization itself (ores: Linked, its name, Delete
// organization) did.
func (s *Server) renderLevelTab(w http.ResponseWriter, r *http.Request, sp levelSpot, tab string, code int, res *levelResult, open string, pr *projectsView, pres *peopleResult, ores *orgResult) {
	ctx := r.Context()
	org, orgPlace := "Workspace "+sp.owner, "workspace "+sp.owner
	v := &levelPage{Owner: sp.owner, Tab: tab, Res: res}
	v.Heading, v.Place, v.Nav = "Workspace: "+sp.owner, orgPlace, "Workspace"
	if sp.project != "" {
		v.Heading, v.Place, v.Nav = "Project", "this project", "Project"
	}
	c, repos, state, missing := s.readLevelPageCall(ctx, r, sp)
	if missing {
		s.notFound(w, r)
		return
	}
	// The workspace the level is in (#5094): its
	// name on the page and its slug in the page's links.
	var mo *levelWorkspace
	if c != nil {
		mo = s.levelWorkspaceOf(ctx, c)
	}
	if mo != nil {
		sp.slug = mo.org.Slug
	}
	v.Page, v.Post = sp.base()+"/rules", sp.base()+"/rules"
	if tab == orgTabHowMuch {
		v.Page = sp.base() + "/" + workspaceTabPath(orgTabHowMuch)
	}
	if (tab == orgTabLinked && mo == nil) || ((tab == orgTabLinked || tab == orgTabDecisions) && sp.project != "") {
		s.notFound(w, r)
		return
	}
	org, orgPlace = levelPageHead(ctx, s, r, v, c, mo, sp, tab, org, orgPlace)
	switch {
	case state != nil:
		v.State = state
		v.Answer = "Rules for " + v.Place + " can't be shown here right now."
		if tab == orgTabHome {
			v.Answer = "This workspace can't be shown here right now."
		}
	case c != nil:
		ed := s.canEditLevel(ctx, r, c.target, false)
		v.CanEdit = ed.OK
		if tab == orgTabHome || tab == orgTabProjects {
			v.CanGroup = groupEdit(ctx, s, r, c, ed, false, nil).OK
		}
		if sp.project == "" && mayInvite(ctx, s, r, c, ed.OK) {
			v.Invite = sp.base() + "/people#invite"
		}
		if !ed.OK {
			v.State = &levelState{Text: ed.Why}
			if ed.URL != "" {
				v.State.Link, v.State.LinkText = ed.URL, "How ↗"
			}
			if c.grant = s.stricterByGrant(ctx, r, c); c.grant {
				// An Admin given in Mergepace: Change on the rows a grant
				// may make stricter (levelRow).
				v.State = &levelState{Text: fmt.Sprintf(grantPageText, codeHostRoleWho(c))}
			}
		}
		switch tab {
		case orgTabHome:
			v.State = nil // nothing to change here
			fillWorkspaceHome(ctx, s, r, v, c, repos, sp)
			if sp.project != "" {
				if isHX(r) && r.URL.Query().Has("audit") {
					// "Show older" in Everything changed here, as on Rules.
					s.renderHX(w, r, "levels", "audit-page", s.levelAudit(ctx, r, c, sp.base(), v.CanEdit, v.Place))
					return
				}
				fillProjectHome(ctx, s, r, v, c, repos)
				// Its history stays readable here: a project's own
				// changes are kept at the project.
				v.Audit = s.levelAudit(ctx, r, c, sp.base(), v.CanEdit, v.Place)
			}
		case orgTabRules:
			if isHX(r) && r.URL.Query().Has("audit") {
				// "Show older" in Everything changed here: the next page alone.
				s.renderHX(w, r, "levels", "audit-page", s.levelAudit(ctx, r, c, sp.base(), v.CanEdit, v.Place))
				return
			}
			s.fillLevelRules(ctx, r, v, c, repos, open, orgPlace)
			if v.Groups != nil {
				v.AgentRules = s.levelAgentRules(ctx, r, v, c, repos)
				v.Coverage = s.levelCoverage(ctx, r, v, c, repos)
				v.Repeated = s.levelRepeatedOf(ctx, r, v, c, repos)
				v.Audit = s.levelAudit(ctx, r, c, sp.base(), v.CanEdit, v.Place)
			}
			if v.Try = s.levelTry(ctx, r, c, repos, r.URL.Query().Get("try"), orgPlace); v.Try != nil {
				v.Try.Page = v.Page
			}
		case orgTabProjects:
			v.Proj = s.buildProjectsView(ctx, r, c, v.CanGroup, v.Owner, pr)
		case orgTabHowMuch:
			s.fillLevelHowMuch(r, v, c, repos, open, orgPlace)
			v.Recent = s.orgRecentChanges(ctx, r, c, repos, v.CanEdit)
		case orgTabPeople:
			s.fillLevelPeople(r, v, sp, pres)
		case orgTabLinked:
			v.Linked = s.buildLinked(ctx, r, c, mo, sp, ores)
		case orgTabDecisions:
			v.Decisions = s.orgDecisions(ctx, repos)
		}
		if tab == orgTabRules && sp.project == "" {
			v.DecisionsLink = sp.base() + "/" + orgTabDecisions
		}
		if mo != nil && sp.project == "" {
			s.fillOrgOwn(ctx, r, v, c, mo, sp, tab, ores)
		}
		v.Answer = levelTabAnswer(v, tab, mo, len(repos))
	}
	if v.Res != nil {
		v.Res.Post, v.Res.Page, v.Res.Target = v.Post, v.Page, levelCardID(tab)
	}
	if pres != nil && s.renderHX(w, r, "levels", "people", v) {
		// A form of the People tab, answered with its block alone.
		return
	}
	if pr != nil && s.renderHX(w, r, "levels", "projects", v) {
		// A form of the Projects tab, answered with its block alone.
		return
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "levels", "layout.html", s.page(r, pageData{Title: v.Heading, Level: v}))
}

// levelPageHead fills v's heading, place and crumbs or tabs, for the level
// c (nil when it can't be read) of workspace mo (nil when it has none) at
// sp. org and orgPlace are the level's names so far; it answers them as the
// page calls the level.
func levelPageHead(ctx context.Context, s *Server, r *http.Request, v *levelPage, c *levelCall, mo *levelWorkspace, sp levelSpot, tab, org, orgPlace string) (string, string) {
	if c != nil {
		v.Owner = c.target.Owner
		org, orgPlace = "Workspace "+v.Owner, "workspace "+v.Owner
		v.Heading = "Workspace: " + v.Owner
		if s.Auth != nil {
			if u := s.Auth.Current(r); u != nil && u.ID > 0 && u.ID == c.target.OwnerID {
				// A person's own account: no organization to name.
				org, orgPlace = "Your account "+v.Owner, "your account "+v.Owner
				v.Heading = "Your account: " + v.Owner
			}
		}
		if mo != nil {
			// Its own name: a code account's login or "your account" is
			// no longer what the level is called (docs/design/orgs,
			// "Words on screen").
			org, orgPlace = "Workspace "+mo.org.Name, "workspace "+mo.org.Name
			v.Heading = "Workspace: " + mo.org.Name
		}
		v.Place = orgPlace
		if sp.project != "" {
			v.Heading, v.Place = "Project: "+c.project.Name, "project "+c.project.Name
		}
	}
	if sp.project != "" {
		here := "Project"
		if c != nil {
			here = "Project " + c.project.Name
		}
		// The organization's crumb leads there only when its page opens for
		// this person (the check the page makes, readOrgLevel): someone with
		// a role on the project alone gets the name as text.
		orgCrumb := levelCrumb{Text: org}
		if c != nil && s.readOrgLevel(ctx, r, &levelCall{db: c.db}, v.Owner) == nil {
			orgCrumb.Link = levelSpot{owner: v.Owner, slug: sp.slug}.base()
		}
		v.Crumbs = []levelCrumb{orgCrumb, {Text: here}}
		// No tabs: a project holds no settings and no roles (#656).
	} else if tab == orgTabLinked {
		settingsPageHead(v, mo)
	} else {
		v.Tabs = orgTabs(sp, tab)
	}
	return org, orgPlace
}

// levelTabAnswer is the line under the heading of tab, on the level page v
// of workspace mo (nil when it has none), whose repositories number repos.
func levelTabAnswer(v *levelPage, tab string, mo *levelWorkspace, repos int) string {
	switch tab {
	case orgTabHome:
		return v.Home.Answer
	case orgTabPeople:
		return "Who has which role in " + v.Place + ", and why."
	case orgTabDecisions:
		return orgDecisionsAnswer(repos)
	case orgTabLinked:
		return settingsAnswer(mo)
	case orgTabHowMuch:
		return howMuchAnswer(repos, v)
	}
	return levelAnswer(repos, v)
}

// orgTabs are a workspace's tabs in the design's order
// (docs/design/workspace, "Screens"): Home · Projects · People · Rules ·
// How much, with tab on. Its settings (name, connected accounts, plan,
// delete) are no tab: they are Settings › Workspace (#235).
func orgTabs(sp levelSpot, tab string) []levelTab {
	out := []levelTab{{Text: "Home", Link: sp.base(), On: tab == orgTabHome}, {Text: "Projects", Link: sp.base() + "/projects", On: tab == orgTabProjects}}
	return append(out, levelTab{Text: "People", Link: sp.base() + "/people", On: tab == orgTabPeople},
		levelTab{Text: "Rules", Link: sp.base() + "/rules", On: tab == orgTabRules || tab == orgTabDecisions}, levelTab{Text: "Team", Link: sp.base() + "/" + workspaceTabPath(orgTabHowMuch), On: tab == orgTabHowMuch})
}

// levelAnswer is the answer card's sentence: how many repositories the rules
// reach, and whether they may change them.
func levelAnswer(n int, v *levelPage) string {
	return levelReach(n, v, "follows these rules", "follow these rules", "rule")
}

// levelReach is the answer of the workspace's Rules and Team: "4 repositories
// you can see here follow these rules, unless they change them. 2 rules are
// set by the workspace or may only be made stricter."
func levelReach(n int, v *levelPage, one, many, what string) string {
	out := plural(n, "repository you can see here "+one+", unless it changes them.", "repositories you can see here "+many+", unless they change them.")
	held := 0
	for _, g := range v.Groups {
		for _, row := range g.Rows {
			if b := row.Marker.Below; !row.Elsewhere && !row.Marker.Locked && (b == belowStricter || b == belowLocked) {
				held++
			}
		}
	}
	if held > 0 {
		out += " " + plural(held, what+" is set by the workspace or may only be made stricter.", what+"s are set by the workspace or may only be made stricter.")
	}
	return out
}
