package web

import (
	"bytes"
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/panels"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/web/yoursettings"
	"github.com/mergepace/mergepace/internal/wording"
)

// SetupSource gives the Setup page the latest check of a repository
// (*setupcheck.Runner).
type SetupSource interface {
	Latest(repo string) (rows []setupcheck.Row, checked time.Time, ok bool)
}

// SetupRefresher checks a repository again now, for the Setup page's
// buttons (*setupcheck.Runner). A SetupSource without it keeps its rows
// until its own next check.
type SetupRefresher interface {
	Refresh(ctx context.Context, repo string) ([]setupcheck.Row, error)
}

// SetupSettings answers the Setup checker's questions about a repository's
// settings from the settings store and the database's state.
type SetupSettings struct {
	Store *settings.Store
	// DB says how Mergepace keeps its state now.
	DB func() setupcheck.Database
	// Now is the server's clock; nil reads the real one.
	Now func() time.Time
}

// now is s.Now, or the real clock when it isn't set.
func (s SetupSettings) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// SetupPrefetcher reads many repositories' latest checks at once, for a
// page listing them (All repositories), so each Latest after it reads
// nothing more (*setupcheck.Runner). A SetupSource without it is read one
// repository at a time.
type SetupPrefetcher interface {
	Prefetch(repos []string)
}

// SetupNotes keeps what Mergepace notes itself about a repository when it
// happens (how its check's last post went, why the status issue was
// refused, the first run done), where every server copy and a restart read
// it (*setupcheck.Runner, #1297). A SetupSource without it keeps none: those
// facts are not read.
type SetupNotes interface {
	Note(ctx context.Context, repo string, n setupcheck.Noted)
	Noted(repo string) setupcheck.Noted
}

var _ setupcheck.Settings = SetupSettings{}

var _ SetupNotes = (*setupcheck.Runner)(nil)

// SetupListed lets an event that names an account find its repositories
// Setup knows (*setupcheck.Runner), without a read of the code host.
type SetupListed interface {
	ListedUnder(owner string) []string
}

var _ SetupListed = (*setupcheck.Runner)(nil)

// note keeps n for repo (SetupNotes), when the Setup source keeps notes.
func (s *Server) note(ctx context.Context, repo string, n setupcheck.Noted) {
	if sn, ok := s.Setup.(SetupNotes); ok {
		sn.Note(ctx, repo, n)
	}
}

// noted is what was noted for repo (SetupNotes); nothing (not read) when
// the Setup source keeps no notes.
func (s *Server) noted(repo string) setupcheck.Noted {
	if sn, ok := s.Setup.(SetupNotes); ok {
		return sn.Noted(repo)
	}
	return setupcheck.Noted{}
}

var _ SetupRefresher = (*setupcheck.Runner)(nil)

// SetupEvents lets Mergepace's events ask for a repository's Setup rows to
// be checked again (*setupcheck.Runner): Changed when something Setup shows
// changed, Opened when someone opens the page. Many calls in a burst make
// one check, and rows that are fresh aren't read again. A SetupSource
// without it is checked on its own schedule only.
type SetupEvents interface {
	Changed(repo string)
	Opened(repo string)
}

var _ SetupEvents = (*setupcheck.Runner)(nil)

// setupChanged asks for repo's Setup rows to be checked again soon.
func (s *Server) setupChanged(repo string) {
	if e, ok := s.Setup.(SetupEvents); ok && repo != "" {
		e.Changed(repo)
	}
}

// setupOpened tells the Setup source that someone opened repo's Setup page.
func (s *Server) setupOpened(repo string) {
	if e, ok := s.Setup.(SetupEvents); ok {
		e.Opened(repo)
	}
}

// setupKnownFresh is how old a merge-check answer may be for the Setup
// rows to use it instead of reading the pull request again.
const setupKnownFresh = 10 * time.Minute

// KnownPulls gives the Setup checker what Mergepace already read about
// repo's open pull requests (github.KnownPulls): the Router's open pull
// requests (cached for a minute) and each one's merge-check answer when it
// is no older than setupKnownFresh. complete is false when the Router has
// no fresh list, the list leaves out a pull request from a fork, or any
// pull request has no fresh answer; the pull requests that have one are
// still given, so their conflicts aren't read again. It never calls the
// code host.
func (s *Server) KnownPulls(repo string) ([]github.KnownPull, bool) {
	if s.Router == nil {
		return nil, false
	}
	open, _, ok := s.Router.CachedOpenPulls(repo)
	if !ok {
		return nil, false
	}
	// The list leaves out pull requests from forks, so it isn't the whole
	// set: let the checker read them from the git host.
	complete := !s.Router.CachedHasForks(repo)
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	out := make([]github.KnownPull, 0, len(open))
	for _, p := range open {
		a, ok := q.answers.get(repo, p.Number)
		if !ok || a.ans.Head == "" || now.Sub(a.ans.Checked) > setupKnownFresh {
			complete = false
			continue
		}
		out = append(out, github.KnownPull{Number: p.Number, Head: a.ans.Head, Conflict: a.ans.conflict, Tests: a.ans.CI != "" && a.ans.CI != "none"})
	}
	return out, complete
}

var _ SetupPrefetcher = (*setupcheck.Runner)(nil)

// setupIDTimeout bounds one read of a repository's current ID for the
// Setup checker.
const setupIDTimeout = 10 * time.Second

// For gives the task label and the name of Mergepace's own check. The label
// comes from the settings of the repository with its current ID (#1124): a
// replaced repository gets the server's label, never the one saved for the
// repository that had the name before. While the ID can't be read
// (settings.ErrRepoIDUnknown, settings.ErrNoRepoID) no saved label is used:
// it is empty, so the checker falls back to its own default. That default
// may not be the repository's label, so the Setup page leaves the task
// label's row out then and shows the ID problem instead (renderSetupPage).
// Without IDs (Store.CurrentID unset) it reads by name.
func (s SetupSettings) For(repo string) (taskLabel, checkName string) {
	cfg, ok := s.config(repo)
	setupReads.keep(s.Store, repo, cfg, ok, s.now())
	if !ok {
		return "", CheckName
	}
	return cfg.Tasks.Label, CheckName
}

// QuestionLabel gives the question label, read as For reads the task
// label: "" while the repository's ID can't be read, so it isn't checked
// then and the Rules page doesn't say whether it is there. Right after For
// (the checker asks both in one check) it uses For's read, so both labels
// come from one lookup of the repository's ID.
func (s SetupSettings) QuestionLabel(repo string) string {
	cfg, ok, had := setupReads.take(s.Store, repo, s.now())
	if !had {
		cfg, ok = s.config(repo)
	}
	if !ok {
		return ""
	}
	return cfg.Tasks.QuestionLabel
}

// setupReads holds the settings For just read, for the QuestionLabel call
// that follows it in the same check.
var setupReads = &setupReadMemo{}

// setupReadKeep is how long For's read serves QuestionLabel: well within
// one check, so a label changed after it is read at the next check.
const setupReadKeep = 30 * time.Second

// setupReadMax bounds the reads held at once; each is taken by the
// QuestionLabel after it, so few are held at a time.
const setupReadMax = 1024

type setupReadKey struct {
	store *settings.Store
	repo  string
}

type setupRead struct {
	cfg config.Config
	ok  bool
	at  time.Time
}

// setupReadMemo is setupReads: one read per store and repository, each
// used once. When full, the organization with the most reads gives up its
// oldest, never another organization's, and nothing starts again from empty.
type setupReadMemo struct {
	mu sync.Mutex
	m  *listcache.LRU[setupReadKey, setupRead]
}

// lru is the cache, made on first use so a zero memo works. The caller
// holds mu.
func (m *setupReadMemo) lru() *listcache.LRU[setupReadKey, setupRead] {
	if m.m == nil {
		m.m = listcache.NewLRU[setupReadKey, setupRead](setupReadMax, setupReadMax, func(k setupReadKey) string { return ownerOf(k.repo) })
	}
	return m.m
}

func (m *setupReadMemo) keep(store *settings.Store, repo string, cfg config.Config, ok bool, now time.Time) {
	if store == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lru().Put(setupReadKey{store, strings.ToLower(repo)}, setupRead{cfg, ok, now})
}

