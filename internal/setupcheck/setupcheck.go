// Package setupcheck turns plain facts about a repository into the rows of
// the Setup checklist (docs/design/ui/mockups/Setup.dc.html): what is done,
// what needs fixing and how, and what couldn't be checked. It only decides:
// another part gathers the facts from the code host and stores the result,
// and the Setup screen shows it.
package setupcheck

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/repofiles"
)

// State is how a row stands.
type State string

const (
	Done     State = "done"     // nothing to do
	Problem  State = "problem"  // something to fix: a card under "Waiting for you"
	Optional State = "optional" // worth doing, but nothing waits for it
	Unknown  State = "unknown"  // the fact couldn't be read: never shown as done
)

// Row keys, stable across versions and languages, in the order Rows gives
// them.
const (
	KeyInstalled = "installed"
	KeyPostCheck = "post_check"
	KeyTests     = "tests"
	KeyAlerts    = "alerts"
	KeyTaskLabel = "task_label"
	KeyEvents    = "events"
	KeyAgent     = "agent"
	// KeyUsageReport is the row "Agents report their usage" (usage design,
	// build step U16).
	KeyUsageReport = "usage_report"
	KeyRestart     = "restart"
	KeyRequired    = "required"
	// KeyProxy is the server row "Requests come through a proxy, but
	// Mergepace can't tell callers apart" (ProxyRow).
	KeyProxy = "proxy"
	// KeyAdminBypass is the optional row "If Mergepace is down, nobody can
	// merge here" (trust design, section 5).
	KeyAdminBypass = "admin_bypass"
	// KeyDeployWorkflow is the row "deploy.workflow names a file this
	// repository doesn't have" (DeployWorkflowRow). It shows only when
	// .mergepace.yml names a deploy workflow and it isn't there (or can't
	// be checked).
	KeyDeployWorkflow = "deploy_workflow"
)

