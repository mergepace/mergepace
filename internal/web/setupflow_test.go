package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// flowStepTitles are Setup's 9 steps, in order (#3356).
var flowStepTitles = []string{"Connect a repository", "Turn tasks on", "Who works here", "Connect your agents",
	"Write a first task", "What Mergepace does", "Who may merge", "Usage reports", "A second reviewer account"}

func flowOf(rows []setupcheck.Row, fill bool) setupData {
	d := setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true}, nil)
	d.Repo = "acme/app"
	d.setFlow(nil, fill)
	return d
}

func primaries(st setupStep) (n int) {
	if st.Row != nil {
		for _, l := range st.Row.Links {
			if l.Primary {
				n++
			}
		}
	}
	for _, l := range st.Links {
		if l.Primary {
			n++
		}
	}
	return n
}

// Each step's state comes from its check: done only when the check says
// so; a problem, an unread fact and a check that isn't there yet are all
// to do (nothing fails open).
func TestSetupFlowStates(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		row  *setupcheck.Row
		step int // index in the 9 steps
		done bool
	}{
		{"installed done", &setupcheck.Row{Key: setupcheck.KeyInstalled, State: setupcheck.Done}, 0, true},
		{"installed problem", &setupcheck.Row{Key: setupcheck.KeyInstalled, State: setupcheck.Problem}, 0, false},
		{"installed unknown", &setupcheck.Row{Key: setupcheck.KeyInstalled, State: setupcheck.Unknown}, 0, false},
		{"installed not read yet", nil, 0, false},
		{"label unknown", &setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Unknown}, 1, false},
		{"label done", &setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done}, 1, true},
		{"required unknown", &setupcheck.Row{Key: setupcheck.KeyRequired, State: setupcheck.Unknown}, 6, false},
		{"required done", &setupcheck.Row{Key: setupcheck.KeyRequired, State: setupcheck.Done}, 6, true},
		{"agent connected", &setupcheck.Row{Key: setupcheck.KeyAgent, State: setupcheck.Done}, 3, true},
		{"agent problem", &setupcheck.Row{Key: setupcheck.KeyAgent, State: setupcheck.Problem}, 3, false},
		{"usage optional", &setupcheck.Row{Key: setupcheck.KeyUsageReport, State: setupcheck.Optional}, 7, false},
		{"usage done", &setupcheck.Row{Key: setupcheck.KeyUsageReport, State: setupcheck.Done}, 7, true},
		{"reviewers problem", &setupcheck.Row{Key: setupcheck.KeyReviewers, State: setupcheck.Problem}, 8, false},
		{"reviewers unknown", &setupcheck.Row{Key: setupcheck.KeyReviewers, State: setupcheck.Unknown}, 8, false},
		{"reviewers not needed", nil, 8, true},
		{"takes tasks done", &setupcheck.Row{Key: keyAgentsTakeTasks, State: setupcheck.Done}, 5, true},
		{"takes tasks problem", &setupcheck.Row{Key: keyAgentsTakeTasks, State: setupcheck.Problem}, 5, false},
		{"takes tasks not read", nil, 5, false},
		{"no check for who works here", nil, 2, false},
		{"no check for a first task", nil, 4, false},
	}
	for _, c := range cases {
		var rows []setupcheck.Row
		if c.row != nil {
			rows = []setupcheck.Row{*c.row}
		}
		d := flowOf(rows, true)
		if len(d.Flow) != 9 {
			t.Fatalf("%s: %d steps", c.name, len(d.Flow))
		}
		for i, st := range d.Flow {
			if st.Title != flowStepTitles[i] || st.N != i+1 {
				t.Fatalf("%s: step %d is %d. %q", c.name, i, st.N, st.Title)
			}
		}
		if got := d.Flow[c.step].Done; got != c.done {
			t.Errorf("%s: step %q done = %v, want %v", c.name, d.Flow[c.step].Title, got, c.done)
		}
	}
}