// take gives and forgets the read kept for store and repo; had is false
// when there is none, or it is older than setupReadKeep.
func (m *setupReadMemo) take(store *settings.Store, repo string, now time.Time) (cfg config.Config, ok, had bool) {
	if store == nil {
		return config.Config{}, false, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	k := setupReadKey{store, strings.ToLower(repo)}
	r, has := m.lru().Get(k)
	if !has {
		return config.Config{}, false, false
	}
	m.m.Delete(k)
	if d := now.Sub(r.at); d < 0 || d >= setupReadKeep {
		return config.Config{}, false, false
	}
	return r.cfg, r.ok, true
}

var _ setupcheck.QuestionSettings = SetupSettings{}

// config is repo's settings as For reads them; false when they can't be
// used (no store, or the repository's ID can't be read).
func (s SetupSettings) config(repo string) (config.Config, bool) {
	if s.Store == nil {
		return config.Config{}, false
	}
	if s.Store.CurrentID == nil {
		return s.Store.Config(repo), true
	}
	ctx, cancel := context.WithTimeout(context.Background(), setupIDTimeout)
	defer cancel()
	host, id := s.Store.CurrentID(ctx, repo)
	cfg, err := s.Store.ConfigChecked(repo, host, id)
	if err != nil && !errors.Is(err, settings.ErrReplaced) {
		return config.Config{}, false
	}
	return cfg, true
}

// CheckPosted is NotRead: how the last post went is what Mergepace noted
// when it posted (Server.note, read first by the Setup checker); nothing
// noted stays not read.
func (s SetupSettings) CheckPosted(string) setupcheck.Check { return setupcheck.NotRead }

// Database says how Mergepace keeps its state.
func (s SetupSettings) Database() setupcheck.Database {
	if s.DB == nil {
		return setupcheck.DatabaseNotRead
	}
	return s.DB()
}

// setupRow is a row as the page shows it.
type setupRow struct {
	uiMsg
	setupcheck.Row
	// srv draws the row's own content (UI).
	srv *Server
	// Repo is the repository, for the buttons a card answered alone
	// (setupAnswer) draws.
	Repo       string
	Link, Href string      // the done list's link
	Links      []setupLink // the card's links and buttons, in the mockup's order
	// Undo is the done list's "Undo" button (the check is required).
	Undo bool
	// Manual shows "Do it by hand on GitHub instead" (the required check's
	// card, when one press would do it or the press needs a permission).
	Manual bool
	// Error is what went wrong when this row's button was just pressed.
	Error string
	// Copy is text to copy by hand, with a Copy button (the status issue's
	// lines when .mergepace.yml already exists); empty: none.
	Copy string
	// Usage is the usage row's card (tabs, copy buttons, Test); nil on
	// every other row.
	Usage *usageCard
	// Anchor is the row's id on the page in place of "setup-" and its key
	// (the agents-take-tasks card's, which other pages link to).
	Anchor string
	// Looser are the "Looser:" lines the row's first button confirms,
	// shown above its buttons.
	Looser []string
	// Opened is the pull request "Open a pull request with a test run" just
	// opened or updated, on the tests row.
	Opened *changeOpened
	// Plan: the row is "Require Mergepace's check" blocked by the host's
	// plan. It is a note, never a tick (#3747).
	Plan bool
}

// setupLink is a link or, with Action, a button on a card. Primary is the
// one filled button.
type setupLink struct {
	Text, Href string
	Primary    bool
	// Action is the address the button posts to; empty for a link.
	Action string
	// Reload keeps the button a plain post: its handler answers a whole
	// page, not a card (no hx-post).
	Reload bool
	// Bypass, on the "Require it" and "Fix it" buttons, is the "Looser:" line of the
	// choice "Let admins merge by hand if Mergepace is down", shown in the
	// button's form; empty: no choice.
	Bypass string
	// Confirm is sent back with the button: the "Looser:" line it shows.
	Confirm string
	// Starter, on the "Require it" button, names the sets still missing of
	// Security basics + Tests with code, ticked (#3493): pressing the button
	// adds them too. StarterMany says there are two, StarterHint what they do.
	// Starter is built from the packs' fixed titles, never outside text.
	Starter     template.HTML
	StarterHint string
	StarterMany bool
	// Ask, on a button that removes something, is the question it asks
	// first: the button shows outlined in red, and opens the question.
	Ask string
	// Fields are the picks and lines the button's form asks first.
	Fields []setupField
}

// setupCan is what the person viewing the page may press: Edit (an admin,
// or anyone without sign-in) the buttons that only touch Mergepace or the
// task label, Require also those that change GitHub's rulesets (they need
// sign-in, so Mergepace can ask GitHub who is pressing).
type setupCan struct {
	Edit, Require bool
	// Admin: the person runs this server (serverAdmin), so cards may name
	// server settings and link to the GitHub App owner's pages.
	Admin bool
	// Labels is what creating the task label still needs from the code
	// host, read only when the label is missing and the person may create
	// it; nil: not read (the card offers "Create the label" as before).
	Labels *labelAsk
	// StatusIssue is what the status issue's row offers; nil: the server
	// keeps no status issues.
	StatusIssue *statusIssueView
	// Billing is where the code host's plan is changed (codehost.Billing),
	// for the card that says the plan doesn't allow a required check;
	// empty: the card has no link there.
	Billing []codehost.Link
	// Alerts: the person may see the repository's security alerts on the
	// code host (alertsShown). Otherwise the security alerts row says
	// whether alerts are on, without the open count (#2667).
	Alerts bool
	// RunsAs: the reviewer rows offer "Use my account for the reviewer
	// launchers" (#2908): the person may edit, signed in with GitHub, and
	// a reviewer launcher here gets no approval key only because it runs
	// as no one.
	RunsAs bool
	// Starter is what the tests row offers when no tests run
	// (starterOfferFor).
	Starter starterOffer
	// Rules is what the Rules for agents row offers; nil: nothing.
	Rules *setupRulesView
	// Install is where the install's permissions are accepted for this
	// repository (installPage); empty: the host's list of installations.
	Install codehost.Link
	// OwnCheck is where the server's install is let receive the merge
	// queue's events (SetupOwnCheck), for the merge queue's card when
	// Mergepace's check doesn't get them and the person runs the server;
	// empty: no link.
	OwnCheck codehost.Link
	// AppInstall is where the app is installed on another account
	// (appInstallURL), for the card of the server file's links waiting
	// for the code host; "": no link.
	AppInstall string
}

// labelAsk is what creating repo's task label still needs from the code
// host (codehost.Plan for codehost.Labels), with the label's name.
type labelAsk struct {
	Trip  codehost.Trip
	Label string
}

// asking says whether the card sends the person to accept a permission
// ("Allow labels ↗") instead of offering "Create the label".
func (l *labelAsk) asking() bool { return l != nil && !l.Trip.Unread && len(l.Trip.Ask) > 0 }

// cannot says whether Mergepace can't create the label here at all (the
// host can't be asked for it): the card says how by hand.
func (l *labelAsk) cannot() bool {
	return l != nil && !l.Trip.Unread && len(l.Trip.Ask) == 0 && len(l.Trip.Cannot) > 0
}

// The Setup buttons' addresses, under /r/{owner}/{name}/setup/.
const (
	setupRequire   = "require"
	setupUnrequire = "unrequire"
	setupLabel     = "label"
	setupCheck     = "check"
	setupCheckPost = "check-post" // the refused check's card only
	setupPutOff    = "put-off"
	setupShowAgain = "show-again"
	setupBypass    = "admin-bypass"
	// setupUsageReport is "Add the usage report" (#2993): Mergepace opens
	// a pull request with the hook and the merged settings.
	setupUsageReport = "usage-report"
	// setupSaveWork is "Save work as it goes" (#1478): Mergepace turns
	// save_work on and opens a pull request with the script and its hooks.
	setupSaveWork = "save-work"
	// setupRunsAsMe is "Use my account for the reviewer connections"
	// (#2908), registered with the launcher routes (reviewersRunAsMe).
	setupRunsAsMe = "reviewers-run-as-me"
)

// keyReviewerAccount is the Setup row shown while a launcher's reviewer
// runs sign in as the builders' account, so their approvals don't count
// (reviewersHeldRow, #1901). Its card has one action, "Pick an account"
// (setupPickAccountHref).
const keyReviewerAccount = "reviewer_account"

// reviewerAccountRow is that row for the builders' login and the tier of
// the held reviewer launcher (the launchers reviewersHeldRow reads). An
// empty login or tier leaves that part out of the words.
func reviewerAccountRow(login, tier string) setupcheck.Row {
	who := "the same account as builders"
	if login != "" {
		who = login + ", the same account as builders"
	}
	pick := "Pick another account for Reviewer"
	if tier != "" {
		pick += " · " + tier
	}
	return setupcheck.Row{
		Key:        keyReviewerAccount,
		State:      setupcheck.Problem,
		Title:      "Make reviewer approvals count",
		Detail:     "Reviewers run as " + who + ", so pull requests that need 2 reviewer agents never get them. " + pick + ".",
		NoteDetail: reviewerAccountNote,
	}
}

// reviewerAccountNote is the line under "Pick an account": a launcher's
// runs sign in through the routine's own account, so the other account
// saves its own reviewer routine.
const reviewerAccountNote = "Sign in there with the other GitHub account and save the reviewer routine: it runs as whoever saves it."

// setupPickAccountHref is where "Pick an account" opens: Agents › Add an
// agent.
func setupPickAccountHref(repo string) string { return "/r/" + repo + "/agents?open=addagent" }

// keyReviewerNoKey is the Setup row shown while a launcher's reviewer runs
// got no approval key twice in a row (#2429). Its card has one link, to the
// Agents tab, where the launcher can be paused and resumed.
const keyReviewerNoKey = "reviewer_no_key"

// reviewerNoKeyRow is that row.
var reviewerNoKeyRow = setupcheck.Row{
	Key:    keyReviewerNoKey,
	State:  setupcheck.Problem,
	Title:  "Your reviewer agents' approvals don't count",
	Detail: "Your reviewer launcher's last two runs got no approval key, so their approvals don't count here. Check that its task is the one setup line and that its runs_as is the account its runs sign in as, then pause and resume the launcher. If that doesn't help, use a second reviewer account.",
}

// reviewerRunsAsRow is the no-key row (keyReviewerNoKey) shown when a
// reviewer launcher that runs as no one had its last run's approval
// refused, so its runs get no approval key (reviewersWithoutRunsAs,
// #2908). Its card leads with "Use my account for the reviewer connections".
var reviewerRunsAsRow = setupcheck.Row{
	Key:    keyReviewerNoKey,
	State:  setupcheck.Problem,
	Title:  "Your reviewer agents' approvals don't count",
	Detail: "Your reviewer launcher doesn't say which GitHub account its runs sign in as, so they get no approval key and their approvals don't count here. If its routine runs on your GitHub account, use your account for it.",
}

// keyPlannerAgent is the Setup row shown while repo's planner setting is
// on and none of its launchers serves the planner role, so no planner can
// start (launch design, "Mergepace runs the team" part 4: the dispatcher
// holds with "No agent can plan"; #2389). Its card has one link, to the
// Agents tab's line saying new routines and webhooks serve the planner.
const keyPlannerAgent = "planner_agent"

// plannerAgentRow is that row.
var plannerAgentRow = setupcheck.Row{
	Key:    keyPlannerAgent,
	State:  setupcheck.Problem,
	Title:  "Turn on a planner agent",
	Detail: "The planner is on, but none of your agents can plan, so builders' questions wait for a person. Add a routine or webhook: new ones serve every role, the planner too.",
}

// keyPlannerSuggest is the optional Setup row suggesting the planner's
// "Answer questions" while it is off and a builder's question has waited
// more than plannerSuggestAfter (launch design, part 4: "Setup suggests
// questions when an issue has carried the question label for more than an
// hour"; #2389). Its one link opens the setting on the Merging page, which
// lists the "Looser:" line before it is saved.
const keyPlannerSuggest = "planner_suggest"

// plannerSuggestRow is that row.
var plannerSuggestRow = setupcheck.Row{
	Key:    keyPlannerSuggest,
	State:  setupcheck.Optional,
	Title:  "Let a planner agent answer builders' questions",
	Detail: "A builder's question has waited more than an hour for an answer. With the planner set to answer questions, Mergepace starts an agent that answers from your agent rules and designs, or says that a person must decide.",
}

// plannerSuggestAfter is how long a question waits before Setup suggests
// the planner.
const plannerSuggestAfter = time.Hour

// plannerSettingOf is repo's planner setting in force, and false when it
// can't be read (no router, or settings Mergepace can't read): neither
// planner row shows then, as Mergepace doesn't know.
func (s *Server) plannerSettingOf(repo string) (config.Config, bool) {
	if s.Router == nil {
		return config.Config{}, false
	}
	cfg, err := s.Router.ConfigOf(repo)
	return cfg, err == nil
}

// plannerAgentNeeded reports whether Setup shows plannerAgentRow for repo:
// the planner setting is on (questions or higher) and its launchers were
// read and none serves the planner role. Without the launcher store, or
// when they can't be read, it doesn't show: the row only shows when
// Mergepace knows. A paused or failing planner launcher still serves the
// role: the dispatcher's hold says what to fix for it.
func (s *Server) plannerAgentNeeded(ctx context.Context, repo string) bool {
	if !s.plannerOn(repo) || s.Launch.Store == nil {
		return false
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return false
	}
	return !slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return l.ServesRole(launcher.RolePlanner) })
}

