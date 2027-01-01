package setupcheck

import (
	"strings"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 1, 3, 0, 0, 0, time.UTC)

// healthy is a repository where everything is done.
func healthy() Facts {
	return Facts{
		Host: "GitHub", Branch: "main", Now: now,
		Installed: Yes, CanPostCheck: Yes, CheckName: "Mergepace merge rules",
		PullsRead: true, Pulls: tenPulls("test"),
		Alerts: Yes, OpenAlerts: 0, AlertSource: "Dependabot",
		TaskLabel: "agent-ready", LabelExists: Yes, Labelled: Count(3),
		LastEvent: now.Add(-2 * time.Minute), FailedToday: Count(0),
		LastAgent: "The builder", LastAgentAt: now.Add(-4 * time.Minute), AgentsRead: true,
		Usage:    usageRuns(20, 20, 20, false),
		Database: DatabaseOK,
		Require:  Required,
	}
}

// usageRuns is n runs of the last 7 days, the first reported of them
// reported and the first snapped of them (all reported) sent snapshots; the
// newest run reported.
func usageRuns(n, reported, snapped int, budget bool) UsageFacts {
	u := UsageFacts{Read: true, Budget: budget, Snapped: snapped}
	u.Cover.Add(reported, n-reported)
	if n > 0 {
		u.Last = &LastRun{Reported: true, Ago: 4 * time.Minute}
	}
	return u
}

func tenPulls(checks ...string) []Pull {
	ps := make([]Pull, 10)
	for i := range ps {
		ps[i] = Pull{Checks: checks}
	}
	return ps
}

func row(t *testing.T, f Facts, key string) Row {
	t.Helper()
	for _, r := range Rows(f) {
		if r.Key == key {
			return r
		}
	}
	t.Fatalf("no row %q", key)
	return Row{}
}

func TestOrderAndAllDone(t *testing.T) {
	rows := Rows(healthy())
	want := []struct{ key, title, detail string }{
		{KeyInstalled, "Mergepace is installed on GitHub", "It can read pull requests, issues and test results here."},
		{KeyPostCheck, "It can post its check", `GitHub shows "Mergepace merge rules" on every pull request.`},
		{KeyTests, "Tests run on pull requests", "Test results arrived on the last 10 pull requests."},
		{KeyAlerts, "Security alerts are on", "Dependabot alerts are on. 0 open."},
		{KeyTaskLabel, "Tasks have a label", "Open issues labelled agent-ready are handed to agents."},
		{KeyEvents, "GitHub reaches Mergepace", "Last update from GitHub 2 minutes ago. None failed today."},
		{KeyAgent, "An agent is connected", "The builder asked for work 4 minutes ago."},
		{KeyUsageReport, "Agents report their usage", "20 of 20 runs in the last 7 days reported how much they used. Last run reported: yes (4 minutes ago)."},
		{KeyRestart, "Nothing is lost on restart", "Tasks taken, rules and history are saved."},
		{KeyRequired, "GitHub requires Mergepace's check", "Pull requests into main wait for Mergepace to say yes."},
	}
	if len(rows) != len(want) {
		t.Fatalf("%d rows, want %d", len(rows), len(want))
	}
	for i, w := range want {
		r := rows[i]
		if r.Key != w.key || r.State != Done || r.Title != w.title || r.Detail != w.detail || r.Problem != "" || r.Hint != "" {
			t.Errorf("row %d = %+v, want %s done %q / %q", i, r, w.key, w.title, w.detail)
		}
	}
}

// No alarm about updates while the code host reaches the server with news of
// other repositories, nor in a repository's first hour (#1771).
func TestNoUpdateYetIsNoAlarm(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.LastEvent, f.StartedAt = time.Time{}, now.Add(-firstUpdateWait+time.Minute)
	if r := row(t, f, KeyEvents); r.State != Unknown || r.Hint != "" || !strings.Contains(r.Detail, "nothing to do here") || !Ticks([]Row{r}, false) {
		t.Errorf("in the first hour: %+v", r)
	}
	f.StartedAt, f.Reached = time.Time{}, now.Add(-time.Minute)
	if r := row(t, f, KeyEvents); r.State != Done || !strings.Contains(r.Detail, "Nothing has happened in this repository") || Ticks([]Row{r}, false) {
		t.Errorf("a quiet repository: %+v", r)
	}
	f.FailedToday = Count(2)
	if r := row(t, f, KeyEvents); r.State != Problem {
		t.Errorf("updates failed today: %+v", r)
	}
}