// The next required step not done holds the one filled button; optional
// steps are marked and never hold it.
func TestSetupFlowFilledButton(t *testing.T) {
	t.Parallel()

	rows := []setupcheck.Row{
		{Key: setupcheck.KeyInstalled, State: setupcheck.Done},
		{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done},
		{Key: setupcheck.KeyUsageReport, State: setupcheck.Optional},
	}
	d := flowOf(rows, true)
	total, at := 0, -1
	for i, st := range d.Flow {
		total += primaries(st)
		if primaries(st) > 0 {
			at = i
		}
		if st.Optional != (i == 7 || i == 8) {
			t.Errorf("step %d optional = %v", i+1, st.Optional)
		}
	}
	if total != 1 || at != 2 {
		t.Fatalf("%d filled buttons, on step %d; want one, on step 3 (who works here)", total, at+1)
	}
	// Everything required done: optional steps still hold none.
	rows = append(rows,
		setupcheck.Row{Key: setupcheck.KeyRequired, State: setupcheck.Done},
		setupcheck.Row{Key: setupcheck.KeyAgent, State: setupcheck.Done},
		setupcheck.Row{Key: keyAgentsTakeTasks, State: setupcheck.Done})
	d = flowOf(rows, true)
	for i, st := range d.Flow {
		if i != 2 && i != 4 {
			continue
		}
		if primaries(st) != 1 {
			// 3 and 5 have no check here: the first run isn't known, so they are to do.
			t.Errorf("step %d: %d filled buttons", i+1, primaries(st))
		}
		break
	}
	// With the first run holding the filled button, the steps hold none.
	d = flowOf(rows, false)
	for i, st := range d.Flow {
		if primaries(st) != 0 && (st.Row == nil || len(st.Row.Links) == 0) {
			t.Errorf("step %d holds a filled button while the first run does", i+1)
		}
	}
}

// The page shows the 9 steps in order, each with its state in a symbol and
// a word, "Optional" on the two optional ones, the filled button on the
// next step, and the checks that aren't a step folded below.
func TestSetupFlowPage(t *testing.T) {
	t.Parallel()

	tests := row(setupcheck.KeyTests, setupcheck.Problem, "Run your tests on pull requests")
	tests.Problem = "no_tests"
	f := &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		{Key: setupcheck.KeyTaskLabel, State: setupcheck.Unknown, Title: "Tasks have a label", Detail: "Couldn't be read."},
		tests,
	}}
	body := setupBody(t, f, "admin")
	parts := []string{`id="setup-flow"`}
	// Step 1 is done, and step 6 ("What Mergepace does") isn't shown; the
	// rest are in order, who may merge after the steps about agents.
	for _, at := range []struct{ n, title string }{{"2", "Turn tasks on"}, {"3", "Who works here"}, {"4", "Connect your agents"},
		{"5", "Write a first task"}, {"7", "Who may merge"}, {"8", "Usage reports"}} {
		parts = append(parts, `id="setup-step-`+at.n+`"`, at.title)
	}
	// The tests; that only the starter rules apply is an optional line.
	parts = append(parts, "Other checks · 1 to look at", "Run your tests on pull requests", starterRow)
	inOrder(t, body, parts...)
	if n := strings.Count(body, `class="ui-pill">Optional</span>`); n != 1 {
		t.Errorf("%d steps say Optional, want 1", n)
	}
	// Step 1 is done, so it is with what is done; step 2's check couldn't be
	// read, so it is neither done nor to do.
	if strings.Contains(body, `id="setup-step-1"`) || !strings.Contains(between(body, `id="done"`, `</section>`), "Mergepace is installed") {
		t.Error("the done step didn't leave the list for what is done")
	}
	two := between(body, `id="setup-step-2"`, `id="setup-step-3"`)
	if !strings.Contains(two, ">Checking…<") || strings.Contains(two, "✓ Done") {
		t.Errorf("an unread check is shown as done:\n%s", two)
	}
	// No step is waiting on a button here (the label's card has none for
	// an unread check): the filled button, if any, is in step 3 or later
	// and there is at most one.
	if n := strings.Count(body, "button primary") + strings.Count(body, `class="primary"`); n > 1 {
		t.Errorf("%d filled buttons", n)
	}
	if strings.Contains(two, "button primary") {
		t.Errorf("a done or unread step holds the filled button")
	}
	if !strings.Contains(body, " of 7 needed steps done · 3 still being read") { // one count: needed steps, then the optional ones (#5644)
		t.Errorf("no count of steps done\n%s", body)
	}
}