// plannerSuggested reports whether Setup shows plannerSuggestRow for repo:
// the planner setting is off (or can't be read: it counts as off) and an
// issue or pull request carrying the question label has a "Question:"
// comment from an account with write access written more than
// plannerSuggestAfter ago (route.Questions.Waiting, read at most once a
// minute per repository; only refs and times, never the comments' text).
// A comment from anyone else never makes the suggestion. Settings that
// can't be read suggest nothing.
func (s *Server) plannerSuggested(ctx context.Context, repo string) bool {
	cfg, ok := s.plannerSettingOf(repo)
	if !ok || cfg.PlannerLevel() != config.PlannerOff || strings.TrimSpace(cfg.Tasks.QuestionLabel) == "" {
		return false
	}
	list, _ := questionsOf(s).Waiting(ctx, repo)
	now := s.Now()
	return slices.ContainsFunc(list, func(q route.Question) bool { return now.Sub(q.At) > plannerSuggestAfter })
}

// setupReviewers is what the Setup row about reviewer agents needs
// (setupcheck.ReviewersRow, #1778): reviewersFact with Other and By kept
// only when a rule asks for 2 or more reviewer agents, the only case the
// row names them. Rules that can't be read are not read (unknown).
func (s *Server) setupReviewers(ctx context.Context, repo string) setupcheck.Reviewers {
	r := s.reviewersFact(ctx, repo)
	if r.Most < 2 {
		r.Other, r.By = false, ""
	}
	return r
}

// reviewersFact is the one check of whether repo's merge rules can get
// their reviewer agents, for Setup, Rules › What's on now and Customize
// alike (#2999): the most reviewer agents repo's merge rules ask for, read
// as the merge decision reads them (policyChecked: with the found entries,
// and a replaced repository's server defaults), and whether a reviewer
// other than Mergepace's own starts can approve there: a trusted reviewer
// account in the rules, or a working access key for repo that isn't a
// builder's (a reviewer worker key doesn't count: its runs are Mergepace's
// starts, which count as one reviewer). The answer's By says which one did
// (setupcheck.ReviewersBy...), for the done row to name (#2122). Other is
// answered whatever Most is, so a line being edited to ask for 2 is
// checked the same way. Rules that can't be read are not read (unknown).
func (s *Server) reviewersFact(ctx context.Context, repo string) setupcheck.Reviewers {
	p, err := s.policyChecked(ctx, repo)
	if settingsStop(err) {
		return setupcheck.Reviewers{}
	}
	most := max(p.Default.ReviewersNeeded(), 1)
	for _, rule := range p.Rules {
		most = max(most, rule.Then.ReviewersNeeded())
	}
	r := setupcheck.Reviewers{Read: true, Most: most}
	switch {
	case len(p.Reviewers) > 0:
		r.Other, r.By = true, setupcheck.ReviewersByTrusted
	case slices.ContainsFunc(s.repoKeys(repo), func(k agenttoken.Issued) bool {
		return k.Kind == "" && k.Role != agenttoken.RoleBuilder
	}):
		r.Other, r.By = true, setupcheck.ReviewersByKey
	}
	return r
}

// reviewersFixHref is where the fix for "a rule needs 2 reviewer agents,
// but Mergepace's own starts count as one" opens: Setup's reviewers row,
// Rules › What's on now's "Fix it" and Customize's hint all lead there:
// Agents › Add an agent, where Pick an account sets the second reviewer
// account (#3091).
func reviewersFixHref(repo string) string { return "/r/" + repo + "/agents?open=addagent" }

// repoKeys are repo's working access keys (not its worker keys, which
// list repositories), newest first.
func (s *Server) repoKeys(repo string) []agenttoken.Issued {
	var out []agenttoken.Issued
	for _, k := range s.Issued.LiveFor(repo, s.Now()) {
		if k.Kind == "" {
			out = append(out, k)
		}
	}
	return out
}

// putOffRequired is the Setup row "Not now" puts off.
const putOffRequired = setupcheck.KeyRequired

// setupData is the Setup page.
type setupData struct {
	uiMsg
	Repo    string
	Checked time.Time
	Ready   bool // a check has finished
	// Away is the host of a repository Setup can't check, "" for the others.
	Away     string
	NoApp    bool // no runner: Mergepace has no GitHub App
	CanEdit  bool
	Headline string // the heading while nothing is left (Heading)
	// Count is the one count of what is left (setFlow), as Settings' row,
	// Today and Agents say it (setupStateFor).
	Count    yoursettings.SetupLeft
	Todo     []setupRow // problems, then unknown rows
	Done     []setupRow
	Optional []setupRow
	Total    int
	Problems int
	// PutOff is true when "Require Mergepace's check" is put
	// off: its card is out of the list, and the put-off line shows.
	PutOff bool
	// Progress is the progress bar's words ("6 of 9 done, 1 put off").
	Progress string
	// Notice is what a button just did, when its row left the page
	// ("Use my account for the reviewer connections", #2908).
	Notice string
	// Error is what went wrong when a button was just pressed, for a
	// row no longer on the page (shown at the top).
	Error string
	// DoneOpen opens the done list: a button pressed in it failed.
	DoneOpen bool
	// JobLine says which background jobs failed in the last hour
	// (safe.Jobs); empty when none did.
	JobLine string
	// ConflictsLine says in one line that conflict fixes add builder
	// starts, and where to turn them off; empty when they are off here.
	ConflictsLine string
	// ConflictsHref links the line to the checkbox on the Merging page.
	ConflictsHref string
	// OrgLimits, for whoever runs the server only, are the organizations
	// at 80% or more of a cap this server sets, worst first, at most
	// setupOrgLimitsMax, each with its lines (orgsNearCaps).
	OrgLimits []string
	// Reading: the view shows the last answer (or, with Strict, only what
	// this copy holds) while its live reads still run; Refresh: the part
	// asks again once by itself. Failed: the page's own refresh still found
	// them running, so it keeps the last answer and says so. From is when
	// the answer shown was read.
	Reading, Refresh, Failed, Strict bool
	From                             time.Time
	// Flow is the 9 steps (setupFlow), in order; empty until a check has
	// finished.
	Flow []setupStep
	// Behind is Setup's row on the page behind the panel, as it is now, for
	// the answer to a press with script.
	Behind *ui.Row
	// MergeSaved: the repository saved who may merge on Rules, so step 3 is
	// done even when the host doesn't require Mergepace's check (#3660).
	MergeSaved bool
	// Worked: a task was handed out here or an agent's pull request
	// merged; Team: agents are being started (added, asking or working).
	// Both make steps 4 and 6 done when the first run didn't see it
	// (#3747).
	Worked, Team bool
	// Landing, Merged: the path without tasks is on, and a pull request
	// already merged through Mergepace (setupcheck.StepFacts).
	Landing, Merged bool
	// NoModes: this server keeps no settings, so there is no mode to pick
	// and the last step isn't one.
	NoModes bool
}

// AllDone says every step of the 9 that isn't optional is done: the page
// then shows its done card (docs/design/ui, SetupDone).
func (d *setupData) AllDone() bool { return d.Count.Done() }

// Heading is the line over the steps: what is left, by its kind, from the
// page's one count; Headline when nothing is. HeadingOther follows it.
func (d *setupData) Heading() string {
	if d.Count.Reading == 0 || d.Strict {
		return d.leftLine()
	}
	if d.Count.Left() == 0 {
		return stillChecking
	}
	return strings.TrimSpace("Still checking: " + lowerFirst(d.leftLine())) // the count can still grow
}

func (d *setupData) leftLine() string {
	var kinds []string
	if n := d.Count.Steps(); n > 0 {
		kinds = append(kinds, plainCount(n)+" needed "+wording.Plural(n, "step", "steps"))
	}
	if n := d.Count.Optional; n > 0 {
		kinds = append(kinds, plainCount(n)+" optional "+wording.Plural(n, "step", "steps"))
	}
	switch {
	case d.Count.Left() == 0:
		return d.Headline
	case len(kinds) == 0:
		return ""
	case len(kinds) == 2 && d.Count.Checks > 0:
		return kinds[0] + ", " + lowerFirst(kinds[1]) + ", and"
	case d.Count.Checks > 0:
		return kinds[0] + ", and"
	case len(kinds) == 2:
		return kinds[0] + " and " + lowerFirst(kinds[1]) + " left"
	}
	return kinds[0] + " left"
}

// HeadingOther is the heading's link to Other checks, with the number that
// section shows; "" when no other check has a problem.
func (d *setupData) HeadingOther() string {
	n := d.Count.Checks
	if n == 0 {
		return ""
	}
	text := plainCount(n) + " other " + wording.Plural(n, "check", "checks") + " to look at"
	if d.Count.Left() > n {
		return lowerFirst(text)
	}
	return text
}