// Every fact left unread gives "unknown" with a hint, never "done".
func TestNothingReadIsUnknown(t *testing.T) {
	for _, r := range Rows(Facts{Now: now}) {
		if r.State != Unknown || r.Hint == "" || r.Detail != "Mergepace couldn't check this just now." || r.Title == "" {
			t.Errorf("%s: %+v, want unknown with a hint", r.Key, r)
		}
		if !strings.Contains(r.Hint, "try again") {
			t.Errorf("%s: hint %q doesn't say to try again", r.Key, r.Hint)
		}
	}
	// One fact unread among good ones is unknown on its own.
	f := healthy()
	f.FailedToday = Num{}
	if r := row(t, f, KeyEvents); r.State != Unknown || r.Title != "GitHub reaches Mergepace" {
		t.Fatalf("events unread: %+v", r)
	}
}

func TestProblems(t *testing.T) {
	cases := []struct {
		name    string
		change  func(*Facts)
		key     string
		problem string
		title   string
		detail  string
	}{
		{"checks permission removed", func(f *Facts) { f.CanPostCheck = No }, KeyPostCheck, "checks_permission_removed",
			"Every merge into main is blocked",
			"GitHub requires Mergepace's check, but Mergepace is no longer allowed to post it (the Checks permission was removed). Accept it again on GitHub, or undo the requirement until then."},
		{"checks refused, not required yet", func(f *Facts) { f.CanPostCheck, f.Require = No, RequireReady }, KeyPostCheck, "checks_refused",
			"GitHub refuses Mergepace's check", "Mergepace isn't allowed to post checks here. Accept the Checks permission on GitHub first."},
		{"github can't reach", func(f *Facts) { f.FailedToday = Count(12) }, KeyEvents, "github_cant_reach",
			"GitHub can't reach Mergepace",
			"12 updates from GitHub failed today. Mergepace still re-checks pull requests every 15 minutes, so things are slower but nothing is lost. Whoever runs this server should check that it's online."},
		{"one update failed", func(f *Facts) { f.FailedToday = Count(1) }, KeyEvents, "github_cant_reach",
			"GitHub can't reach Mergepace", "1 update from GitHub failed today. " + cantReachNext + "Whoever runs this server should check that it's online."},
		{"no update ever", func(f *Facts) { f.LastEvent = time.Time{} }, KeyEvents, waitsFirstUpdate,
			"GitHub can't reach Mergepace", "No update from GitHub has arrived yet. " + cantReachNext + "Whoever runs this server should check that it's online."},
		{"no update for an hour, hosted", func(f *Facts) { f.LastEvent, f.StartedAt, f.Hosted = time.Time{}, now.Add(-firstUpdateWait), true }, KeyEvents, waitsFirstUpdate,
			"GitHub can't reach Mergepace", "No update from GitHub has arrived yet. " + cantReachNext + "There is nothing for you to do."},
		{"no task label", func(f *Facts) { f.LabelExists, f.Labelled = No, Count(0) }, KeyTaskLabel, "no_task_label",
			"Give agents something to do",
			"Agents take open issues labelled agent-ready, and none have it yet. Mergepace can create the label; then add it to the issues agents may work on."},
		{"label exists, no issues", func(f *Facts) { f.Labelled = Count(0) }, KeyTaskLabel, "no_labelled_issues",
			"Give agents something to do", "Agents take open issues labelled agent-ready, and none have it yet. Add it to the issues agents may work on."},
		{"label not read, no issues", func(f *Facts) { f.LabelExists, f.Labelled = NotRead, Count(0) }, KeyTaskLabel, "task_label_not_known",
			"Give agents something to do",
			"Agents take open issues labelled agent-ready, and none have it yet. Mergepace couldn't check whether the label exists: add it to the issues agents may work on, creating it on GitHub first if it isn't there."},
		{"no agent yet", func(f *Facts) { f.LastAgent, f.LastAgentAt = "", time.Time{} }, KeyAgent, "no_agent_yet",
			"Add an agent", "No agent has asked for work here yet."},
		{"no tests", func(f *Facts) { f.Pulls = tenPulls() }, KeyTests, "no_tests",
			"Run your tests on pull requests",
			"Mergepace hasn't seen test results on any of the last 10 pull requests here. The merge rules wait for tests to pass, so nothing can be merged until tests run. Add a step to your test system that runs your tests on every pull request, then push a commit to an open pull request. This turns green by itself once results arrive."},
		{"only Mergepace's own check", func(f *Facts) { f.Pulls = tenPulls(" mergepace MERGE rules ", "") }, KeyTests, "no_tests",
			"Run your tests on pull requests", "Mergepace hasn't seen test results on any of the last 10 pull requests here. " + noTestsNext},
		{"one pull request, no tests", func(f *Facts) { f.Pulls = []Pull{{Checks: []string{"Mergepace merge rules"}}} }, KeyTests, "no_tests",
			"Run your tests on pull requests", "Mergepace hasn't seen test results on the last pull request here. " + noTestsNext},
		{"no pull requests yet", func(f *Facts) { f.Pulls = nil }, KeyTests, "no_tests",
			"Run your tests on pull requests", "Mergepace hasn't seen test results on a pull request here yet. " + noTestsNext},
		{"database down", func(f *Facts) { f.Database = DatabaseDown }, KeyRestart, "database_down",
			"Changes aren't being saved",
			"Mergepace can't reach its database. It keeps working and tries again every minute, but tasks taken, rules and history are lost if it restarts. Ask whoever runs this server to check its database."},
		{"no database", func(f *Facts) { f.Database = DatabaseNone }, KeyRestart, "no_database",
			"Changes aren't being saved",
			"Mergepace runs without a database, so tasks taken, rules and history are lost if it restarts. Ask whoever runs this server to give it a database."},
		{"not installed", func(f *Facts) { f.Installed = No }, KeyInstalled, "not_installed",
			"Mergepace isn't installed on GitHub",
			"Install it on GitHub for this repository, so it can read pull requests, issues and test results here."},
	}
	for _, c := range cases {
		f := healthy()
		c.change(&f)
		r := row(t, f, c.key)
		if r.State != Problem || r.Problem != c.problem || r.Title != c.title || r.Detail != c.detail {
			t.Errorf("%s: got %+v\nwant problem %s %q / %q", c.name, r, c.problem, c.title, c.detail)
		}
		// Only that row changes.
		for _, o := range Rows(f) {
			if o.Key != c.key && o.State != Done && !(c.key == KeyPostCheck && o.Key == KeyRequired) {
				t.Errorf("%s: row %s is %s too", c.name, o.Key, o.State)
			}
		}
	}
}