// between is the part of s from the first of from to the first of to
// after it.
func between(s, from, to string) string {
	i := strings.Index(s, from)
	if i < 0 {
		return ""
	}
	s = s[i:]
	if j := strings.Index(s[len(from):], to); j >= 0 {
		return s[:len(from)+j]
	}
	return s
}

// The steps come from the checks Setup already makes: showing them adds
// no read of the code host.
func TestSetupFlowAddsNoCodeHostReads(t *testing.T) {
	t.Parallel()

	view := func(rows []setupcheck.Row) []string {
		var mu sync.Mutex
		seen := map[string]bool{}
		gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen[r.Method+" "+r.URL.Path] = true
			mu.Unlock()
			_, _ = io.WriteString(w, `{}`)
		}))
		defer gh.Close()
		site, app := connectorApp(t, "admin")
		app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
		app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: rows}
		browser, _ := signIn(t, site, "good")
		if code, body := get(t, browser, site.URL+"/r/acme/app/setup?open=setup"); code != http.StatusOK || !strings.Contains(body, `id="setup-flow"`) {
			t.Fatalf("%d\n%s", code, body)
		}
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for k := range seen {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	one := view([]setupcheck.Row{row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")})
	all := view([]setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
		row(setupcheck.KeyTaskLabel, setupcheck.Done, "Tasks have a label"),
		row(setupcheck.KeyRequired, setupcheck.Problem, "Require it"),
		row(setupcheck.KeyAgent, setupcheck.Unknown, "An agent"),
		row(setupcheck.KeyUsageReport, setupcheck.Optional, "Usage"),
		row(setupcheck.KeyTests, setupcheck.Problem, "Tests"),
	})
	for _, p := range all {
		found := false
		for _, q := range one {
			found = found || p == q
		}
		if !found {
			t.Errorf("more steps made a new code host read: %s (before: %v)", p, one)
		}
	}
}

// #3747: an active repository's steps 4 and 6 are done by what happened
// there, and "Who may merge" blocked by the plan is a note, never a tick.
func TestSetupFlowActiveRepoAndPlanNote(t *testing.T) {
	t.Parallel()
	step := func(d setupData, title string) setupStep {
		for _, st := range d.Flow {
			if st.Title == title {
				return st
			}
		}
		t.Fatalf("no step %q", title)
		return setupStep{}
	}
	mk := func(worked, team bool, rows ...setupcheck.Row) setupData {
		d := setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true}, nil)
		d.Repo, d.Worked, d.Team = "acme/app", worked, team
		d.setFlow(nil, false)
		return d
	}
	if d := mk(false, false); step(d, "Who works here").Done || step(d, "Write a first task").Done {
		t.Error("nothing happened, yet steps 4 and 6 are done")
	}
	if d := mk(false, true); !step(d, "Who works here").Done || step(d, "Write a first task").Done {
		t.Error("agents started: only step 4 is done")
	}
	if d := mk(true, true); !step(d, "Who works here").Done || !step(d, "Write a first task").Done {
		t.Error("a task was handed out: steps 4 and 6 are done")
	}
	plan := setupcheck.Row{Key: putOffRequired, State: setupcheck.Problem, Problem: string(setupcheck.RequirePlan), Title: "Require", NoteTitle: "Your plan doesn't allow it", NoteDetail: "Upgrade."}
	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{plan}, setupCan{Edit: true}, nil)
	d.Repo, d.MergeSaved = "acme/app", true
	d.setFlow(nil, false)
	if st := step(d, "Who may merge"); st.Done || !st.Note {
		t.Errorf("plan-blocked step: done %v, note %v; want a note and no tick", st.Done, st.Note)
	}
}