// TodayHref is where the done card's Open Today goes.
func (d *setupData) TodayHref() string { return "/r/" + d.Repo }

// setupOrgLimitsMax is how many organizations Setup lists near this
// server's caps (launch design, "Seen before it bites").
const setupOrgLimitsMax = 20

// setupOrgLimitsFor is how long that count is kept.
const setupOrgLimitsFor = time.Minute

// orgsNearCaps are the organizations at 80% or more of any cap this
// server sets per organization, worst first, at most setupOrgLimitsMax,
// one line each; none when the counts can't be read. Only for whoever runs
// the server: the lines name other organizations' numbers. The count is
// server-wide, so it is kept for setupOrgLimitsFor per copy; a count that
// failed isn't kept (the next view tries again).
func (s *Server) orgsNearCaps(ctx context.Context) []string {
	rd := s.orgUseReader()
	if rd == nil {
		return nil
	}
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	if q.dispatch.orgNearRead && now.Sub(q.dispatch.orgNearAt) < setupOrgLimitsFor && !now.Before(q.dispatch.orgNearAt) {
		out := q.dispatch.orgNear
		q.mu.Unlock()
		return out
	}
	q.mu.Unlock()
	out, ok := s.countOrgsNearCaps(ctx, rd)
	if ok {
		q.mu.Lock()
		q.dispatch.orgNear, q.dispatch.orgNearAt, q.dispatch.orgNearRead = out, now, true
		q.mu.Unlock()
	}
	return out
}

// countOrgsNearCaps is orgsNearCaps' count; ok is false when it can't be read.
func (s *Server) countOrgsNearCaps(ctx context.Context, rd OrgUseReader) (out []string, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, orgUseWithin)
	defer cancel()
	counts, err := rd.OrgUse(ctx, nil, s.Now())
	if err != nil {
		s.Log.Warn("Setup: couldn't count the organizations' use of this server's limits; the list is left out", "err", err)
		return nil, false
	}
	for _, near := range orglimits.NearOrgs(s.orgCaps(), counts, setupOrgLimitsMax) {
		texts := make([]string, len(near))
		for i, n := range near {
			texts[i] = n.Text()
		}
		out = append(out, strings.Join(texts, " "))
	}
	return out, true
}

// alertsDetailWithoutCount is the security alerts row's detail for someone
// who may not see the open count: the checker's text without its last
// sentence ("{n} open."). Should the text not end that way, the detail is
// left out rather than risk showing the number (fail closed).
func alertsDetailWithoutCount(r setupcheck.Row) string {
	if r.State != setupcheck.Done {
		return r.Detail
	}
	if d, ok := strings.CutSuffix(r.Detail, " "+strconv.Itoa(r.Count)+" open."); ok && !strings.ContainsAny(d, "0123456789") {
		return d
	}
	return ""
}

// setupTab is how many of repo's Setup steps and checks are left (0 before
// the first check), and whether one is put off, from its one count.
func (s *Server) setupTab(ctx context.Context, repo string) (todo int, putOff bool) {
	st := s.setupStateFor(ctx, repo)
	return st.Todo, st.PutOff
}

// setupPage is GET /r/{owner}/{name}/setup: the repository's own page, where
// Setup is a panel (settingsPanel) opened by ?open=setup; the panel asks here
// for its part again while it is still reading (setup.html).
func (s *Server) setupPage(w http.ResponseWriter, r *http.Request) {
	// Who may open the repository is always checked live here. The person's
	// list and role are read beside it, as on the other pages
	// (firstPaintAccess), not after it.
	repoListAhead(s, r)
	repo, ok := s.pathRepo(w, r)
	if !ok {
		return
	}
	roleAhead(s, r, repo)
	if s.Router != nil {
		// The Setup numbers in the page's frame need the settings in force,
		// which wait for the check of the repository's own file: started
		// now, they join it.
		s.goBackground("settings ahead of Setup", func() { _, _ = s.Router.ConfigOf(repo) })
	}
	s.rememberRepo(w, r, repo)
	if isHX(r) {
		s.renderHX(w, r, "setup", "setuppart", s.setupView(r, repo, setupProblem{}))
		return
	}
	if q := r.URL.Query(); len(q) > 0 && !q.Has("open") {
		// Its old address, with what a button left in the query.
		settingsMovedTo(w, r, setupAt(repo))
		return
	}
	s.repoSetupPage(w, r, repo)
}

// setupProblem is what went wrong when a Setup button was just pressed:
// Text, shown on the card of row Key (or at the top when that row isn't on
// the page), with Links added to that card.
type setupProblem struct {
	Key, Text string
	// Done: Text says what the button did, not what went wrong.
	Done  bool
	Links []setupLink
	// Usage is what "How much can agents use?" was just posted with.
	Usage *usageState
	// Opened is the pull request "Add the usage report" just opened or
	// updated.
	Opened *changeOpened
}

// renderSetupPage shows repo's setup on its page, with p when a button just
// failed. A plain view answers at once from what Mergepace last knew
// (setupAtOnce) and refreshes the part still reading by itself; a view right
// after a button, a save or a usage test waits for its reads, as it always did.
func (s *Server) renderSetupPage(w http.ResponseWriter, r *http.Request, repo string, p setupProblem) {
	settingsAgain(s, w, r, repo, "setup", panels.Result{}, drawn(s, &ui.Panel{ID: "setup"}, "setup", "setuppart", s.setupView(r, repo, p)))
}

// setupView is the Setup tab's page data, with p when a button just failed.
func (s *Server) setupView(r *http.Request, repo string, p setupProblem) pageData {
	d := s.page(r, pageData{Title: "Setup for " + repo, Repo: repo, Repos: s.myRepos(r), Tab: tabSetup})
	var live setupLive
	if r.Method == http.MethodPost {
		// The answer to a button shows one card from what Mergepace keeps,
		// plus the check that was just made: it reads nothing more from the
		// code host before it answers (#846).
		r = r.WithContext(withKeptHost(r.Context()))
	}
	if setupQuickView(r, p) {
		live = s.setupAtOnce(r, repo)
	} else {
		live = s.setupRead(r, repo)
	}
	d.FirstNext, d.First, d.Usage = live.FirstNext, live.First, live.Usage
	if p.Usage != nil {
		d.Usage = s.usageForm(r, repo, usageBackSetup, usageStateOf(r, p.Usage))
	}
	sd := live.Page.clone()
	idErr := live.IDErr
	if p.Text == "" && r.Method == http.MethodGet && r.URL.Query().Get("saved") == savedLabel {
		p.Text, p.Done = s.labelCreatedText(r.Context(), repo), true
	}
	if p.Text != "" && p.Done {
		sd.Notice = p.Text
	} else if p.Text != "" {
		sd.Error = p.Text
		for _, list := range [][]setupRow{sd.Todo, sd.Done, sd.Optional} {
			for i := range list {
				if list[i].Key != p.Key {
					continue
				}
				list[i].Error, sd.Error = p.Text, ""
				sd.DoneOpen = sd.DoneOpen || list[i].State == setupcheck.Done
				list[i].Links = append(list[i].Links, p.Links...)
				if p.Key == setupcheck.KeyRequired && list[i].State == setupcheck.Problem {
					list[i].Manual = true // the problem may say "follow the steps below"
				}
			}
		}
	}
	if p.Key == setupcheck.KeyTests && p.Opened != nil {
		for _, list := range [][]setupRow{sd.Todo, sd.Done, sd.Optional} {
			for i := range list {
				if list[i].Key == setupcheck.KeyTests {
					list[i].Opened = p.Opened
				}
			}
		}
	}
	if (p.Key == setupcheck.KeyUsageReport || p.Key == keySaveWork) && (p.Opened != nil || p.Text != "") {
		usagePressed(&sd, p)
	}
	if idErr != nil && sd.Error == "" {
		// It says what to do next ("Check that the code host is
		// reachable, then try again").
		sd.Error = idErr.Error()
	}
	if missing := s.missingStarterPacks(repo, setupCan{Edit: sd.CanEdit}); len(missing) > 0 {
		for i := range sd.Todo {
			for j := range sd.Todo[i].Links {
				if l := &sd.Todo[i].Links[j]; sd.Todo[i].Key == setupcheck.KeyRequired && l.Action == "/r/"+repo+"/setup/"+setupRequire {
					l.Starter, l.StarterHint, l.StarterMany = template.HTML(starterNames(missing)), starterHints(missing), len(missing) > 1
				}
			}
		}
	}
	// Server-wide, so shown whatever the Setup state: the Overview's notice
	// links here and must find it.
	sd.JobLine = jobFailureLine()
	// As saved, without the repository's own file (conflictsOn): the file
	// can't change this, and its check is a read of the code host.
	if cfg, err := s.repoConfigSaved(r.Context(), repo); err == nil && s.Router != nil && cfg.ConflictsOn() && sd.Ready {
		sd.ConflictsLine = "Mergepace starts a builder to fix an agent's pull request that conflicts with the default branch. That adds builder starts."
		sd.ConflictsHref = "/r/" + repo + "/merging?open=conflict"
	}
	if s.serverAdmin(r) {
		sd.OrgLimits = s.orgsNearCaps(r.Context())
	}
	for _, list := range [][]setupRow{sd.Todo, sd.Done, sd.Optional} {
		for i := range list {
			list[i].Repo = repo
		}
	}
	if own := hostInfo(s.Router, repo); own != nil && !sd.Ready {
		sd.Away, sd.Error = own.Title, ""
	}
	usagePrimary(&sd)
	if sd.Ready {
		sd.MergeSaved = s.mergeSaved(r.Context(), repo)
		sd.Worked, sd.Team = s.setupActivity(r.Context(), repo)
		sd.NoModes = s.Settings == nil
		s.setupPath(r.Context(), repo, &sd)
		sd.setFlow(d.First, true) // the first run's screen here is outlined (Quiet)
	}
	if isHX(r) { // the row behind the panel says what is left now
		if f, ok := featureAt("setup"); ok {
			sp := panelSpot{repo: repo, base: repoPath(repo)}
			pv := &panelValues{s: s, r: r, ctx: r.Context(), sp: sp, base: s.Config}
			row := panels.Row(f, pv, sp.at(f))
			settingsRow(r.Context(), s, r, sp, f, &row)
			row.Swap, sd.Behind = true, &row
		}
	}
	d.SetupPage = &sd
	return d
}