func TestOtherDoneAndOptionalStates(t *testing.T) {
	f := healthy()
	f.Pulls = append(tenPulls("Mergepace merge rules")[:7], Pull{Checks: []string{"test"}}, Pull{Checks: []string{"lint", "Mergepace merge rules"}}, Pull{Checks: []string{"build"}})
	if r := row(t, f, KeyTests); r.State != Done || r.Detail != "Test results arrived on 3 of the last 10 pull requests." {
		t.Errorf("some with tests: %+v", r)
	}
	f.Pulls = []Pull{{Checks: []string{"test"}}}
	if r := row(t, f, KeyTests); r.State != Done || r.Detail != "Test results arrived on the last pull request." {
		t.Errorf("one with tests: %+v", r)
	}

	f = healthy()
	f.Alerts, f.OpenAlerts = Yes, 2
	if r := row(t, f, KeyAlerts); r.Count != 2 {
		t.Errorf("the alerts row keeps the open count for the Overview: %d, want 2", r.Count)
	}
	if r := row(t, f, KeyAlerts); r.State != Done || r.Detail != "Dependabot alerts are on. 2 open." {
		t.Errorf("alerts open: %+v", r)
	}
	f.Alerts = No
	if r := row(t, f, KeyAlerts); r.State != Optional || r.Title != "Security alerts are off" ||
		r.Detail != "Turn on Dependabot alerts on GitHub, so Mergepace knows when a pull request comes with an open alert. "+
			"Until then it treats every pull request as if an alert were open, so even a docs change waits for a reviewer." {
		t.Errorf("alerts off: %+v", r)
	}

	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{30 * time.Second, "just now"}, {time.Minute, "1 minute ago"}, {59 * time.Minute, "59 minutes ago"},
		{time.Hour, "1 hour ago"}, {5 * time.Hour, "5 hours ago"}, {30 * time.Hour, "1 day ago"}, {72 * time.Hour, "3 days ago"},
	} {
		f := healthy()
		f.LastAgentAt = now.Add(-c.d)
		if r := row(t, f, KeyAgent); r.State != Done || r.Detail != "The builder asked for work "+c.want+"." {
			t.Errorf("%v: %q", c.d, r.Detail)
		}
	}
}