// #609: a repository known to run no tests can't merge anything, so running
// them is a needed step with its own button, and goes away once tests run.
// Anything not known leaves the 9 steps as they are.
func TestSetupFlowNoTestsIsAStep(t *testing.T) {
	t.Parallel()
	tests := func(st setupcheck.State, problem string) setupcheck.Row {
		return setupcheck.Row{Key: setupcheck.KeyTests, State: st, Problem: problem, Title: "Run your tests on pull requests", Detail: "None seen."}
	}
	files := func(status string) setupcheck.Row {
		return setupcheck.Row{Key: setupcheck.KeyRepoFiles, State: setupcheck.Optional, Title: "Repository files",
			Files: &setupcheck.RepoFilesFound{Kinds: []setupcheck.RepoFile{{Kind: "ci_tests", Status: status}}}}
	}
	mk := func(rows ...setupcheck.Row) setupData {
		d := setupRows("https://github.com", "acme/app", "", append(requiredDone(), rows...), setupCan{Edit: true, Starter: starterOffer{Button: true}}, nil)
		d.Repo, d.Worked, d.Team = "acme/app", true, true
		d.setFlow(nil, true)
		return d
	}
	d := mk(tests(setupcheck.Problem, "no_tests"), files(setupcheck.FileMissing))
	st := d.Flow[0]
	if len(d.Flow) != 10 || st.N != 1 || st.Title != "Run your tests on pull requests" || st.Done || st.Optional || st.Row == nil || st.Row.Title != "" {
		t.Fatalf("%d steps, the 4th is %+v; want the tests, to do", len(d.Flow), st)
	}
	if len(st.Row.Links) == 0 || st.Row.Links[0].Text != starterButton || primaries(st) != 1 {
		t.Errorf("the step's buttons are %+v, want %q filled", st.Row.Links, starterButton)
	}
	if d.AllDone() {
		t.Error("Setup is done although nothing can merge")
	}
	for _, r := range d.Todo {
		if r.Key == setupcheck.KeyTests {
			t.Error("the tests are under Other checks too")
		}
	}
	for name, rows := range map[string][]setupcheck.Row{
		"tests ran":                   {tests(setupcheck.Done, ""), files(setupcheck.FileMissing)},
		"tests ran on main":           {tests(setupcheck.Problem, "no_tests"), files(setupcheck.FilePresent)},
		"main couldn't be checked":    {tests(setupcheck.Problem, "no_tests"), files(setupcheck.FileCantCheck)},
		"pull requests weren't read":  {tests(setupcheck.Unknown, ""), files(setupcheck.FileMissing)},
		"tests stopped starting":      {tests(setupcheck.Problem, "ci_not_started"), files(setupcheck.FileMissing)},
		"files weren't looked at yet": {tests(setupcheck.Problem, "no_tests")},
	} {
		for _, st := range mk(rows...).Flow {
			if st.Title == "Run your tests on pull requests" {
				t.Errorf("%s: the tests are a step", name)
			}
		}
	}
}

func TestSetupActivity(t *testing.T) {
	t.Parallel()
	s := &Server{Events: &events.Log{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if w, tm := s.setupActivity(context.Background(), "acme/app"); w || tm {
		t.Errorf("empty repository: worked %v, team %v", w, tm)
	}
	s.RepoClaimed = func(context.Context, string) (bool, error) { return true, nil }
	if w, tm := s.setupActivity(context.Background(), "acme/app"); !w || !tm {
		t.Errorf("a saved claim: worked %v, team %v; want both", w, tm)
	}
	s.RepoClaimed = func(context.Context, string) (bool, error) { return false, errors.New("down") }
	if w, tm := s.setupActivity(context.Background(), "acme/app"); w || tm {
		t.Errorf("unreadable: worked %v, team %v; want neither", w, tm)
	}
}

// #1794: "Who may merge" is the last needed step, and is offered as the
// next thing only after a first merge; before, with no tests, it says what
// would happen.
func TestSetupFlowRequireIsLastAndOfferedAfterAMerge(t *testing.T) {
	t.Parallel()
	rows := append(requiredDone()[:0:0], setupcheck.Row{Key: setupcheck.KeyInstalled, State: setupcheck.Done},
		setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done}, setupcheck.Row{Key: setupcheck.KeyAgent, State: setupcheck.Done},
		setupcheck.Row{Key: keyAgentsTakeTasks, State: setupcheck.Done},
		setupcheck.Row{Key: setupcheck.KeyRequired, State: setupcheck.Problem, Title: "Require"})
	mk := func(merged bool) setupData {
		d := setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true}, nil)
		d.Repo, d.Worked, d.Team, d.Merged = "acme/app", true, true, merged
		d.setFlow(nil, true)
		return d
	}
	d := mk(false)
	var last setupStep
	for _, st := range d.Flow {
		if !st.Optional {
			last = st
		}
	}
	if last.ID != setupcheck.StepMerge {
		t.Fatalf("the last needed step is %q, want who may merge", last.Title)
	}
	for _, st := range d.Flow {
		if primaries(st) != 0 {
			t.Errorf("step %q holds the filled button before a first merge", st.Title)
		}
	}
	if primaries(mk(true).Flow[len(d.Flow)-3]) != 1 {
		t.Error("after a merge, the require step is not the next thing offered")
	}
	// With no tests run, the step says what would happen.
	tests := setupcheck.Row{Key: setupcheck.KeyTests, State: setupcheck.Problem, Problem: "no_tests", Title: "Run your tests"}
	files := setupcheck.Row{Key: setupcheck.KeyRepoFiles, State: setupcheck.Optional, Files: &setupcheck.RepoFilesFound{Kinds: []setupcheck.RepoFile{{Kind: "ci_tests", Status: setupcheck.FileMissing}}}}
	nd := setupRows("https://github.com", "acme/app", "", append(slices.Clone(rows), tests, files), setupCan{Edit: true}, nil)
	nd.Repo = "acme/app"
	nd.setFlow(nil, true)
	if nd.Flow[0].ID != setupcheck.StepTests || nd.Flow[0].Optional || nd.Flow[0].Done {
		t.Errorf("first step is %+v, want the tests, needed", nd.Flow[0])
	}
	for _, st := range nd.Flow {
		if st.ID == setupcheck.StepMerge && st.Warn != "No tests run here yet, so GitHub would refuse every merge, yours too." {
			t.Errorf("the require step says %q", st.Warn)
		}
	}
}