// setupAnswer answers a Setup button pressed with script (no reloads,
// #2981): only the card the button is on, with the steps-left count out of
// band, errors included (200: htmx drops other answers). When the card
// moved to another list, or the button isn't on a card, it answers the
// whole Setup part instead, and says so with HX-Retarget. It reports false,
// and writes nothing, for a plain post: the caller answers as without
// script (a page, or a redirect).
func (s *Server) setupAnswer(w http.ResponseWriter, r *http.Request, repo string, p setupProblem) bool {
	if !isHX(r) {
		return false
	}
	d := s.setupView(r, repo, p)
	in := r.PostFormValue("in")
	block := map[string]string{"todo": "setuptodo", "done": "setupdone", "optional": "setupopt"}[in]
	var row *setupRow
	if sd := d.SetupPage; sd != nil && block != "" {
		list := map[string][]setupRow{"todo": sd.Todo, "done": sd.Done, "optional": sd.Optional}[in]
		for i := range list {
			if list[i].Key == p.Key {
				row = &list[i]
			}
		}
	}
	if sd := d.SetupPage; row == nil && sd != nil && block != "" {
		// A check that is one of the 9 steps: its card sits in the step.
		for i := range sd.Flow {
			if r := sd.Flow[i].Row; r != nil && r.Key == p.Key && setupListOf(r.State) == in {
				row = r
			}
		}
	}
	if row == nil {
		// Moved, or not a card (Show it again): the whole part, and the tab.
		w.Header().Set("HX-Retarget", "#setup-part")
		w.Header().Set("HX-Reswap", "outerHTML")
		return s.renderHX(w, r, "setup", "setuppartanswer", d)
	}
	return s.renderHX(w, r, "setup", block+"answer", setupCardAnswer{Row: *row, Page: d})
}

// setupCardAnswer is what one card's answer draws: the card and the tab.
type setupCardAnswer struct {
	Row  setupRow
	Page pageData
}

// setupLive is what a Setup view read live: the first run's panel and next
// step, the usage form (it asks who may edit), the Setup part and the
// repository ID's problem (setupIDStop), read at At.
type setupLive struct {
	First     *firstRun
	FirstNext *firstNext
	Usage     *usageView
	Page      setupData
	IDErr     error
	At        time.Time
}

// setupRead reads the Setup tab live: the code host (the repository's ID,
// who may edit, the label, the CI offer…), the board and the stored usage.
func (s *Server) setupRead(r *http.Request, repo string) (v setupLive) {
	v.At = s.Now()
	v.FirstNext = s.firstNextFor(r, repo) // the first run's next step, until it is done
	if s.firstRunOn() {
		// The four steps come first on this tab, done or not.
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		v.First = s.firstRunFor(ctx, r, repo)
		v.First.Page = false // Setup has its own title
		v.First.Quiet = true // and its own next step holds the filled button
		cancel()
	}
	v.Usage = s.usageForm(r, repo, usageBackSetup, usageStateOf(r, nil))
	sd := setupData{Repo: repo, NoApp: s.Setup == nil}
	if s.Setup != nil {
		s.setupOpened(repo) // rows older than a few minutes are checked again, once
		v.IDErr = s.setupIDStop(r.Context(), repo)
		sd.CanEdit = s.canEdit(r.Context(), r, repo)
		if rows, checked, ok := s.Setup.Latest(repo); ok {
			if v.IDErr != nil {
				// The checker looked for a label that may not be the
				// repository's (SetupSettings.For): leave its row out.
				rows = withoutLabelRow(rows)
			}
			// The agent plan's row, once a gap has lasted 30 minutes;
			// this view notes the plan too, so a repository nobody's
			// agents ask about still gets it.
			if s.Router != nil && r.Method != http.MethodPost {
				// Not on a press's answer: it shows one card and must not
				// wait for the task list to be read (#846).
				if st, err := s.Router.Status(r.Context(), repo); err == nil {
					s.planNow(r.Context(), repo, st)
				}
			}
			rows = s.withUsageRow(r.Context(), repo, rows)
			if usageMissing(rows) && s.readUsageMerged(r.Context(), repo) {
				// The usage report's pull request merged: the runs since
				// it decide (#2993).
				rows = s.withUsageRow(r.Context(), repo, rows)
			}
			if row, gap := s.agentPlanRow(repo); gap {
				rows = append(slices.Clone(rows), row)
			}
			rulesRows, rulesView := s.setupRulesRows(r, repo, sd.CanEdit)
			rows = append(slices.Clone(rows), rulesRows...)
			can := setupCan{Edit: sd.CanEdit, Rules: rulesView, Require: sd.CanEdit && s.setupRequireOn(), Admin: s.serverAdmin(r),
				Labels: s.labelAskFor(r.Context(), repo, rows, sd.CanEdit), Billing: s.billing(repo),
				Alerts: s.alertsShown(r, repo), Starter: s.starterOfferFor(r.Context(), repo, rows, sd.CanEdit),
				Install: s.installPage(r.Context(), repo)}
			if row, ok := s.ciOfferRow(r.Context(), repo); ok {
				rows = append(slices.Clone(rows), row)
				if row.Problem == ciProblemPasses {
					// A look at the repository: try again by itself, at
					// most once per head of the default branch.
					s.checkCIOfferSoon(repo, s.ciChecks.lastHead(repo))
				}
			}
			row, fixable, reviewersHeld := s.reviewersHeldRow(r.Context(), repo)
			if reviewersHeld {
				// One card for the reviewers: its fix also answers "A merge
				// rule needs 2 reviewer agents", so that card isn't added.
				rows = append(slices.Clone(rows), row)
				can.RunsAs = fixable && can.Edit && s.Auth != nil
			}
			if s.plannerAgentNeeded(r.Context(), repo) {
				rows = append(slices.Clone(rows), plannerAgentRow)
			} else if r.Method != http.MethodPost && s.plannerSuggested(r.Context(), repo) { // not on a press: it reads the questions (#846)
				rows = append(slices.Clone(rows), plannerSuggestRow)
			}
			if row, ok := setupcheck.ReviewersRow(s.setupReviewers(r.Context(), repo)); ok && !reviewersHeld {
				rows = append(slices.Clone(rows), row)
			}
			// Issue templates that add an agent label (#1753): this view is
			// a repository's first sight when they were never read.
			if more := s.issueTemplateRows(r.Context(), repo, true); len(more) > 0 {
				rows = append(slices.Clone(rows), more...)
			}
			if can.Admin {
				// What the server's file allows beyond public addresses:
				// only whoever runs the server sees it (it names private
				// addresses), and only they change it, in that file.
				if row, ok := setupcheck.OutboundRow(s.outbound); ok {
					rows = append(slices.Clone(rows), row)
				}
				if row, ok := setupcheck.ProxyRow(setupcheck.Facts{ProxyHeader: s.proxySeen()}); ok {
					rows = append(slices.Clone(rows), row)
				}
				if row, ok := s.pendingLinksRow(r.Context()); ok {
					rows = append(slices.Clone(rows), row)
					can.AppInstall = s.installURL(r.Context())
				}
			}
			if row, view, ok := s.statusIssueSetup(r.Context(), repo, sd.CanEdit); ok {
				view.Why = settingsWhy(r.URL.Query(), settingsChanges["status-issue"])
				rows = append(slices.Clone(rows), row)
				can.StatusIssue = view
			}
			if row, link, ok := s.mergeQueueSetup(r.Context(), repo, can.Admin); ok {
				rows = append(slices.Clone(rows), row)
				can.OwnCheck = link
			}
			if row, ok := s.trainRow(r.Context(), repo); ok {
				rows = append(slices.Clone(rows), row)
			}
			if row, ok := s.rerunRow(r.Context(), repo); ok {
				rows = append(slices.Clone(rows), row)
			}
			if row, ok := s.droppedStatusRow(r.Context(), repo); ok {
				rows = append(slices.Clone(rows), row)
			}
			putOff := s.putOff(r.Context(), repo)
			if row, ok := s.agentsTakeTasksRow(r.Context(), repo, putOff); ok {
				rows = append(slices.Clone(rows), row)
			}
			rows = s.withNoTestsWaiting(r.Context(), repo, rows)
			if row, ok := s.saveWorkRow(r.Context(), repo, true); ok {
				rows = append(slices.Clone(rows), row)
			}
			rows = s.withQuietAgents(r.Context(), repo, slices.Clone(rows))
			sd = setupRows(s.webBase(), repo, s.ciDocsURL(), rows, can, putOff)
			sd.bind(s)
			sd.Repo, sd.Checked, sd.Ready, sd.CanEdit = repo, checked, true, can.Edit
			s.usageCards(r, repo, &sd)
			s.saveWorkCard(r.Context(), repo, &sd)
		}
	}
	v.Page = sd
	return v
}

// pendingLinksStore lists the server file's code accounts waiting for
// the code host to confirm them (store.DB).
type pendingLinksStore interface {
	PendingLinks(ctx context.Context, max int) ([]store.PendingLink, bool, error)
}

// maxPendingRead bounds the pending links one Setup view reads.
const maxPendingRead = 20

// pendingLinksRow is the server Setup row for the server file's links
// waiting for this server's code host (#5630), read from the database
// only (no call to the code host); false with none, without the levels
// database, or when it can't be read (the row is only a reminder: the
// links stay pending either way).
func (s *Server) pendingLinksRow(ctx context.Context) (setupcheck.Row, bool) {
	if s.LevelsDB == nil || s.GitHub == nil {
		return setupcheck.Row{}, false
	}
	db := s.LevelsDB()
	if k, ok := db.(keptChains); ok {
		db = k.LevelsStore
	}
	if v := reflect.ValueOf(db); db == nil || v.Kind() == reflect.Pointer && v.IsNil() {
		return setupcheck.Row{}, false
	}
	st, ok := db.(pendingLinksStore)
	if !ok {
		return setupcheck.Row{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	list, more, err := st.PendingLinks(ctx, maxPendingRead)
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("setup: couldn't read the server file's pending links", "err", err)
		}
		return setupcheck.Row{}, false
	}
	host := s.GitHub.Host()
	var ours []setupcheck.PendingLink
	for _, l := range list {
		if l.Host == host {
			ours = append(ours, setupcheck.PendingLink{Account: l.Owner, Org: l.Org})
		}
	}
	return setupcheck.PendingLinksRow(hostName, ours, more && len(ours) == len(list))
}