func TestRequireStates(t *testing.T) {
	cases := []struct {
		state       Require
		title, note string
	}{
		{RequirePlan, "Your GitHub plan doesn't allow this on a private repository",
			"It needs GitHub Team for an organization, or GitHub Pro for a personal account. Until then, agents that follow their instructions still ask Mergepace before they merge."},
		{RequirePermission, "Mergepace needs to be allowed to manage rules",
			"GitHub shows you the permission Mergepace asks for (Administration). Accept it, then come back here."},
		{RequireChecksRefused, "GitHub refuses Mergepace's check",
			"Mergepace isn't allowed to post checks here. Requiring it now would block every merge. Accept the Checks permission on GitHub first."},
		{RequireOtherApp, "Another rule requires a check with the same name",
			"It's not in Mergepace's own ruleset, so Mergepace won't change it. Merges may wait for a check that never comes. Remove that requirement on GitHub (Settings, then Rules or Branches), then check again."},
		{RequireUnpinned, "The check is required, but any app could post it",
			"Mergepace can tie it to itself so nothing else can stand in for it."},
		{RequireReady, "", "You can undo it here. If Mergepace is down, merges into main wait until it's back."},
	}
	for _, c := range cases {
		f := healthy()
		f.Require = c.state
		f.PlanNeeded = "GitHub Team for an organization, or GitHub Pro for a personal account"
		r := row(t, f, KeyRequired)
		if r.State != Problem || r.Problem != string(c.state) || r.Title != "Require Mergepace's check" ||
			r.Detail != "Then pull requests into main can't merge until Mergepace says yes, whoever presses merge." ||
			r.NoteTitle != c.title || r.NoteDetail != c.note {
			t.Errorf("%s: %+v", c.state, r)
		}
	}

	// Without the plan's name, a plain fallback.
	f := healthy()
	f.Require = RequirePlan
	if r := row(t, f, KeyRequired); !strings.HasPrefix(r.NoteDetail, "It needs a paid GitHub plan.") {
		t.Errorf("plan fallback: %q", r.NoteDetail)
	}
	// Can't post the check and not required yet: requiring it would block
	// every merge, whatever else stands in the way.
	f.CanPostCheck = No
	if r := row(t, f, KeyRequired); r.Problem != "checks_refused" {
		t.Errorf("can't post, plan: %+v", r)
	}
	// Not read: unknown, with the "make it required" title.
	f = healthy()
	f.Require = RequireNotRead
	if r := row(t, f, KeyRequired); r.State != Unknown || r.Title != "Require Mergepace's check" || r.Hint == "" {
		t.Errorf("not read: %+v", r)
	}
}

// Nothing names a vendor of its own: the host's name and the alert source
// come from the facts.
func TestHostNameFromFacts(t *testing.T) {
	f := healthy()
	f.Host, f.AlertSource, f.Branch = "Forgejo", "", "trunk"
	f.Require = RequireOtherApp
	f.FailedToday = Count(3)
	var all []string
	for _, r := range Rows(f) {
		all = append(all, r.Title, r.Detail, r.NoteTitle, r.NoteDetail)
	}
	for _, r := range Rows(Facts{Now: now}) {
		all = append(all, r.Title)
	}
	s := strings.Join(all, "\n")
	for _, bad := range []string{"GitHub", "Dependabot"} {
		if strings.Contains(s, bad) {
			t.Errorf("text names %s without the facts saying so:\n%s", bad, s)
		}
	}
	for _, want := range []string{"Mergepace is installed on Forgejo", "Forgejo can't reach Mergepace", "Security alerts are on. 0 open.", "into trunk"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q", want)
		}
	}
	if r := row(t, Facts{Now: now, Installed: Yes}, KeyInstalled); r.Title != "Mergepace is installed on the code host" {
		t.Errorf("no host name: %q", r.Title)
	}
	for k, v := range text {
		if strings.Contains(v, "GitHub") || strings.Contains(v, "Dependabot") {
			t.Errorf("text %s names a vendor: %q", k, v)
		}
	}
}

func TestAgo(t *testing.T) {
	for d, want := range map[time.Duration]string{
		-time.Minute:       "just now",
		30 * time.Second:   "just now",
		90 * time.Second:   "1 minute ago",
		59 * time.Minute:   "59 minutes ago",
		61 * time.Minute:   "1 hour ago",
		23 * time.Hour:     "23 hours ago",
		47 * time.Hour:     "1 day ago",
		9 * 24 * time.Hour: "9 days ago",
	} {
		if got := Ago(d); got != want {
			t.Errorf("Ago(%s) = %q, want %q", d, got, want)
		}
	}
}