// Row is one line of the Setup checklist.
type Row struct {
	Key   string `json:"key"`
	State State  `json:"state"`
	// Problem names the case when State is Problem, as the mockup names it
	// (no_tests, github_cant_reach, …). For the required check row it is
	// the requireState (plan, permission, checks_refused, other_app,
	// unpinned, ready).
	Problem string `json:"problem,omitempty"`
	Title   string `json:"title"`
	Detail  string `json:"detail"`
	// NoteTitle and NoteDetail are the box inside the required check's
	// card, for its requireState (NoteTitle is empty for "ready").
	NoteTitle  string `json:"note_title,omitempty"`
	NoteDetail string `json:"note_detail,omitempty"`
	// Hint says what to do when the fact couldn't be read.
	Hint string `json:"hint,omitempty"`
	// StatusName and StatusAccount are on the dropped status row only
	// (DroppedStatusRow): the status and the account to offer as a
	// trusted pair.
	StatusName    string `json:"status_name,omitempty"`
	StatusAccount string `json:"status_account,omitempty"`
	// Question and QuestionExists are on the task label row only: the
	// question label that was checked and whether the repository has it
	// (NotRead when it couldn't be read; Question is "" when it wasn't
	// checked). The Setup page shows nothing for them; the Rules page's
	// Labels row reads them.
	Question       string `json:"question,omitempty"`
	QuestionExists Check  `json:"question_exists,omitempty"`
	// Label is on the task label row only: the task label that was
	// checked, so a reader can tell an answer about a label that has
	// since been renamed. The Setup page shows nothing for it.
	Label string `json:"label,omitempty"`
	// Count is on the security alerts row only, when alerts are on: how
	// many are open. The Overview's "This week" reads it from the stored
	// row, so it makes no call to the code host per visit.
	Count int `json:"count,omitempty"`
	// Conflicts, ConflictsRead and ConflictsMore are on the installed row
	// only, when the count was read (ConflictsOf): how many open pull
	// requests can't merge because of conflicts, and whether there may be
	// more than that. Not a Setup row: the Setup page shows nothing for
	// them; All repositories reads them from the stored row, so it makes
	// no call to the code host per visit.
	Conflicts     int  `json:"conflicts,omitempty"`
	ConflictsRead bool `json:"conflicts_read,omitempty"`
	ConflictsMore bool `json:"conflicts_more,omitempty"`
	// File and Branch are on the issue template rows only
	// (TemplateRows): the first template the row names and the branch it
	// was read on, for the link that edits it.
	File   string `json:"file,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Files is on the repository files row only (RepoFilesRow): what each
	// kind of file was found to be. The page words it with the level each
	// kind has then.
	Files *RepoFilesFound `json:"files,omitempty"`
	// Refs is on the References row only (ReferencesRow): the references
	// that couldn't be read, each with its reason.
	Refs *UnreadableRefs `json:"refs,omitempty"`
	// NoTestsWaiting is on the tests row only, set by WithNoTestsWaiting
	// when pull requests wait with no tests run: never saved.
	NoTestsWaiting int `json:"-"`
}

// WithNoTestsWaiting is the tests row with the next action for n pull
// requests waiting because no tests ran on them: the same reason their wait
// shows (NoTestsReason, offered). Any other row, or n of 0, is returned as it is.
func WithNoTestsWaiting(r Row, n int, offered bool) Row {
	if r.Key != KeyTests || r.State != Problem || r.Problem != "no_tests" || n <= 0 {
		return r
	}
	if offered {
		r.NoTestsWaiting = n // its link leads to that list
	}
	r.Detail = strings.TrimSpace(r.Detail + " " + NoTestsReason(offered))
	return r
}

// The task label row's Problem names, one per case.
const (
	// ProblemNoTaskLabel: the task label is missing in the repository.
	ProblemNoTaskLabel = "no_task_label"
	// ProblemNoLabelledIssues: the task label is there, on no open issue.
	ProblemNoLabelledIssues = "no_labelled_issues"
	// ProblemTaskLabelNotKnown: no open issue has the task label, and
	// whether the label exists couldn't be read.
	ProblemTaskLabelNotKnown = "task_label_not_known"
)

// Check is a yes-or-no fact that may not have been read. The zero value is
// NotRead, so a fact nobody filled in is never taken as done.
type Check uint8

const (
	NotRead Check = iota
	Yes
	No
)

// Num is a count that may not have been read.
type Num struct {
	N    int
	Read bool
}

// Count is a count that was read.
func Count(n int) Num { return Num{N: n, Read: true} }

// Database is how Mergepace keeps its state.
type Database uint8

const (
	DatabaseNotRead Database = iota
	DatabaseOK               // saved to a database that answers
	DatabaseNone             // no database: memory only
	DatabaseDown             // a database is set but can't be reached
)

// Require is where making the code host require Mergepace's check stands
// (the mockup's requireState, plus Required once it's done).
type Require string

const (
	RequireNotRead       Require = ""
	RequirePlan          Require = "plan"           // the host's plan doesn't allow it here
	RequirePermission    Require = "permission"     // Mergepace may not manage rules yet
	RequireChecksRefused Require = "checks_refused" // Mergepace may not post checks
	RequireOtherApp      Require = "other_app"      // another rule requires a check with the same name
	RequireUnpinned      Require = "unpinned"       // required, but any app could post it
	RequireReady         Require = "ready"          // one press away
	Required             Require = "required"       // done
)

// Pull is one recent pull request: the names of the checks that reported
// on it (test runs, statuses, Mergepace's own check).
type Pull struct {
	Checks []string
}

// Facts are what Mergepace knows about one repository. They are plain
// values, so any code host's adapter can fill them. Leave a fact at its
// zero value when it couldn't be read.
type Facts struct {
	// ProxyHeader is the proxy header requests arrived with while the
	// client address header setting was empty (empty when none): the name
	// only. Only ProxyRow reads it.
	ProxyHeader string

	Host   string // the code host's name, e.g. "GitHub" ("" reads "the code host")
	Branch string // the default branch ("" reads "main")
	Now    time.Time

	Installed    Check  // Mergepace can read this repository
	CanPostCheck Check  // the host accepts Mergepace's check
	CheckName    string // the name of Mergepace's own check, left out of "tests"

	// Pulls are the most recent pull requests (up to 10), read when
	// PullsRead.
	Pulls     []Pull
	PullsRead bool

	Alerts      Check  // security alerts are on
	OpenAlerts  int    // how many are open, when Alerts is Yes
	AlertSource string // what sends them, e.g. "Dependabot" ("" reads "Security")

	TaskLabel   string // the label that marks tasks for agents
	LabelExists Check  // the label exists in the repository
	Labelled    Num    // open issues with the label

	// QuestionLabel is the label builders add when they ask a question
	// ("": not checked), and QuestionExists whether the repository has
	// it. When it is the task label, QuestionExists is LabelExists.
	QuestionLabel  string
	QuestionExists Check

	// LastEvent is when the last update from the code host arrived (zero:
	// none yet). FailedToday counts updates that failed to arrive today;
	// when it wasn't read, the row is unknown.
	LastEvent   time.Time
	FailedToday Num
	// Reached is when the code host last delivered an update to this server
	// about anything (zero: not known). StartedAt is when Mergepace started
	// with the repository, while the events kept still say it. Both tell a
	// quiet or new repository from a host that can't reach the server.
	Reached, StartedAt time.Time
	// Hosted: whoever reads the rows doesn't run this server.
	Hosted bool

	// LastAgent is the agent that last asked for work and LastAgentAt
	// when (zero: none yet), read when AgentsRead.
	LastAgent   string
	LastAgentAt time.Time
	AgentsRead  bool

	// Usage is what the usage reports say about the last runs (UsageRow).
	// Not Read: the row is unknown.
	Usage UsageFacts

	Database Database

	// CIStuckSince is since when CI hasn't started on pull requests, once
	// that has held new work for 6 hours (zero: it isn't).
	CIStuckSince time.Time

	// DocsSuggest are the top folders whose changes most often came with
	// docs changes (SuggestWatch), when DocsWatchSet is false; none: no
	// suggestion. DocsWatchSet is true when docs.watch is already set.
	DocsSuggest  []string
	DocsWatchSet bool

	// RepoFiles are what the check of the files a repository should have
	// found (internal/repofiles), when RepoFilesRead; not read: no row.
	RepoFiles     []repofiles.Result
	RepoFilesRead bool

	// DeployWorkflow is deploy.workflow as Mergepace saved it ("": none
	// named, so no row), and DeployWorkflowFile whether the repository has
	// that file in .github/workflows/ (NotRead: not known, from the
	// repository's file list Mergepace keeps already).
	DeployWorkflow     string
	DeployWorkflowFile Check

	Require Require
	// PlanNeeded names the plans that allow it, in the code host's own
	// words (codehost.PlanNeeded); "" reads a paid plan of the host.
	PlanNeeded string

	// AdminBypass says whether the rule Mergepace made to require its
	// check lets anyone get around it (Yes), nobody (No), or there's no
	// such rule or it couldn't be read (NotRead). Read only when Require
	// is Required.
	AdminBypass Check
	// OtherRuleRequires says that a rule other than Mergepace's own (the
	// organization's rules, or branch protection) also requires the check,
	// so admins can't merge without it even with a bypass on Mergepace's
	// rule (Yes), or that nothing says so (NotRead). Read only when
	// AdminBypass is No.
	OtherRuleRequires Check

	// Conflicts is how many open pull requests the code host says can't
	// merge because of conflicts, among the newest ConflictsMax (not read:
	// not known). ConflictsMore is true when the count may be higher: more
	// open pull requests than were looked at, or some the host hasn't
	// worked out yet. It isn't a Setup row (ConflictsOf).
	Conflicts     Num
	ConflictsMore bool
}

// ConflictsMax is the most open pull requests a Host looks at for
// Facts.Conflicts, newest first.
const ConflictsMax = 30

// ConflictsOf reads the conflicts count of rows (Latest's): how many, whether
// there may be more, and ok when it was read.
func ConflictsOf(rows []Row) (n int, more, ok bool) {
	for _, r := range rows {
		if r.Key == KeyInstalled && r.ConflictsRead {
			return r.Conflicts, r.ConflictsMore, true
		}
	}
	return 0, false, false
}

// Rows gives the Setup rows for f: always these ten, in this order:
// installed, can post its check, tests, security alerts, task label, the
// code host reaches Mergepace, an agent is connected, agents report their
// usage, nothing is lost on restart, the check is required. Then two optional ones, only when they
// apply: admin_bypass, when the check is required by Mergepace's own rule
// and nobody can get around it, and docs_watch, when there is a docs.watch
// suggestion (docswatch.go).
func Rows(f Facts) []Row {
	v := vars(f)
	inst := installed(f, v)
	if f.Conflicts.Read {
		inst.Conflicts, inst.ConflictsRead, inst.ConflictsMore = f.Conflicts.N, true, f.ConflictsMore
	}
	rows := []Row{
		inst,
		postCheck(f, v),
		tests(f, v),
		alerts(f, v),
		withQuestion(taskLabel(f, v), f),
		events(f, v),
		agent(f, v),
		UsageRow(f.Usage),
		restart(f, v),
		required(f, v),
	}
	if r, ok := adminBypass(f, v); ok {
		rows = append(rows, r)
	}
	if r, ok := docsWatch(f, v); ok {
		rows = append(rows, r)
	}
	if f.RepoFilesRead {
		rows = append(rows, repoFilesRow(f.RepoFiles, v))
	}
	if r, ok := DeployWorkflowRow(f); ok {
		rows = append(rows, r)
	}
	return rows
}

// vars are the placeholders every sentence may use.
func vars(f Facts) []string {
	host := strings.TrimSpace(f.Host)
	if host == "" {
		host = say("host.default")
	}
	branch := strings.TrimSpace(f.Branch)
	if branch == "" {
		branch = say("branch.default")
	}
	return []string{"{host}", host, "{branch}", branch, "{check}", f.CheckName, "{label}", f.TaskLabel}
}

func with(v []string, more ...string) []string {
	return append(append([]string(nil), v...), more...)
}

func done(key string, v []string, detail string) Row {
	return Row{Key: key, State: Done, Title: say(key+".title", v...), Detail: detail}
}

// problem is a problem card whose title and detail are under the case's
// own keys.
func problem(key, name string, v []string, detailKey string) Row {
	return Row{Key: key, State: Problem, Problem: name, Title: say(name+".title", v...), Detail: say(detailKey, v...)}
}

// unknown is a row whose fact couldn't be read: its usual title, and a hint
// to try again.
func unknown(key string, v []string) Row {
	return Row{Key: key, State: Unknown, Title: say(key+".title", v...), Detail: say("unknown.detail"), Hint: say("unknown.hint")}
}

func installed(f Facts, v []string) Row {
	switch f.Installed {
	case Yes:
		return done(KeyInstalled, v, say("installed.detail", v...))
	case No:
		return Row{Key: KeyInstalled, State: Problem, Problem: "not_installed",
			Title: say("installed.problem.title", v...), Detail: say("installed.problem.detail", v...)}
	}
	return unknown(KeyInstalled, v)
}

func postCheck(f Facts, v []string) Row {
	switch f.CanPostCheck {
	case Yes:
		return done(KeyPostCheck, v, say("post_check.detail", v...))
	case No:
		if f.Require == Required || f.Require == RequireUnpinned {
			// Required, yet it can't be posted: every merge waits for it.
			return problem(KeyPostCheck, "checks_permission_removed", v, "checks_permission_removed.detail")
		}
		return problem(KeyPostCheck, "checks_refused", v, "checks_refused.detail")
	}
	return unknown(KeyPostCheck, v)
}

// tests is done when any recent pull request had a check other than
// Mergepace's own: a repository whose only check is Mergepace's runs no
// tests.
func tests(f Facts, v []string) Row {
	if !f.CIStuckSince.IsZero() {
		// CI stopped starting: whatever ran before, tests don't run now.
		return problem(KeyTests, "ci_not_started", with(v, "{ago}", Ago(f.Now.Sub(f.CIStuckSince))), "ci_not_started.detail")
	}
	if !f.PullsRead {
		return unknown(KeyTests, v)
	}
	n, k := len(f.Pulls), 0
	for _, p := range f.Pulls {
		if hasTests(p, f.CheckName) {
			k++
		}
	}
	v = with(v, "{n}", strconv.Itoa(n), "{k}", strconv.Itoa(k))
	switch {
	case k == 0 && n == 0:
		return problem(KeyTests, "no_tests", v, "no_tests.detail.none")
	case k == 0 && n == 1:
		return problem(KeyTests, "no_tests", v, "no_tests.detail.one")
	case k == 0:
		return problem(KeyTests, "no_tests", v, "no_tests.detail.many")
	case n == 1:
		return done(KeyTests, v, say("tests.detail.one", v...))
	case k == n:
		return done(KeyTests, v, say("tests.detail.all", v...))
	}
	return done(KeyTests, v, say("tests.detail.some", v...))
}

func hasTests(p Pull, own string) bool {
	own = strings.TrimSpace(own)
	for _, c := range p.Checks {
		c = strings.TrimSpace(c)
		if c != "" && !strings.EqualFold(c, own) {
			return true
		}
	}
	return false
}

func alerts(f Facts, v []string) Row {
	source := strings.TrimSpace(f.AlertSource)
	if source == "" {
		source = say("alerts.default_source")
	}
	v = with(v, "{alerts}", source, "{n}", strconv.Itoa(f.OpenAlerts))
	switch f.Alerts {
	case Yes:
		r := done(KeyAlerts, v, say("alerts.detail", v...))
		r.Count = f.OpenAlerts
		return r
	case No:
		return Row{Key: KeyAlerts, State: Optional, Title: say("alerts.off.title", v...), Detail: say("alerts.off.detail", v...)}
	}
	return unknown(KeyAlerts, v)
}

func taskLabel(f Facts, v []string) Row {
	r := taskLabelRow(f, v)
	r.Label = strings.TrimSpace(f.TaskLabel)
	return r
}

func taskLabelRow(f Facts, v []string) Row {
	if !f.Labelled.Read {
		return unknown(KeyTaskLabel, v)
	}
	if f.Labelled.N > 0 {
		return done(KeyTaskLabel, v, say("task_label.detail", v...))
	}
	switch f.LabelExists {
	case Yes:
		// The label is there; only the issues are missing.
		return problem(KeyTaskLabel, ProblemNoLabelledIssues, v, ProblemNoLabelledIssues+".detail")
	case No:
		return problem(KeyTaskLabel, ProblemNoTaskLabel, v, ProblemNoTaskLabel+".detail")
	}
	// Whether the label exists couldn't be read: never said to be
	// missing (with an offer to create it) nor there.
	return problem(KeyTaskLabel, ProblemTaskLabelNotKnown, v, ProblemTaskLabelNotKnown+".detail")
}

// withQuestion puts the question label's fact on the task label row r.
func withQuestion(r Row, f Facts) Row {
	q := strings.TrimSpace(f.QuestionLabel)
	if q == "" {
		return r
	}
	r.Question, r.QuestionExists = q, f.QuestionExists
	if strings.EqualFold(q, strings.TrimSpace(f.TaskLabel)) {
		r.QuestionExists = f.LabelExists // the same label: one answer
	}
	return r
}

// firstUpdateWait is how long after Mergepace started with a repository "no
// update has arrived yet" is no problem.
const firstUpdateWait = time.Hour

// waitsFirstUpdate is the events row's Problem while no update from the code
// host ever arrived.
const waitsFirstUpdate = "no_update_yet"

// Ticks says whether an update from the code host that just arrived may change
// rows: they still wait for the first one, or, with tested (a test's result on a
// pull request), for the first tests. Once they are there it says no, so a busy
// repository isn't checked again for each update.
func Ticks(rows []Row, tested bool) bool {
	return slices.ContainsFunc(rows, func(r Row) bool {
		return r.Key == KeyEvents && r.Problem == waitsFirstUpdate || tested && r.Key == KeyTests && r.Problem == "no_tests"
	})
}

func events(f Facts, v []string) Row {
	if !f.FailedToday.Read {
		return unknown(KeyEvents, v)
	}
	next := "github_cant_reach.next"
	if f.Hosted {
		next = "github_cant_reach.next.hosted"
	}
	v = with(v, "{next}", say(next))
	switch n := f.FailedToday.N; {
	case n == 1:
		return problem(KeyEvents, "github_cant_reach", v, "github_cant_reach.detail.one")
	case n > 1:
		return problem(KeyEvents, "github_cant_reach", with(v, "{n}", strconv.Itoa(n)), "github_cant_reach.detail")
	case f.LastEvent.IsZero() && !f.Reached.IsZero():
		return done(KeyEvents, v, say("events.detail.quiet", v...))
	case f.LastEvent.IsZero() && f.Now.Sub(f.StartedAt) < firstUpdateWait:
		return Row{Key: KeyEvents, State: Unknown, Problem: waitsFirstUpdate, Title: say(KeyEvents+".title", v...), Detail: say("events.detail.first", v...)}
	case f.LastEvent.IsZero():
		r := problem(KeyEvents, "github_cant_reach", v, "github_cant_reach.detail.0")
		r.Problem = waitsFirstUpdate
		return r
	}
	return done(KeyEvents, v, say("events.detail", with(v, "{ago}", Ago(f.Now.Sub(f.LastEvent)))...))
}

func agent(f Facts, v []string) Row {
	if !f.AgentsRead {
		return unknown(KeyAgent, v)
	}
	if f.LastAgentAt.IsZero() || strings.TrimSpace(f.LastAgent) == "" {
		return problem(KeyAgent, "no_agent_yet", v, "no_agent_yet.detail")
	}
	return done(KeyAgent, v, say("agent.detail", with(v, "{agent}", strings.TrimSpace(f.LastAgent), "{ago}", Ago(f.Now.Sub(f.LastAgentAt)))...))
}

func restart(f Facts, v []string) Row {
	switch f.Database {
	case DatabaseOK:
		return done(KeyRestart, v, say("restart.detail"))
	case DatabaseDown:
		return problem(KeyRestart, "database_down", v, "database_down.detail")
	case DatabaseNone:
		return problem(KeyRestart, "no_database", v, "no_database.detail")
	}
	return unknown(KeyRestart, v)
}

func required(f Facts, v []string) Row {
	state := f.Require
	if f.CanPostCheck == No && state != Required && state != RequireUnpinned && state != RequireNotRead {
		state = RequireChecksRefused // requiring it now would block every merge
	}
	switch state {
	case Required:
		return done(KeyRequired, v, say("required.detail", v...))
	case RequirePlan, RequirePermission, RequireChecksRefused, RequireOtherApp, RequireUnpinned, RequireReady:
		plan := strings.TrimSpace(f.PlanNeeded)
		if plan == "" {
			plan = say("require.plan.default", v...)
		}
		nv := with(v, "{plan}", plan)
		s := string(state)
		return Row{Key: KeyRequired, State: Problem, Problem: s,
			Title: say("require.title", v...), Detail: say("require.detail", v...),
			NoteTitle: say("require."+s+".title", nv...), NoteDetail: say("require."+s+".detail", nv...)}
	}
	r := unknown(KeyRequired, v)
	r.Title = say("require.title", v...)
	return r
}

// adminBypass is the optional row offering an admin bypass, when the
// check is required by Mergepace's own rule and nobody can get around it.
// Its note is the "Looser:" line, shown before the button.
func adminBypass(f Facts, v []string) (Row, bool) {
	if f.Require != Required || f.AdminBypass != No {
		return Row{}, false
	}
	detail := say("admin_bypass.detail", v...)
	if f.OtherRuleRequires == Yes {
		detail = say("admin_bypass.detail.other", v...)
	}
	return Row{Key: KeyAdminBypass, State: Optional, Title: say("admin_bypass.title", v...),
		Detail: detail, NoteDetail: AdminBypassLooser()}, true
}

// KeyReviewers is the row "A merge rule needs 2 reviewer agents, but
// Mergepace's own starts count as one" (#1778). The Setup page adds it
// (ReviewersRow), only when it applies.
const KeyReviewers = "reviewers"

// Reviewers is what Mergepace knows about whether a repository's merge
// rules can get their reviewer agents. The zero value is not read.
type Reviewers struct {
	// Read is false when the merge rules couldn't be read.
	Read bool
	// Most is the most reviewer agents any merge rule asks for (at least
	// 1 when Read).
	Most int
	// Other is true when a reviewer other than Mergepace's own starts can
	// approve: a reviewer key, or a trusted reviewer account.
	Other bool
	// By says what counted when Other (ReviewersByTrusted or
	// ReviewersByKey), for the done row to name (#2122); empty or
	// anything else gets a detail that names neither.
	By string
}

// ReviewersRow is the row for r (#1778): Mergepace's own starts all count
// as one reviewer, so a rule needing 2 or more reviewer agents can't be
// met by them alone. A problem when a rule needs 2 or more and no other
// reviewer can approve; done when one can; unknown when the rules can't be
// read. ok is false when no rule needs more than 1: nothing to show. The
// done row names what counted (r.By, reviewersDetail). One start still
// counts as one reviewer: the row never makes a rule looser.
func ReviewersRow(r Reviewers) (Row, bool) {
	if !r.Read {
		return unknown(KeyReviewers, nil), true
	}
	if r.Most < 2 {
		return Row{}, false
	}
	v := []string{"{n}", strconv.Itoa(r.Most)}
	if r.Other {
		return done(KeyReviewers, v, reviewersDetail(r.Most, r.By)), true
	}
	return problem(KeyReviewers, "reviewers_starts_one", v, "reviewers_starts_one.detail"), true
}

// AdminBypassLooser is the "Looser:" line of letting admins merge by hand
// while Mergepace is down, the same on the Require screen and on Setup.
func AdminBypassLooser() string { return say("admin_bypass.looser") }

// Ago says how long ago d was, in plain words ("4 minutes ago"). The
// repository page uses it too, so both say the same words.
func Ago(d time.Duration) string {
	switch {
	case d < time.Minute:
		return say("ago.now")
	case d < 2*time.Minute:
		return say("ago.minute")
	case d < time.Hour:
		return say("ago.minutes", "{n}", strconv.Itoa(int(d/time.Minute)))
	case d < 2*time.Hour:
		return say("ago.hour")
	case d < 24*time.Hour:
		return say("ago.hours", "{n}", strconv.Itoa(int(d/time.Hour)))
	case d < 48*time.Hour:
		return say("ago.day")
	}
	return say("ago.days", "{n}", strconv.Itoa(int(d/(24*time.Hour))))
}

// ProxyRow is the server row for f.ProxyHeader, and false when no proxy
// header was seen (or the setting is set, which leaves it empty): no row for
// people without a proxy.
func ProxyRow(f Facts) (Row, bool) {
	h := strings.TrimSpace(f.ProxyHeader)
	if h == "" {
		return Row{}, false
	}
	return Row{Key: KeyProxy, State: Problem, Problem: "proxy_callers",
		Title:  say("proxy.title"),
		Detail: say("proxy.detail.admin", "{header}", h)}, true
}

// The issue template rows (#1753): a template that adds the task or urgent
// label (KeyTemplateTask), one that adds the question label
// (KeyTemplateQuestion), and the row shown while the templates couldn't
// be read (KeyTemplates). The Setup page adds them (TemplateRows), only
// when they apply.
const (
	KeyTemplateTask     = "template_task"
	KeyTemplateQuestion = "template_question"
	KeyTemplates        = "issue_templates"
)

// Template is one issue template: its name as people pick it on the code
// host, its file, and the labels it adds to every issue opened with it.
// Only these facts are read from a template: its text is never used.
type Template struct {
	Name   string
	File   string
	Labels []string
}

// TemplateLabels are the labels an issue template shouldn't add: the task
// label and the urgent label (a template adds them for anyone, so they
// make no task on an issue from someone without write access), and the
// question label (anyone's counts, so it holds every new issue back).
// Empty ones aren't checked.
type TemplateLabels struct {
	Task, Urgent, Question string
}

// templateNamesShown is the most template names a row names; the rest
// are counted ("and 2 more").
const templateNamesShown = 3

// TemplateRows are the issue template rows for ts, the templates read on
// branch: none when no template adds the task, urgent or question label;
// a problem row naming the templates that add the task or urgent label,
// and one naming those that add the question label, each with one fix:
// remove the label from the template. read is false when the templates
// couldn't be read: one unknown row, never "nothing to fix". Labels are
// compared as the code host does, ignoring case.
func TemplateRows(ts []Template, read bool, branch string, l TemplateLabels) []Row {
	if !read {
		r := unknown(KeyTemplates, nil)
		r.Hint = say("issue_templates.hint")
		return []Row{r}
	}
	same := func(a, b string) bool {
		b = strings.TrimSpace(b)
		return b != "" && strings.EqualFold(strings.TrimSpace(a), b)
	}
	var task, question []Template
	var taskLabels []string
	for _, t := range ts {
		hitTask, hitQuestion := false, false
		for _, x := range t.Labels {
			switch {
			case same(x, l.Question):
				hitQuestion = true
			case same(x, l.Task), same(x, l.Urgent):
				hitTask = true
				if !containsFold(taskLabels, x) {
					taskLabels = append(taskLabels, strings.TrimSpace(x))
				}
			}
		}
		if hitTask {
			task = append(task, t)
		}
		if hitQuestion {
			question = append(question, t)
		}
	}
	var rows []Row
	if len(task) > 0 {
		rows = append(rows, templateRow(KeyTemplateTask, task, taskLabels, branch))
	}
	if len(question) > 0 {
		rows = append(rows, templateRow(KeyTemplateQuestion, question, []string{strings.TrimSpace(l.Question)}, branch))
	}
	return rows
}

func templateRow(key string, ts []Template, labels []string, branch string) Row {
	names := make([]string, len(ts))
	for i, t := range ts {
		names[i] = `"` + t.Name + `"`
	}
	n := "one"
	if len(ts) > 1 {
		n = "many"
	}
	ls := "one"
	if len(labels) > 1 {
		ls = "many"
	}
	v := []string{"{templates}", joinNames(names), "{labels}", joinNames(labels)}
	return Row{Key: key, State: Problem, Problem: key,
		Title:  say(key+".title."+n+"."+ls, v...),
		Detail: say(key+".detail."+n+"."+ls, v...),
		File:   ts[0].File, Branch: strings.TrimSpace(branch)}
}

// joinNames joins names in plain words: "a", "a and b", "a, b and c", and
// past templateNamesShown "a, b, c and 2 more".
func joinNames(names []string) string {
	if len(names) > templateNamesShown {
		rest := len(names) - templateNamesShown
		return strings.Join(names[:templateNamesShown], ", ") + " " + say("names.more", "{n}", strconv.Itoa(rest))
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " " + say("names.and") + " " + names[len(names)-1]
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(strings.TrimSpace(x), strings.TrimSpace(s)) {
			return true
		}
	}
	return false
}

// ProblemDeployWorkflow is the deploy workflow row's Problem name.
const ProblemDeployWorkflow = "deploy_workflow_missing"

// DeployWorkflowRow is the row for a deploy.workflow that names a file the
// repository doesn't have: without it Mergepace never sees a deploy, so the
// "main isn't deployed" alert is off and nothing else says so. A file that
// is there gives no row; one that couldn't be checked gives an unknown row,
// never a fine one. No workflow named gives no row.
func DeployWorkflowRow(f Facts) (Row, bool) {
	file := strings.TrimSpace(f.DeployWorkflow)
	if file == "" {
		return Row{}, false
	}
	v := with(vars(f), "{file}", file)
	switch f.DeployWorkflowFile {
	case Yes:
		return Row{}, false
	case No:
		return Row{Key: KeyDeployWorkflow, State: Problem, Problem: ProblemDeployWorkflow,
			Title:  say(ProblemDeployWorkflow+".title", v...),
			Detail: say(ProblemDeployWorkflow+".detail", v...)}, true
	}
	u := unknown(KeyDeployWorkflow, v)
	return u, true
}