// withoutLabelRow is rows without the task label's row.
func withoutLabelRow(rows []setupcheck.Row) []setupcheck.Row {
	return slices.DeleteFunc(slices.Clone(rows), func(row setupcheck.Row) bool {
		return row.Key == setupcheck.KeyTaskLabel
	})
}

// clone is d with its own lists and links, so a view can change them
// without changing the last answer kept for the next view.
func (d setupData) clone() setupData {
	for _, list := range []*[]setupRow{&d.Todo, &d.Done, &d.Optional} {
		*list = slices.Clone(*list)
		for i := range *list {
			(*list)[i].Links = slices.Clone((*list)[i].Links)
		}
	}
	d.OrgLimits = slices.Clone(d.OrgLimits)
	return d
}

// setupRequireOn says whether this server can change GitHub's rulesets for a
// person: it needs sign-in with GitHub, to ask who is pressing, and the
// GitHub App, as the merge page's require does.
func (s *Server) setupRequireOn() bool { return s.Auth != nil && s.checksOn() }

// hiddenPutOff says whether row r leaves the Setup list because it is put
// off: only "Require Mergepace's check" with the plan problem,
// the one card that offers "Not now". Any other problem on that row (the
// check is required but any app can post it, say) shows again, put off or
// not.
func hiddenPutOff(r setupcheck.Row, putOff []string) bool {
	return r.State == setupcheck.Problem && r.Key == putOffRequired &&
		r.Problem == string(setupcheck.RequirePlan) && slices.Contains(putOff, r.Key)
}

// planBlocked says whether row r is "Require Mergepace's check" with the
// plan problem: not counted as a step to do, put off or not.
func planBlocked(r setupcheck.Row) bool {
	return r.State == setupcheck.Problem && r.Key == putOffRequired && r.Problem == string(setupcheck.RequirePlan)
}

// planProblem says whether repo's latest check shows "Require
// Mergepace's check" blocked by the plan, the only time "Not now" is offered.
func (s *Server) planProblem(repo string) bool {
	rows, _, _ := s.Setup.Latest(repo)
	for _, r := range rows {
		if r.Key == putOffRequired && r.State == setupcheck.Problem && r.Problem == string(setupcheck.RequirePlan) {
			return true
		}
	}
	return false
}

// putOff are repo's Setup rows put off ("Not now"), from the settings of
// the repository with its current ID (settingsChecked): a replaced
// repository has none put off, and while the ID can't be checked none are
// either, so every step shows.
func (s *Server) putOff(ctx context.Context, repo string) []string {
	if s.Settings == nil {
		return nil
	}
	st, _, err := s.settingsChecked(context.WithoutCancel(ctx), repo)
	if settingsStop(err) {
		return nil
	}
	return st.PutOff
}

// setupStep is one of Setup's 9 steps (#3356): its state (done, or to do:
// a fact that isn't known yet is never done), one action, and for an
// optional step the word "Optional". A step that is one of Setup's checks
// carries that check's own card (Row), so its buttons work as before. A
// repository known to run no tests has one more, "Run your tests" (#609).
type setupStep struct {
	uiMsg
	// ID is the step's id in setupcheck's order and need rules (#1794).
	ID             string
	N              int
	Title, Detail  string
	Done, Optional bool
	// Note: the step can't be done here (the host's plan doesn't allow it):
	// it says so, is neither done nor to do, and never holds Set up open.
	Note bool
	// Warn is what doing the step now would do, shown under its card.
	Warn string
	// Unread: whether it is done isn't known yet, so it isn't one to do.
	Unread bool
	// Row is the check's card; nil for a step with no check of its own.
	Row *setupRow
	// Links is the action of a step with no card, or with a card without
	// buttons: where the step is done. The first is the filled button when
	// the step is the next one to do.
	Links []setupLink
}

// setupStepKeys are the checks that are a step; every other check stays
// under "Other checks" (a server that can save work has one more, "Saved
// work"). The repository's files are neither: they are on
// Knowledge, and here they only say whether it runs tests (noTestRun).
var setupStepKeys = map[string]bool{
	setupcheck.KeyInstalled: true, setupcheck.KeyTaskLabel: true, setupcheck.KeyRequired: true,
	setupcheck.KeyAgent: true, setupcheck.KeyUsageReport: true, setupcheck.KeyReviewers: true,
	keyAgentsTakeTasks: true, setupcheck.KeyRepoFiles: true, keySaveWork: true,
}

// setFlow works out the 9 steps from the rows it has (the checks Setup
// already makes: no new reads), moves the rows that are a step out of the
// lists, and gives the filled button to the next required step that isn't
// done (when fill; the first run's own step holds it otherwise).
func (d *setupData) setFlow(fr *firstRun, fill bool) {
	repo := d.Repo
	noTests := d.noTestRun()
	isStep := func(key string) bool { return setupStepKeys[key] || noTests && key == setupcheck.KeyTests }
	byKey := map[string]*setupRow{}
	for _, list := range [][]setupRow{d.Todo, d.Done, d.Optional} {
		for i := range list {
			if isStep(list[i].Key) {
				r := list[i]
				byKey[r.Key] = &r
			}
		}
	}
	// A missing or unread row is never done.
	done := func(key string) bool {
		r := byKey[key]
		return r != nil && r.State == setupcheck.Done
	}
	unread := func(key string) bool {
		r := byKey[key]
		return r == nil || r.State == setupcheck.Unknown
	}
	planNote := byKey[setupcheck.KeyRequired] != nil && byKey[setupcheck.KeyRequired].Plan
	home := func(path, text string) []setupLink { return []setupLink{{Text: text, Href: "/r/" + repo + path}} }
	steps := []setupStep{
		{ID: setupcheck.StepConnect, Title: "Connect a repository", Row: byKey[setupcheck.KeyInstalled], Done: done(setupcheck.KeyInstalled), Unread: unread(setupcheck.KeyInstalled),
			Detail: "Install Mergepace on the repository so it can read pull requests and tests."},
		{ID: setupcheck.StepTasks, Title: "Turn tasks on", Row: byKey[setupcheck.KeyTaskLabel], Unread: unread(setupcheck.KeyTaskLabel),
			// A label that is gone is to do again, whatever was done before.
			Done:   done(setupcheck.KeyTaskLabel) || (fr != nil && fr.TasksOn && !(byKey[setupcheck.KeyTaskLabel] != nil && labelMissing(byKey[setupcheck.KeyTaskLabel].Row))),
			Detail: "Pick the label that makes an issue a task for agents."},
		{ID: setupcheck.StepMerge, Title: "Who may merge", Row: byKey[setupcheck.KeyRequired], Done: !planNote && (done(setupcheck.KeyRequired) || d.MergeSaved), Note: planNote, Unread: unread(setupcheck.KeyRequired),
			Detail: "Choose who has to say yes before a pull request merges.", Links: home("/merging?open=who", "Change who may merge")},
		{ID: setupcheck.StepWho, Title: "Who works here", Done: (fr != nil && fr.AgentDone) || d.Team || d.Worked, Unread: fr == nil,
			Detail: "Pick builders only, builders with reviewers, or the full team. Mergepace suggests one.", Links: home("/agents?open=z_team", "Pick who works here")},
		{ID: setupcheck.StepAgent, Title: "Connect your agents", Row: byKey[setupcheck.KeyAgent], Done: done(setupcheck.KeyAgent), Unread: unread(setupcheck.KeyAgent),
			Detail: "Copy one line and run it where your agents work.", Links: home("/agents?open=addagent", "Add an agent")},
		{ID: setupcheck.StepFirstTask, Title: "Write a first task", Done: (fr != nil && fr.Took) || d.Worked, Unread: fr == nil,
			Detail: "Label an issue so an agent can take it.", Links: []setupLink{{Text: "Write a first task ↗", Href: "/start/task?repo=" + url.QueryEscape(repo)}}},
		{ID: setupcheck.StepUsage, Title: "Usage reports", Row: byKey[setupcheck.KeyUsageReport], Done: done(setupcheck.KeyUsageReport), Optional: true, Unread: unread(setupcheck.KeyUsageReport),
			Detail: "See how much your agents use."},
		{ID: setupcheck.StepReviewers, Title: "A second reviewer account", Row: byKey[setupcheck.KeyReviewers], Optional: true,
			Done: byKey[setupcheck.KeyReviewers] == nil || done(setupcheck.KeyReviewers), Unread: unread(setupcheck.KeyReviewers),
			Detail: "Needed only when a merge rule asks for two reviewers.", Links: home("/agents?open=addagent", "Pick another account")},
		{ID: setupcheck.StepMode, Title: "What Mergepace does", Row: byKey[keyAgentsTakeTasks], Done: done(keyAgentsTakeTasks), Unread: unread(keyAgentsTakeTasks),
			Detail: "Mergepace starts on Watch only. Let agents take tasks when you're ready.", Links: home("/merging?open=who", "Change what Mergepace does")},
	}
	if d.NoModes {
		steps = steps[:len(steps)-1]
	}
	// Only a server that can save work has the step (saveWorkRow).
	if row := byKey[keySaveWork]; row != nil {
		at := slices.IndexFunc(steps, func(st setupStep) bool { return st.Title == "Usage reports" }) + 1
		steps = slices.Insert(steps, at, setupStep{ID: setupcheck.StepSaved, Title: "Saved work", Row: row, Done: done(keySaveWork), Optional: true, Unread: unread(keySaveWork)})
	}
	// Nothing merges in a repository that runs no tests, so running them is a
	// step there, after who may merge, until they do (#609).
	if noTests {
		card := *byKey[setupcheck.KeyTests]
		title := card.Title
		card.Title = "" // the step's title is the heading
		steps = slices.Insert(steps, 3, setupStep{ID: setupcheck.StepTests, Title: title, Row: &card})
	}
	facts := setupcheck.StepFacts{NoTests: noTests, Landing: d.Landing, Merged: d.Merged,
		TasksOn: done(setupcheck.KeyTaskLabel) || fr != nil && fr.TasksOn}
	order := setupcheck.Order(stepIDs(steps))
	for i := range steps {
		steps[i].Optional = steps[i].Optional || facts.Optional(steps[i].ID)
	}
	// Needed steps in order, then the optional ones under them.
	slices.SortStableFunc(steps, func(a, b setupStep) int {
		if a.Optional != b.Optional {
			return map[bool]int{false: -1, true: 1}[a.Optional]
		}
		return slices.Index(order, a.ID) - slices.Index(order, b.ID)
	})
	for i := range steps {
		st := &steps[i]
		st.N = i + 1
		if st.ID == setupcheck.StepMerge && !st.Done {
			st.Warn = facts.RequireWarning()
		}
		if st.Note {
			st.Links = nil
		}
		// The card's own buttons are the action; the page where the step is
		// done only when the card has none (or there is no card).
		if st.Row != nil && len(st.Row.Links) > 0 || st.Done {
			st.Links = nil
		}
	}
	// Every button is outlined, the page's one filled button aside.
	outline := func() {
		for _, list := range [][]setupRow{d.Todo, d.Done, d.Optional} {
			for j := range list {
				for k := range list[j].Links {
					list[j].Links[k].Primary = false
				}
			}
		}
		for j := range steps {
			if r := steps[j].Row; r != nil {
				for k := range r.Links {
					r.Links[k].Primary = false
				}
			}
		}
	}
	if fill {
		for i := range steps {
			st := &steps[i]
			if st.Done || st.Optional || st.Note {
				continue
			}
			// A step still being checked keeps the filled button for itself:
			// no later button is filled meanwhile, so none jumps (#1794).
			if st.Unread && st.Row != nil {
				outline()
				break
			}
			if st.ID == setupcheck.StepMerge && !facts.RequireOffered() {
				continue
			}
			var first *setupLink
			switch {
			case st.Row != nil && len(st.Row.Links) > 0:
				first = &st.Row.Links[0]
			case len(st.Links) > 0:
				first = &st.Links[0]
			}
			if first != nil && first.Confirm == "" {
				outline() // this is the page's one
				first.Primary = true
			}
			break
		}
	}
	// An optional step never holds the filled button.
	for _, st := range steps {
		if r := st.Row; st.Optional && r != nil {
			for k := range r.Links {
				r.Links[k].Primary = false
			}
		}
	}
	d.Flow = steps
	keep := func(list []setupRow) (out []setupRow) {
		for _, r := range list {
			if !isStep(r.Key) {
				out = append(out, r)
			}
		}
		return out
	}
	d.Todo, d.Done, d.Optional = keep(d.Todo), keep(d.Done), keep(d.Optional)
	d.Count = setupCountOf(d.Flow, d.Todo)
	d.Progress = d.StepsLine()
}