// Server settings are never in a card's own words, which everyone reads;
// AdminDetail adds them only for the person who runs the server.
func TestServerSettingsOnlyInAdminDetail(t *testing.T) {
	for k, v := range text {
		if strings.HasSuffix(k, ".admin") {
			continue
		}
		for _, name := range []string{"DATABASE_URL", "MERGEPACE_", "GITHUB_TOKEN", "/api/v1", "next_task"} {
			if strings.Contains(v, name) {
				t.Errorf("%s names %s: %q", k, name, v)
			}
		}
	}
	for _, p := range []string{"database_down", "no_database"} {
		r := Row{Key: KeyRestart, State: Problem, Problem: p}
		if got := AdminDetail(r); !strings.Contains(got, "DATABASE_URL") {
			t.Errorf("AdminDetail(%s) = %q, want the setting named", p, got)
		}
	}
	if got := AdminDetail(Row{Key: KeyRestart, State: Done}); got != "" {
		t.Errorf("AdminDetail(done) = %q, want nothing", got)
	}
	if got := AdminDetail(Row{Key: KeyTests, State: Problem, Problem: "no_tests"}); got != "" {
		t.Errorf("AdminDetail(no_tests) = %q, want nothing", got)
	}
}

// When another rule also requires the check, the row says admins stay
// blocked and where to change it; the button's note stays the same.
func TestAdminBypassRowOtherRule(t *testing.T) {
	f := healthy()
	f.AdminBypass, f.OtherRuleRequires = No, Yes
	rows := Rows(f)
	r := rows[len(rows)-1]
	if r.Key != KeyAdminBypass || !strings.Contains(r.Detail, "Another rule on") || !strings.Contains(r.Detail, "Settings, then Rules or Branches") ||
		strings.Contains(r.Detail, "You can let admins still merge") || r.NoteDetail != AdminBypassLooser() {
		t.Errorf("row: %+v", r)
	}
	f.OtherRuleRequires = NotRead
	rows = Rows(f)
	if d := rows[len(rows)-1].Detail; !strings.Contains(d, "You can let admins still merge") {
		t.Errorf("not read keeps today's text: %q", d)
	}
}

// The admin bypass row shows only when the check is required by
// Mergepace's own rule and nobody can get around it; it is optional, and
// its note is the "Looser:" line.
func TestAdminBypassRow(t *testing.T) {
	f := healthy()
	f.AdminBypass = No
	rows := Rows(f)
	r := rows[len(rows)-1]
	if r.Key != KeyAdminBypass || r.State != Optional || r.Title != "If Mergepace is down, nobody can merge here" ||
		r.NoteDetail != "Looser: repository admins can merge without Mergepace's check." || !strings.Contains(r.Detail, "main") {
		t.Errorf("row: %+v", r)
	}
	if r.NoteDetail != AdminBypassLooser() {
		t.Errorf("Looser line differs: %q", AdminBypassLooser())
	}
	for name, g := range map[string]Facts{
		"bypass on": func() Facts { f := healthy(); f.AdminBypass = Yes; return f }(),
		"not read":  healthy(),
		"not required": func() Facts {
			f := healthy()
			f.Require, f.AdminBypass = RequireReady, No
			return f
		}(),
	} {
		for _, r := range Rows(g) {
			if r.Key == KeyAdminBypass {
				t.Errorf("%s: row shown", name)
			}
		}
	}
}

