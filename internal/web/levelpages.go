package web

// A workspace's pages (docs/design/lean/README.md, "Pages"): Home, Defaults,
// People and Workspace at /w/{owner}, and a project's page at
// /w/{owner}/p/{project}, which is Home narrowed to it. This file reads the
// level a page is about and draws it; workspacepages.go fills the pages and
// their side panels, and internal/web/wspages works out what they say.
//
// Every change goes through the code the settings API uses
// (checkLevelChange then commitLevelChange for values and restores, planLock
// for locks), so the pages and /api/v1/levels/settings can't drift: the admin
// asked fresh, locks from above, the version read, and the same "Looser:"
// lines, asked before anything looser is saved.

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/looser"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/wspages"
)

// The workspace's pages; the others are orgTabPeople, orgTabLinked and
// orgTabDecisions.
const (
	orgTabHome     = "home"
	orgTabDefaults = "defaults"
	// orgTabKnowledge is what every repository knows (workspacepages.go).
	orgTabKnowledge = "knowledge"
	// The two pages that Defaults took the place of. A repository's marker
	// still says which of them its setting was on (workspaceTabPath).
	orgTabRules   = "rules"
	orgTabHowMuch = "how-much"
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

// orgRuleSettings are the merge rules a workspace sets, in the order "See the
// values for one repository" lists them.
var orgRuleSettings = []levels.Setting{levels.Mode, levels.Merge, levels.RiskyFiles, levels.StopAfterBreak, levels.FreshBase, levels.ApprovalCarriesOver,
	levels.AutoRevert, levels.RerunFailedOnMain, levels.Reviewers, levels.Train, levels.TrainSize, levels.TrainsAtOnce,
	levels.RecoveryMode, levels.RecoveryHelper, levels.RecoveryAfter, levels.RecoveryActions, levels.RecoveryChecks, levels.SuggestionsApply}

// orgRuleSetting reports whether s is one of them.
func orgRuleSetting(s levels.Setting) bool { return slices.Contains(orgRuleSettings, s) }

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
// merged in", "Undo the merge by itself").
const freshBaseOn = "on"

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

// levelLock is the question whether repositories may change a workspace's
// value of Setting, for a form that posts to Post.
type levelLock struct {
	Setting string
	Version int64
	Post    string
	// Locks are its answers.
	Locks []levelChoice
	// Q is the question itself.
	Q string
}

// levelAsk is a question asked before a save: the "Looser:" lines of a
// value or a restore, or the confirmation of a lock change.
type levelAsk struct {
	// Lines are what the question lists.
	Lines []string
	// Fields are what the yes button sends back, Key among them.
	Fields []levelField
	// Say is the question in plain words; Keep names what stays, when there
	// are better words for it than Say's.
	Say  looser.Question
	Keep string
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
	Undo    []levelField
	Ask     *levelAsk
	Problem string
	// Post is where the result's forms post; Page the Rules tab's address.
	Post, Page string
	// Target is the card the answer to Undo and the yes button replaces.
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

// levelPage is a workspace's or a project's page. The blocks after Post are
// what its side panels hold, filled as one opens (workspacePanel).
type levelPage struct {
	uiMsg
	Owner string
	// Heading is the page's name in the browser's tab, Head its own.
	Heading string
	Head    ui.PageHead
	// Place is how the page names the level in sentences: "workspace acme"
	// or "project Mobile app".
	Place string
	Tab   string
	// Tabs are the workspace's, in the app bar; Crumbs is the path above a
	// project's heading.
	Tabs   []wspages.Tab
	Crumbs []levelCrumb
	// Answer is Home's and Decisions' first line.
	Answer  string
	State   *levelState
	CanEdit bool
	// CanGroup is whether the person may group the workspace's repositories
	// (mayGroup): its members, not only those who may change its settings.
	CanGroup bool
	Res      *levelResult
	// Open is the panel the page is drawn with after a post; an address
	// names one itself (addressedPanel).
	Open string
	// Sections are the page's rows.
	Sections []ui.Features
	// NewOrg is New workspace (newWorkspacePage), in place of a page.
	NewOrg *newOrgView
	// Home is the workspace's Home, or a project's page; ProjectHead is a
	// project's Add repositories, Rename and Delete, for whoever may.
	Home        *workspaceHome
	ProjectHead *projectHead
	// People is who is here, and Roles what each role may do.
	People *peopleView
	Roles  []uiRow
	// Decisions is the workspace's Decisions page (orgdecisions.go).
	Decisions *orgDecisionsView

	// Post is where the forms of the blocks below post; Page is Defaults.
	Post, Page string
	Try        *levelTry
	Recent     *recentChanges
	Audit      *auditView
	Proj       *projectsView
	AgentRules *agentRulesView
	Usage      *levelUsage
	Shared     []uiRow
	Coverage   *levelCoverage
	Repeated   *levelRepeated
	Linked     *linkedView
	// Knowledge is the workspace's Knowledge page below its rows
	// (workspacepages.go).
	Knowledge *workspaceKnowledge

	at levelAt
}

// levelAt is what a level's page was read from, with what the last press on
// it left.
type levelAt struct {
	sp levelSpot
	// c is the level, nil when it can't be read or the workspace has no
	// connected account; mo the workspace, nil for an account in none.
	c     *levelCall
	mo    *levelWorkspace
	repos []string

	people   *peopleResult
	own      *orgResult
	projects *projectsView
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

// renderOrgWith shows the page tab of owner's workspace, with the panel open
// open and what a post of the groups left (pr).
func (s *Server) renderOrgWith(w http.ResponseWriter, r *http.Request, owner, tab string, code int, open string, pr *projectsView) {
	if mo := noCodeOrgOf(r); mo != nil {
		s.renderNoCodeOrg(w, r, mo, tab, code, nil)
		return
	}
	seen := s.ownerSeen(r, owner)
	if seen == "" {
		s.notFound(w, r)
		return
	}
	s.renderLevelTab(w, r, levelSpot{owner: seen}, tab, code, nil, open, pr, nil, nil)
}

// renderLevel shows sp's page on tab, with res (what a post of its settings
// left) and the panel open open.
func (s *Server) renderLevel(w http.ResponseWriter, r *http.Request, sp levelSpot, tab string, code int, res *levelResult, open string) {
	s.renderLevelTab(w, r, sp, tab, code, res, open, nil, nil, nil)
}

// openLevel reads the level at sp for its page tab: its names, its tabs and
// what the person on r may do there. missing: there is no such page for them.
func openLevel(ctx context.Context, s *Server, r *http.Request, sp levelSpot, tab string) (v *levelPage, missing bool) {
	v = &levelPage{Owner: sp.owner, Tab: tab, Heading: "Workspace: " + sp.owner, Place: "workspace " + sp.owner}
	if sp.project != "" {
		v.Heading, v.Place = "Group", "this group"
	}
	c, repos, state, missing := s.readLevelPageCall(ctx, r, sp)
	if missing {
		return nil, true
	}
	var mo *levelWorkspace
	if c != nil {
		if mo = s.levelWorkspaceOf(ctx, c); mo != nil {
			sp.slug = mo.org.Slug
		}
	}
	v.at = levelAt{sp: sp, c: c, mo: mo, repos: repos}
	v.Page, v.Post = sp.base()+"/"+orgTabDefaults, sp.base()+"/rules"
	if tab == orgTabKnowledge {
		v.Page = sp.base() + "/" + orgTabKnowledge
	}
	levelPageHead(ctx, s, r, v)
	if c == nil {
		v.State = state
		return v, false
	}
	ed := s.canEditLevel(ctx, r, c.target, false)
	v.CanEdit = ed.OK
	v.CanGroup = groupEdit(ctx, s, r, c, ed, false, nil).OK
	if !ed.OK {
		v.State = &levelState{Text: ed.Why}
		if ed.URL != "" {
			v.State.Link, v.State.LinkText = ed.URL, "How ↗"
		}
		if c.grant = s.stricterByGrant(ctx, r, c); c.grant {
			// An Admin given in Mergepace may only make things stricter.
			v.State = &levelState{Text: fmt.Sprintf(grantPageText, codeHostRoleWho(c))}
		}
	}
	return v, false
}

// renderLevelTab is renderLevel with what a change of the groups (pr), on
// People (pres) or of the workspace itself (ores: its accounts, its name,
// Delete) did.
func (s *Server) renderLevelTab(w http.ResponseWriter, r *http.Request, sp levelSpot, tab string, code int, res *levelResult, open string, pr *projectsView, pres *peopleResult, ores *orgResult) {
	ctx := r.Context()
	v, missing := openLevel(ctx, s, r, sp, tab)
	if missing {
		s.notFound(w, r)
		return
	}
	v.Res, v.Open, v.at.people, v.at.own, v.at.projects = res, open, pres, ores, pr
	if v.Res != nil {
		v.Res.Post, v.Res.Page, v.Res.Target = v.Post, v.Page, "#level-result"
	}
	c := v.at.c
	if isHX(r) && c != nil && r.Method == http.MethodGet && r.URL.Query().Has("audit") && (sp.project != "" || tab == orgTabLinked) {
		// "Show older" in Everything changed here: the next page alone.
		s.renderHX(w, r, "levels", "audit-page", s.levelAudit(ctx, r, c, auditPageAt(v.at.sp), v.CanEdit, v.Place))
		return
	}
	if c != nil {
		if s.answerLevelPart(w, r, v) {
			return
		}
		fillWorkspacePage(ctx, s, r, v)
	}
	if code != http.StatusOK {
		w.WriteHeader(code)
	}
	s.render(w, "levels", "layout.html", s.page(r, pageData{Title: v.Heading, Level: v}))
}

// levelPageHead fills v's names, and its tabs or, for a project, the path
// above it.
func levelPageHead(ctx context.Context, s *Server, r *http.Request, v *levelPage) {
	c, mo, sp := v.at.c, v.at.mo, v.at.sp
	org := "Workspace " + sp.owner
	if c != nil {
		v.Owner = c.target.Owner
		org, v.Place, v.Heading = "Workspace "+v.Owner, "workspace "+v.Owner, "Workspace: "+v.Owner
		if s.Auth != nil {
			if u := s.Auth.Current(r); u != nil && u.ID > 0 && u.ID == c.target.OwnerID {
				// A person's own account: no organization to name.
				org, v.Place, v.Heading = "Your account "+v.Owner, "your account "+v.Owner, "Your account: "+v.Owner
			}
		}
		if mo != nil {
			org, v.Place, v.Heading = "Workspace "+mo.org.Name, "workspace "+mo.org.Name, "Workspace: "+mo.org.Name
		}
		if sp.project != "" {
			v.Heading, v.Place = "Group: "+c.project.Name, "group "+c.project.Name
		}
	}
	if sp.project == "" {
		page := workspacePageOf(v.Tab)
		v.Head = wspages.Head(page)
		if page == featurelist.WorkspaceKnowledge {
			v.Head.Line = wspages.KnowledgeLine(cmp.Or(v.Place, "this workspace"))
			if mo != nil {
				v.Head.Line = wspages.KnowledgeLine(mo.org.Name)
			} else if c != nil {
				v.Head.Line = wspages.KnowledgeLine(c.target.Owner)
			}
		}
		if v.Tab == orgTabDecisions {
			v.Head = ui.PageHead{Title: "Decisions", Line: "What people decided, for agents to read."}
		}
		repos := 2 // unread: every page is offered
		if c != nil {
			if repos = len(v.at.repos); repos < 2 {
				repos += len(reposByRole(ctx, s, r, c, v.at.repos))
			}
		}
		v.Tabs = wspages.Tabs(sp.base(), page, repos)
		return
	}
	v.Head, v.Owner = ui.PageHead{Title: "Group"}, cmp.Or(v.Owner, sp.owner)
	here := "Group"
	if c != nil {
		v.Head.Title, here = c.project.Name, "Group "+c.project.Name
	}
	// The workspace's crumb leads there only when its page opens for this
	// person (the check the page makes, readOrgLevel): someone with a role on
	// the project alone gets the name as text.
	crumb := levelCrumb{Text: org}
	if c != nil && s.readOrgLevel(ctx, r, &levelCall{db: c.db}, v.Owner) == nil {
		crumb.Link = levelSpot{owner: v.Owner, slug: sp.slug}.base()
	}
	v.Crumbs = []levelCrumb{crumb, {Text: here}}
}

// workspacePageOf is the page tab is, or is under.
func workspacePageOf(tab string) featurelist.Page {
	switch tab {
	case orgTabHome:
		return featurelist.Home
	case orgTabPeople:
		return featurelist.People
	case orgTabLinked:
		return featurelist.Workspace
	case orgTabKnowledge:
		return featurelist.WorkspaceKnowledge
	}
	return featurelist.Defaults
}