// stepIDs are the ids of steps, in their order.
func stepIDs(steps []setupStep) []string {
	ids := make([]string, len(steps))
	for i, st := range steps {
		ids[i] = st.ID
	}
	return ids
}

// setupPath fills in what the order and need of the steps depend on besides
// the rows (no read of the code host): landing without tasks, and a merge
// already done through Mergepace.
func (s *Server) setupPath(ctx context.Context, repo string, d *setupData) {
	d.Landing = s.landingNow(ctx, repo) != ""
	f := firstFacts{repo: repo}
	if s.Events != nil {
		f.readEvents(s.Events.Recent(repo, events.KeepPerRepo))
	}
	d.Merged = !f.merged.IsZero()
}

// noTestRun says whether the rows show for certain that the repository runs
// no tests (setupcheck.NoTestRun).
func (d *setupData) noTestRun() bool {
	var rows []setupcheck.Row
	for _, list := range [][]setupRow{d.Todo, d.Done, d.Optional} {
		for _, r := range list {
			rows = append(rows, r.Row)
		}
	}
	return setupcheck.NoTestRun(rows)
}

// StepNeed and StepNeedDone are the count's two numbers for the progress bar.
func (d *setupData) StepNeed() int { return d.Count.Need }

// StepNeedDone: see StepNeed.
func (d *setupData) StepNeedDone() int { return d.Count.NeedDone }

// StepsLine is the count in one line.
func (d *setupData) StepsLine() string { return d.Count.Line() }

// ListLabel names the list of steps left for a screen reader.
func (d *setupData) ListLabel() string { return "Steps left: " + d.Count.Line() }

// setupCountOf is the one count of Setup: the steps by what they are, and
// the other checks (todo) with a problem. A check only whoever runs the
// server sees isn't the repository's, so it isn't counted.
func setupCountOf(steps []setupStep, todo []setupRow) yoursettings.SetupLeft {
	var c yoursettings.SetupLeft
	for _, st := range steps {
		switch {
		case st.Note:
			c.Blocked++
		case st.Optional:
			if !st.Done && !st.Unread {
				c.Optional++
			}
		default:
			c.Need++
			if st.Done {
				c.NeedDone++
			} else if st.Unread {
				c.Reading++
			}
		}
	}
	for _, r := range todo {
		if r.State == setupcheck.Problem && r.Key != setupcheck.KeyProxy && r.Key != setupcheck.KeyPendingLinks {
			c.Checks++
		}
	}
	return c
}

// setupListOf names the list a row of this state is in ("todo", "done" or
// "optional"), as the row's hx-vals send it back.
func setupListOf(st setupcheck.State) string {
	switch st {
	case setupcheck.Done:
		return "done"
	case setupcheck.Optional:
		return "optional"
	}
	return "todo"
}

// mergeSaved says whether repo saved who may merge on Rules (its own merge
// rules are set). Anything that can't be read counts as not saved, so the
// step stays to do (fail closed). Pages read it as modeShown does: never
// waiting on the code host.
func (s *Server) mergeSaved(ctx context.Context, repo string) bool {
	if s.Settings == nil || !s.settingsReady() {
		return false
	}
	st, _, err := s.settingsChecked(keptIDsOnly(ctx), repo)
	return err == nil && st.Merge != nil
}

// setupActivity says from what Mergepace holds (no read of the code host)
// whether a task was handed out in repo or an agent's pull request merged
// (worked), and whether agents are being started or asking for work (team).
// Neither is known from a failed read: then false, the step stays to do.
func (s *Server) setupActivity(ctx context.Context, repo string) (worked, team bool) {
	f := firstFacts{repo: repo}
	if s.Events != nil {
		f.readEvents(s.Events.Recent(repo, events.KeepPerRepo))
		if e, ok := s.Events.LastAsked(repo); ok && f.agent == "" {
			f.agent = e.Agent
		}
	}
	s.savedFirstFacts(ctx, &f)
	worked = f.took != "" || f.tookSaved || !f.merged.IsZero()
	return worked, worked || f.added || f.agent != ""
}

// withNoTestsWaiting gives the tests row the next action when the
// repository has pull requests waiting with no tests run (#3920): the
// pull requests are counted only when that row says no tests ran, from the
// same list the Overview shows, so the screen and the row agree.
func (s *Server) withNoTestsWaiting(ctx context.Context, repo string, rows []setupcheck.Row) []setupcheck.Row {
	at := -1
	for i, r := range rows {
		if r.Key == setupcheck.KeyTests && r.State == setupcheck.Problem && r.Problem == "no_tests" {
			at = i
		}
	}
	if at < 0 {
		return rows
	}
	o, err := s.overviewFor(ctx, repo)
	if err != nil {
		return rows
	}
	n := 0
	for _, p := range o.Pulls {
		if p.Phase == stats.PhaseNoTests {
			n++
		}
	}
	rows = slices.Clone(rows)
	rows[at] = setupcheck.WithNoTestsWaiting(rows[at], n, noTestsOffered(ctx, s, panelSpot{repo: repo}))
	return rows
}

// setupRowAction is a card's own target for the answer of a button on it:
// the card itself, whichever list it sits in.
const setupRowTarget = "closest [data-row]"

// setupUIRow makes the shared row of a done or optional check (list is
// "done" or "optional"): its title and line, its buttons on the right, the
// text to copy, the usage card and the picks a button asks first under the
// line, and what went wrong with its last press as a note.
func (r setupRow) UI(list string) uiRow {
	line := r.Detail
	if list == "optional" {
		if len(r.Links) > 0 && r.NoteDetail != "" {
			line += " " + r.NoteDetail
		}
	} else {
		for _, l := range r.Looser {
			line += " " + l
		}
	}
	u := uiRow{Title: r.Title, Line: line, ID: "setup-" + r.Key, Data: []uiField{{Name: "row", Value: ""}}}
	if r.Anchor != "" {
		u.ID = r.Anchor
	}
	if u.Title == "" {
		u.Title, u.Line = line, ""
	}
	var acts []*uiAction
	withFields := false
	for _, l := range r.Links {
		switch {
		case l.Action != "" && len(l.Fields) > 0:
			withFields = true
		case l.Action != "":
			f := []uiField{{Name: "in", Value: list}}
			if l.Confirm != "" {
				f = append(f, uiField{Name: "confirm", Value: l.Confirm})
			}
			acts = append(acts, &uiAction{Label: l.Text, Post: l.Action, Fields: f, Target: setupRowTarget, Plain: l.Reload, Primary: l.Primary && list == "optional"})
		default:
			acts = append(acts, &uiAction{Label: l.Text, Href: l.Href, Primary: l.Primary})
		}
	}
	if list == "done" {
		if r.Link != "" {
			acts = append(acts, &uiAction{Label: r.Link, Href: r.Href})
		}
		if r.Undo {
			acts = append(acts, &uiAction{Label: "Undo", Post: "/r/" + r.Repo + "/setup/unrequire", Fields: []uiField{{Name: "in", Value: list}}, Target: setupRowTarget})
		}
	}
	if n := len(acts); n > 0 {
		u.Action, u.Also = acts[n-1], acts[:n-1]
	}
	if r.Error != "" {
		u.Note = uiMsg{}.Bad(r.Error)
	}
	if r.Copy != "" || r.Usage != nil || withFields {
		var b bytes.Buffer
		if t := r.srv.pageTemplates("setup"); r.srv != nil && t != nil {
			if err := t.ExecuteTemplate(&b, "setuprowextra", struct {
				setupRow
				List string
			}{r, list}); err != nil {
				r.srv.Log.Error("setup row", "key", r.Key, "err", err)
			}
		}
		u.Extra = template.HTML(b.String())
	}
	return u
}