// #1778: the reviewer agents row is unknown when the rules can't be read,
// absent when no rule needs more than 1 reviewer agent, a problem when one
// needs 2 or more and only Mergepace's own starts can approve, and done
// when another reviewer can.
func TestReviewersRow(t *testing.T) {
	t.Parallel()
	if r, ok := ReviewersRow(Reviewers{}); !ok || r.State != Unknown || r.Key != KeyReviewers || r.Title != "Your merge rules can get their reviewer agents" {
		t.Errorf("not read: %+v %v", r, ok)
	}
	if r, ok := ReviewersRow(Reviewers{Read: true, Most: 1}); ok {
		t.Errorf("1 reviewer agent: %+v", r)
	}
	r, ok := ReviewersRow(Reviewers{Read: true, Most: 3})
	if !ok || r.State != Problem || r.Problem != "reviewers_starts_one" ||
		r.Title != "A merge rule needs 3 reviewer agents, but Mergepace's own starts count as one" ||
		!strings.Contains(r.Detail, "Pick another account for a reviewer on the Agents tab") || strings.Contains(r.Detail, "yourself") ||
		!strings.Contains(r.Detail, "lower the rule to 1 reviewer agent on the Merging page") {
		t.Errorf("3, no other reviewer: %+v %v", r, ok)
	}
	if r, ok := ReviewersRow(Reviewers{Read: true, Most: 2, Other: true}); !ok || r.State != Done || !strings.Contains(r.Detail, "needs 2 reviewer agents") {
		t.Errorf("2, another reviewer: %+v %v", r, ok)
	}
	// #2171: the done row names what counted (By) by itself.
	for by, want := range map[string]string{
		ReviewersByTrusted: say("reviewers.detail.trusted", "{n}", "2"),
		ReviewersByKey:     say("reviewers.detail.key", "{n}", "2"),
		"":                 say("reviewers.detail", "{n}", "2"),
		"other":            say("reviewers.detail", "{n}", "2"),
	} {
		if r, ok := ReviewersRow(Reviewers{Read: true, Most: 2, Other: true, By: by}); !ok || r.State != Done || r.Detail != want {
			t.Errorf("by %q: detail %q, want %q", by, r.Detail, want)
		}
	}
	if r, _ := ReviewersRow(Reviewers{Read: true, Most: 2, Other: true, By: ReviewersByKey}); !strings.Contains(r.Detail, "a second reviewer account") {
		t.Errorf("by key: %q doesn't name the key", r.Detail)
	}
	if r, _ := ReviewersRow(Reviewers{Read: true, Most: 2, By: ReviewersByKey}); r.State != Problem {
		t.Errorf("By without Other: %+v, want the problem row", r)
	}
}

// #2340: the task label row carries the question label's fact for the
// Rules page: not checked, there, missing, couldn't be read (never there),
// and the task label's own answer when they are the same label.
func TestQuestionLabelOnTaskRow(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name     string
		question string
		exists   Check
		wantQ    string
		want     Check
	}{
		{"not checked", "", Yes, "", NotRead},
		{"there", "needs-answer", Yes, "needs-answer", Yes},
		{"missing", " needs-answer ", No, "needs-answer", No},
		{"couldn't be read", "needs-answer", NotRead, "needs-answer", NotRead},
		{"same as the task label", "Agent-Ready", NotRead, "Agent-Ready", Yes},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.QuestionLabel, f.QuestionExists = c.question, c.exists
			r := row(t, f, KeyTaskLabel)
			if r.Question != c.wantQ || r.QuestionExists != c.want {
				t.Errorf("question %q %v, want %q %v", r.Question, r.QuestionExists, c.wantQ, c.want)
			}
			if r.State != Done {
				t.Errorf("task label row %s: the question label doesn't change it", r.State)
			}
			for _, o := range Rows(f) {
				if o.Key != KeyTaskLabel && (o.Question != "" || o.QuestionExists != NotRead) {
					t.Errorf("%s row carries the question label", o.Key)
				}
			}
		})
	}
}

// #2367: the task label row names the label it checked, in every state,
// so a reader can tell an answer about a renamed label; no other row does.
func TestTaskLabelRowNamesItsLabel(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		set  func(*Facts)
	}{
		{"done", func(*Facts) {}},
		{"missing", func(f *Facts) { f.LabelExists, f.Labelled = No, Count(0) }},
		{"no issues", func(f *Facts) { f.Labelled = Count(0) }},
		{"not known", func(f *Facts) { f.LabelExists, f.Labelled = NotRead, Count(0) }},
		{"unknown", func(f *Facts) { f.Labelled = Num{} }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.TaskLabel = " ready "
			c.set(&f)
			if r := row(t, f, KeyTaskLabel); r.Label != "ready" {
				t.Errorf("label %q, want %q", r.Label, "ready")
			}
			for _, o := range Rows(f) {
				if o.Key != KeyTaskLabel && o.Label != "" {
					t.Errorf("%s row names a label", o.Key)
				}
			}
		})
	}
}