// #1794: on the path without tasks the steps about tasks and agents are
// optional, not counted and under the needed ones; tasks on brings them back.
func TestSetupFlowPathWithoutTasks(t *testing.T) {
	t.Parallel()
	rows := []setupcheck.Row{{Key: setupcheck.KeyInstalled, State: setupcheck.Done}}
	mk := func(landing bool, rows ...setupcheck.Row) setupData {
		d := setupRows("https://github.com", "acme/app", "", rows, setupCan{Edit: true}, nil)
		d.Repo, d.Landing = "acme/app", landing
		d.setFlow(nil, false)
		return d
	}
	with, without := mk(false, rows...), mk(true, rows...)
	if without.Count.Need >= with.Count.Need {
		t.Fatalf("needed steps: %d without tasks, %d with", without.Count.Need, with.Count.Need)
	}
	seenOptional := false
	for _, st := range without.Flow {
		switch st.ID {
		case setupcheck.StepTasks, setupcheck.StepWho, setupcheck.StepAgent, setupcheck.StepFirstTask:
			if !st.Optional {
				t.Errorf("step %q is needed on the path without tasks", st.Title)
			}
		}
		if st.Optional {
			seenOptional = true
		} else if seenOptional {
			t.Errorf("needed step %q stands under an optional one", st.Title)
		}
	}
	on := mk(true, append(slices.Clone(rows), setupcheck.Row{Key: setupcheck.KeyTaskLabel, State: setupcheck.Done})...)
	if on.Count.Need != with.Count.Need {
		t.Errorf("tasks on: %d needed, want %d", on.Count.Need, with.Count.Need)
	}
}

// #1794: a step still being checked keeps the filled button for itself, so no
// later button is filled and then jumps.
func TestSetupFlowNothingFilledWhileAStepIsChecked(t *testing.T) {
	t.Parallel()
	rows := []setupcheck.Row{
		{Key: setupcheck.KeyInstalled, State: setupcheck.Done},
		{Key: setupcheck.KeyTaskLabel, State: setupcheck.Unknown},
		{Key: setupcheck.KeyAgent, State: setupcheck.Problem, Title: "Connect"},
	}
	for _, st := range flowOf(rows, true).Flow {
		if primaries(st) != 0 {
			t.Errorf("step %q is filled while an earlier step is being checked", st.Title)
		}
	}
	if got := (setupStep{Unread: true}).StatePill().Text; got != "Checking…" {
		t.Errorf("pill says %q", got)
	}
}