// ReadingNotice says Setup is still reading the repository.
func (d *setupData) ReadingNotice() *uiNotice {
	if d.Strict {
		return uiMsg{}.Notice("Still reading this repository. Buttons and the latest steps fill in by themselves in a moment.")
	}
	return uiMsg{}.Notice("Still reading this repository. This is what Mergepace saw " + whenText(d.From) + "; it fills in by itself in a moment.")
}

// FailedNotice says the reading didn't finish, and what shows instead.
func (d *setupData) FailedNotice() *uiNotice {
	if d.Strict {
		return uiMsg{}.Warn("Couldn't finish reading this repository. Buttons stay hidden until it can. Reload the page to try again.")
	}
	return uiMsg{}.Warn("Couldn't finish reading this repository. This is what Mergepace saw " + whenText(d.From) + ". Reload the page to try again.")
}

// NoAppCard says Setup can't check anything without the GitHub App.
func (d *setupData) NoAppCard() *uiStatus {
	return &uiStatus{Tone: toneWarn, Title: "Setup needs the Mergepace GitHub App",
		Text: "This server reads GitHub with a token, so it can't check the setup. Ask whoever runs it to set up the GitHub App (the docs say how), then reload this page."}
}

// NotReadyCard is Setup before its first check has finished, or the
// problem that stopped it.
func (d *setupData) NotReadyCard() *uiStatus {
	if d.Away != "" {
		return &uiStatus{Title: "Setup can't check " + d.Away + " yet",
			Text: "Nothing is wrong: tasks, reviews and merging work here without it. What to set on " + d.Away + " by hand is on the Merging page, under Enforced on " + d.Away + "."}
	}
	if d.Error != "" {
		return &uiStatus{Tone: toneBad, Title: "Setup", Text: d.Error}
	}
	return &uiStatus{Title: "Setup", Text: "Mergepace is checking this repository now. Reload in a minute."}
}

// DoneCard is the card that says every step is done, with its one next
// action: Today.
func (d *setupData) DoneCard() *uiStatus {
	return &uiStatus{Tone: toneOK, Title: "✓ Setup is done",
		Text:   "Every needed step is done (" + d.StepsLine() + "). If something breaks later, it shows on Needs you and here.",
		Action: &uiAction{Label: "Open Today", Href: d.TodayHref(), Primary: true}}
}

// OrgLimitRows are the organization lines as rows.
func (d *setupData) OrgLimitRows() []uiRow {
	lines := d.OrgLimits
	rows := make([]uiRow, len(lines))
	for i, l := range lines {
		rows[i] = uiRow{Title: l}
	}
	return rows
}

// UIOne is the row as a list of one, for a step's card.
func (r *setupRow) UIOne(list string) []uiRow { return []uiRow{r.UI(list)} }

// DoneRows and OptionalRows are the two lists as shared rows.
func (d *setupData) DoneRows() []uiRow { return setupUIRows(d.doneList(), "done") }

// doneList is every check that is done: a done step's leaves the steps for
// this list.
func (d *setupData) doneList() []setupRow {
	var out []setupRow
	for _, st := range d.Flow {
		if st.Done && st.Row != nil && st.Row.State == setupcheck.Done {
			out = append(out, *st.Row)
		}
	}
	return append(out, d.Done...)
}

// DoneCount is how many they are, with the done steps that have no check.
func (d *setupData) DoneCount() int {
	n := len(d.doneList())
	for _, st := range d.Flow {
		if st.Done && !st.Optional && (st.Row == nil || st.Row.State != setupcheck.Done) {
			n++
		}
	}
	return n
}

// DoneTitles are the done steps that have no check of their own.
func (d *setupData) DoneTitles() []uiRow {
	var out []uiRow
	for _, st := range d.Flow {
		if st.Done && !st.Optional && (st.Row == nil || st.Row.State != setupcheck.Done) {
			out = append(out, uiRow{Title: st.Title})
		}
	}
	return out
}

// StepsToDo are the steps that aren't done.
func (d *setupData) StepsToDo() []setupStep {
	return slices.DeleteFunc(slices.Clone(d.Flow), func(st setupStep) bool { return st.Done })
}

// OptionalRows: see DoneRows.
func (d *setupData) OptionalRows() []uiRow { return setupUIRows(d.Optional, "optional") }

func setupUIRows(rows []setupRow, list string) []uiRow {
	out := make([]uiRow, len(rows))
	for i, r := range rows {
		out[i] = r.UI(list)
	}
	return out
}

// NoteNotice is the card's note: its title and what to know.
func (r setupRow) NoteNotice() *uiNotice {
	return uiMsg{}.Warn(r.NoteTitle + ". " + r.NoteDetail)
}

// PutOffEmpty says a step was put off, with "Show it again" for whoever may.
func (d *setupData) PutOffEmpty() *uiEmpty {
	e := &uiEmpty{Text: "Put off: require Mergepace's check."}
	if d.CanEdit {
		e.Action = &uiAction{Label: "Show it again", Post: "/r/" + d.Repo + "/setup/show-again", Target: "#setup-part"}
	}
	return e
}

// OptionalPill and StatePill are a step's labels.
func (st setupStep) OptionalPill() *uiPill { return &uiPill{Text: "Optional"} }

// StatePill says where the step stands.
func (st setupStep) StatePill() *uiPill {
	switch {
	case st.Note:
		return &uiPill{Text: "Blocked by your plan"}
	case st.Done:
		return &uiPill{Text: "✓ Done", Tone: toneOK}
	case st.Unread:
		return &uiPill{Text: "Checking…"}
	}
	return &uiPill{Text: "To do", Tone: toneWarn}
}

// Actions are the step's links as buttons, the first filled when it is
// the next one to do.
func (st setupStep) Actions() []*uiAction {
	var out []*uiAction
	for _, l := range st.Links {
		out = append(out, &uiAction{Label: l.Text, Href: l.Href, Primary: l.Primary})
	}
	return out
}

// ConflictsNotice is the line about conflict fixes, with where to turn
// them off.
func (d *setupData) ConflictsNotice() *uiNotice {
	return &uiNotice{Text: d.ConflictsLine, Action: &uiAction{Label: "Turn it off on the Merging page", Href: d.ConflictsHref}}
}

// bind gives every row its server, which draws the row's own content.
func (d *setupData) bind(s *Server) {
	for _, list := range []*[]setupRow{&d.Todo, &d.Done, &d.Optional} {
		for i := range *list {
			(*list)[i].srv = s
		}
	}
	for i := range d.Flow {
		if r := d.Flow[i].Row; r != nil {
			r.srv = s
		}
	}
}

// deployWorkflowDir is where a deploy workflow's file is (deploy.workflow
// is its name only).
const deployWorkflowDir = ".github/workflows/"

// SetupDeployWorkflow is the checker's deploy workflow answer
// (setupcheck.Runner.DeployWorkflow): deploy.workflow as the deploy fact
// saved it, and whether the repository's file list has that file. It reads
// the database and the file list Mergepace keeps, never the code host, so a
// check makes no new call; the fact is saved when the default branch moves
// or .mergepace.yml changes (checkDeploy), so the answer follows those
// events. A file list that isn't kept, or was cut short without the file in
// it, is not known (NotRead): Setup says so, never "fine".
func (s *Server) SetupDeployWorkflow() func(ctx context.Context, repo string) (string, setupcheck.Check) {
	return func(ctx context.Context, repo string) (string, setupcheck.Check) {
		if s.Deploys == nil {
			return "", setupcheck.NotRead
		}
		f, found, err := s.Deploys.DeployFact(ctx, repo)
		if err != nil || !found || f.Workflow == "" {
			return "", setupcheck.NotRead
		}
		t, ok := s.trees().Cached(repo)
		if !ok {
			return f.Workflow, setupcheck.NotRead
		}
		return f.Workflow, workflowInTree(t, f.Workflow)
	}
}

// workflowInTree says whether t has the workflow file named file: Yes or
// No when the list says so, NotRead when it was cut short without it.
func workflowInTree(t *codehost.Tree, file string) setupcheck.Check {
	want := deployWorkflowDir + file
	if _, found := slices.BinarySearch(t.Files, want); found {
		return setupcheck.Yes
	}
	if !t.Complete || t.AllFiles > len(t.Files) {
		return setupcheck.NotRead
	}
	return setupcheck.No
}

// SetupMergeQueueCI answers, from what is saved, whether a repository's
// CI runs on its merge queue's event (#4790): the answer the Setup check
// saved for the newest head it checked, NotRead when there is none or the
// file list Mergepace keeps shows a newer head not checked yet. It never
// reads the code host, so a page view makes no call. A SetupSource
// without it leaves the fact NotRead.
type SetupMergeQueueCI interface {
	MergeQueueCI(ctx context.Context, repo, event string) setupcheck.Check
}

// SetupOwnCheck answers whether Mergepace's own install on the code host
// receives an event, so its check can run on it (#4791): on GitHub, the
// events the App is subscribed to. The answer is read once for the whole
// server and saved. A SetupSource without it leaves the fact NotRead.
type SetupOwnCheck interface {
	// OwnCheckEvent answers from what is saved only, never reading the
	// code host: Yes or No for event, NotRead while nothing is saved (not
	// read yet, or the last read was refused or failed).
	OwnCheckEvent(ctx context.Context, event string) setupcheck.Check
	// OwnCheckLink is the page where the install's events are changed, in
	// the code host's words, from what is saved; ok is false when there is
	// none.
	OwnCheckLink(ctx context.Context) (link codehost.Link, ok bool)
	// OwnCheckNeeded says a repository sets merge.queue: the answer is read
	// once when nothing is saved yet. It never waits for the read.
	OwnCheckNeeded()
	// OwnCheckChanged says the code host told Mergepace the install changed
	// (new permissions accepted): the answer is read again. It never waits
	// for the read.
	OwnCheckChanged()
}