// The usage row is done at 90% of the last 20 runs reported and a problem
// below it; snapshots matter only once a budget is set; it is unknown
// without the input (the zero Facts).
func TestUsageRow(t *testing.T) {
	cases := []struct {
		name    string
		u       UsageFacts
		state   State
		problem string
		detail  string
	}{
		{"18 of 20 is done", usageRuns(20, 18, 0, false), Done, "", "18 of 20 runs in the last 7 days reported how much they used. Last run reported: yes (4 minutes ago)."},
		{"17 of 20 is a problem", usageRuns(20, 17, 0, false), Problem, "usage_missing",
			"Mergepace doesn't know how much 3 of 20 runs in the last 7 days used. Last run reported: yes (4 minutes ago). Set up the usage report for each agent."},
		{"8 of 20 not known", usageRuns(20, 12, 0, false), Problem, "usage_missing",
			"Mergepace doesn't know how much 8 of 20 runs in the last 7 days used. Last run reported: yes (4 minutes ago). Set up the usage report for each agent."},
		{"no budget: snapshots not needed", usageRuns(20, 20, 0, false), Done, "", "20 of 20 runs in the last 7 days reported how much they used. Last run reported: yes (4 minutes ago)."},
		{"budget, snapshots come", usageRuns(20, 20, 18, true), Done, "",
			"18 of 20 runs in the last 7 days reported how much they used, and sent it before each Mergepace call. Last run reported: yes (4 minutes ago)."},
		{"budget, reports but no snapshots", usageRuns(20, 20, 0, true), Problem, "usage_no_snapshots",
			"A usage budget is set, but 20 of 20 runs in the last 7 days didn't report how much they used before each Mergepace call, so Mergepace can't stop them at the budget. Last run reported: yes (4 minutes ago). Set up the usage report for each agent."},
		{"budget, too few snapshots", usageRuns(20, 20, 17, true), Problem, "usage_no_snapshots",
			"A usage budget is set, but 3 of 20 runs in the last 7 days didn't report how much they used before each Mergepace call, so Mergepace can't stop them at the budget. Last run reported: yes (4 minutes ago). Set up the usage report for each agent."},
		{"budget, reports missing comes first", usageRuns(20, 10, 10, true), Problem, "usage_missing",
			"Mergepace doesn't know how much 10 of 20 runs in the last 7 days used. Last run reported: yes (4 minutes ago). Set up the usage report for each agent."},
		{"4 of 5 is 80%", usageRuns(5, 4, 0, false), Problem, "usage_missing",
			"Mergepace doesn't know how much 1 of 5 runs in the last 7 days used. Last run reported: yes (4 minutes ago). Set up the usage report for each agent."},
		{"no runs yet", usageRuns(0, 0, 0, false), Problem, "usage_none",
			"No run has reported how much it used yet. Set up the usage report for each agent."},
		{"not read", UsageFacts{}, Unknown, "", "Mergepace couldn't check this just now."},
	}
	for _, c := range cases {
		f := healthy()
		f.Usage = c.u
		r := row(t, f, KeyUsageReport)
		if r.State != c.state || r.Problem != c.problem || r.Detail != c.detail {
			t.Errorf("%s: got %s %q %q\nwant %s %q %q", c.name, r.State, r.Problem, r.Detail, c.state, c.problem, c.detail)
		}
	}

	// The newest run didn't report: the row says so with when.
	u := usageRuns(20, 20, 0, false)
	u.Last = &LastRun{Reported: false, Ago: 3 * time.Hour}
	if r := UsageRow(u); !strings.Contains(r.Detail, "Last run reported: no (3 hours ago).") {
		t.Errorf("last run: %q", r.Detail)
	}
	// Facts that were never filled in are unknown, not done.
	if r := UsageRow(UsageFacts{Cover: usageRuns(20, 20, 20, true).Cover}); r.State != Unknown {
		t.Errorf("runs without Read: %s", r.State)
	}
}

func TestProxyRow(t *testing.T) {
	t.Parallel()
	if _, ok := ProxyRow(Facts{}); ok {
		t.Error("no proxy header seen shows a row")
	}
	r, ok := ProxyRow(Facts{ProxyHeader: "X-Forwarded-For"})
	if !ok || r.Key != KeyProxy || r.State != Problem {
		t.Fatalf("row = %+v, %v", r, ok)
	}
	if !strings.Contains(r.Detail, "Set MERGEPACE_CLIENT_IP_HEADER to X-Forwarded-For") {
		t.Errorf("detail = %q", r.Detail)
	}
}

// #1753: a template that adds the task, urgent or question label gets its
// row, naming the template and the fix; none does when no template adds
// them; templates that couldn't be read are unknown, never "nothing to fix".
func TestTemplateRows(t *testing.T) {
	t.Parallel()

	l := TemplateLabels{Task: "agent-ready", Urgent: "agent-urgent", Question: "needs-answer"}
	bug := Template{Name: "Bug report", File: ".github/ISSUE_TEMPLATE/bug.md", Labels: []string{"bug", "Agent-Ready"}}
	idea := Template{Name: "Idea", File: ".github/ISSUE_TEMPLATE/idea.yml", Labels: []string{"agent-urgent", "needs-answer"}}
	plain := Template{Name: "Question", File: ".github/ISSUE_TEMPLATE/q.yml", Labels: []string{"question"}}

	if rows := TemplateRows([]Template{plain}, true, "main", l); len(rows) != 0 {
		t.Fatalf("no agent label: %+v", rows)
	}
	if rows := TemplateRows(nil, true, "main", l); len(rows) != 0 {
		t.Fatalf("no templates: %+v", rows)
	}
	// Labels that aren't set aren't checked: an empty urgent label
	// matches no template label.
	if rows := TemplateRows([]Template{{Name: "x", Labels: []string{"", " "}}}, true, "main", TemplateLabels{Task: "agent-ready"}); len(rows) != 0 {
		t.Fatalf("empty labels: %+v", rows)
	}

	rows := TemplateRows([]Template{bug, plain}, true, "main", l)
	if len(rows) != 1 || rows[0].Key != KeyTemplateTask || rows[0].State != Problem ||
		rows[0].Title != `Your issue template "Bug report" adds the Agent-Ready label` ||
		rows[0].Detail != "Issues from people without write access don't become tasks this way. Remove the label from the template." ||
		rows[0].File != bug.File || rows[0].Branch != "main" {
		t.Fatalf("task label: %+v", rows)
	}

	rows = TemplateRows([]Template{bug, idea}, true, "trunk", l)
	if len(rows) != 2 {
		t.Fatalf("both: %+v", rows)
	}
	if r := rows[0]; r.Key != KeyTemplateTask || r.Title != `Your issue templates "Bug report" and "Idea" add the Agent-Ready and agent-urgent labels` ||
		!strings.HasSuffix(r.Detail, "Remove the labels from the templates.") || r.File != bug.File {
		t.Errorf("task and urgent: %+v", r)
	}
	if r := rows[1]; r.Key != KeyTemplateQuestion || r.State != Problem || r.Title != `Your issue template "Idea" adds the needs-answer label` ||
		r.Detail != "It holds every new issue back until someone answers. Remove the label from the template." || r.File != idea.File || r.Branch != "trunk" {
		t.Errorf("question: %+v", r)
	}

	many := []Template{}
	for _, n := range []string{"A", "B", "C", "D", "E"} {
		many = append(many, Template{Name: n, File: n + ".md", Labels: []string{"needs-answer"}})
	}
	if rows := TemplateRows(many, true, "main", l); len(rows) != 1 ||
		rows[0].Title != `Your issue templates "A", "B", "C" and 2 more add the needs-answer label` ||
		!strings.HasPrefix(rows[0].Detail, "They hold") {
		t.Errorf("many: %+v", rows)
	}

	rows = TemplateRows([]Template{bug}, false, "main", l)
	if len(rows) != 1 || rows[0].Key != KeyTemplates || rows[0].State != Unknown || rows[0].Hint == "" || rows[0].Title == "" {
		t.Fatalf("not read: %+v", rows)
	}
}

func TestDeployWorkflowRow(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		file      string
		has       Check
		wantRow   bool
		wantState State
	}{
		{"none named", "", NotRead, false, ""},
		{"none named, file answer ignored", "", No, false, ""},
		{"file is there", "deploy.yml", Yes, false, ""},
		{"file is missing", "missing.yml", No, true, Problem},
		{"couldn't be checked", "deploy.yml", NotRead, true, Unknown},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := healthy()
			f.DeployWorkflow, f.DeployWorkflowFile = c.file, c.has
			var got *Row
			for _, r := range Rows(f) {
				if r.Key == KeyDeployWorkflow {
					got = &r
				}
			}
			if (got != nil) != c.wantRow {
				t.Fatalf("row present %v, want %v", got != nil, c.wantRow)
			}
			if got == nil {
				return
			}
			if got.State != c.wantState {
				t.Errorf("state %q, want %q", got.State, c.wantState)
			}
			if c.wantState == Problem {
				for _, want := range []string{"missing.yml", "doesn't have", "Deploy alerts are off", ".github/workflows/"} {
					if !strings.Contains(got.Detail+got.Title, want) {
						t.Errorf("row %q / %q lacks %q", got.Title, got.Detail, want)
					}
				}
			}
			if c.wantState == Unknown && got.Hint == "" {
				t.Error("an unknown row says nothing about what to do")
			}
		})
	}
}
