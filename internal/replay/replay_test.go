package replay

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

var t0 = time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC)

func at(h float64) time.Time { return t0.Add(time.Duration(h * float64(time.Hour))) }

func pr(n int, open, merged float64, branch string, files ...string) Pull {
	p := Pull{Change: codehost.Change{Number: n, Created: at(open), Head: branch}, Files: files}
	if merged > 0 {
		p.Merged, p.Closed = at(merged), at(merged)
	}
	return p
}

// run is a push run on branch that ended as conclusion: "success",
// "cancelled", "failure", "timed_out", "startup_failure" or any other word
// (a failed run of no kind replay counts).
func run(name, branch, conclusion string, start, minutes float64) codehost.Run {
	r := codehost.Run{
		Name: name, Branch: branch, Event: "push", Status: codehost.RunFinished,
		Created: at(start), Started: at(start), Updated: at(start + minutes/60),
	}
	switch conclusion {
	case "success":
		r.Result = codehost.RunPassed
	case "cancelled":
		r.Result = codehost.RunCancelled
	case "failure":
		r.Result, r.Failure = codehost.RunFailed, codehost.FailureTests
	case "timed_out":
		r.Result, r.Failure = codehost.RunFailed, codehost.FailureTimedOut
	case "startup_failure":
		r.Result, r.Failure = codehost.RunFailed, codehost.FailureStartup
	default:
		r.Result, r.Failure = codehost.RunFailed, codehost.FailureOther
	}
	return r
}

func sample() Data {
	return Data{
		Repo: "acme/app", DefaultBranch: "main", From: t0, To: at(48),
		Pulls: []Pull{
			pr(1, 0, 2, "claude/a", "api/openapi.yaml", "x.go"),
			pr(2, 1, 3, "claude/b", "api/openapi.yaml", "client/schema.gen.ts"),
			pr(3, 1.5, 20, "codex/c", "api/openapi.yaml", "client/schema.gen.ts"),
			pr(4, 2.5, 4, "claude/d", "api/openapi.yaml", "README.md"),
			pr(5, 30, 0, "claude/e", "y.go"), // still open
		},
		Runs: []codehost.Run{
			run("ci", "main", "success", 0, 10),
			run("ci", "main", "failure", 5, 10),
			run("ci", "main", "cancelled", 6, 3),
			run("ci", "main", "success", 9, 10), // red from 5 to 9h10m
			run("ci", "claude/a", "cancelled", 1, 4),
			run("ci", "claude/a", "success", 1.2, 20),
			run("ci", "main", "failure", 40, 10), // still red at the end
		},
	}
}

func TestAnalyze(t *testing.T) {
	r := Analyze(sample(), config.Default(), at(48))

	if r.PullsOpened != 5 || r.PullsMerged != 4 || r.PullsOpen != 1 {
		t.Fatalf("pulls: got opened=%d merged=%d open=%d", r.PullsOpened, r.PullsMerged, r.PullsOpen)
	}
	if r.AgentPulls != 5 {
		t.Errorf("agent pulls = %d, want 5", r.AgentPulls)
	}
	if r.MaxOpenAtOnce != 3 {
		t.Errorf("max open = %d, want 3", r.MaxOpenAtOnce)
	}
	if r.MergeHoursMedian != 2 || r.MergeHoursP90 != 18.5 {
		t.Errorf("merge hours = %.1f / %.1f, want 2 / 18.5", r.MergeHoursMedian, r.MergeHoursP90)
	}
	if r.PullsWithGenerated != 2 {
		t.Errorf("generated = %d, want 2", r.PullsWithGenerated)
	}
	if len(r.HotFiles) == 0 || r.HotFiles[0].Path != "api/openapi.yaml" || r.HotFiles[0].Pulls != 4 || r.HotFiles[0].MaxOverlap != 3 {
		t.Fatalf("hot files: %+v", r.HotFiles)
	}
	if r.RunsCancelled != 2 || r.CancelledMinutes != 7 {
		t.Errorf("cancelled = %d runs, %.0f min; want 2, 7", r.RunsCancelled, r.CancelledMinutes)
	}
	if r.MainRuns != 5 || r.MainRunsCancelled != 1 {
		t.Errorf("main runs = %d (%d cancelled), want 5 (1)", r.MainRuns, r.MainRunsCancelled)
	}
	if len(r.RedMain) != 2 || r.RedMain[0].Ongoing || !r.RedMain[1].Ongoing {
		t.Fatalf("red windows: %+v", r.RedMain)
	}
	if got := r.RedMain[0].Hours(); got < 4.1 || got > 4.2 {
		t.Errorf("first red window = %.2f h, want about 4.17", got)
	}
	if r.RedMainHours != 12.2 {
		t.Errorf("red hours = %.1f, want 12.2", r.RedMainHours)
	}
	rules := map[string]bool{}
	for _, s := range r.Suggestions {
		rules[s.Rule] = true
	}
	for _, want := range []string{"pace", "ci"} {
		if !rules[want] {
			t.Errorf("missing %q suggestion in %+v", want, r.Suggestions)
		}
	}
}

func TestPullOpenedBeforeWindow(t *testing.T) {
	d := sample()
	old := pr(9, -50, 10, "claude/old", "api/openapi.yaml") // opened 50 h before the window, merged inside it
	d.Pulls = append(d.Pulls, old)
	r := Analyze(d, config.Default(), at(48))
	if r.PullsOpened != 5 {
		t.Errorf("opened = %d, want 5 (the old one wasn't opened in the window)", r.PullsOpened)
	}
	if r.PullsMerged != 5 {
		t.Errorf("merged = %d, want 5 (the old one merged in the window)", r.PullsMerged)
	}
	if r.MergeHoursP90 != 60 {
		t.Errorf("p90 merge hours = %.1f, want 60 (the slow old one counts)", r.MergeHoursP90)
	}
	if r.MaxOpenAtOnce != 4 {
		t.Errorf("max open = %d, want 4 (the old one was open at the start)", r.MaxOpenAtOnce)
	}
}

func TestTrimKeepsCharacters(t *testing.T) {
	if got := trim("éééééé", 4); got != "…ééé" {
		t.Errorf("trim = %q", got)
	}
}

func TestEmpty(t *testing.T) {
	r := Analyze(Data{DefaultBranch: "main", From: t0, To: at(24)}, config.Default(), at(24))
	if r.PullsOpened != 0 || len(r.Suggestions) != 0 || r.RedMainHours != 0 {
		t.Fatalf("empty repo should give an empty report: %+v", r)
	}
}

func TestSuggestionKindsAndActions(t *testing.T) {
	t.Parallel()

	r := Analyze(sample(), config.Default(), at(48))
	if r.RedMainHours < 1 {
		t.Fatal("the sample should have main red for over an hour")
	}
	for _, s := range r.Suggestions {
		if s.Rule == "revert" {
			t.Errorf("revert is suggested, but auto-revert isn't built: %+v", s)
		}
	}
	for _, on := range []bool{false, true} {
		shown := r.Shown(on)
		if len(shown) == 0 {
			t.Fatal("nothing shown")
		}
		for _, s := range shown {
			if s.Kind == KindAuto || s.Kind == "" {
				t.Errorf("%s: kind %q on screen", s.Rule, s.Kind)
			}
			// No suggestion without an action or "not available".
			if s.Kind == KindAsk && s.Target == TargetNone && s.Rule != "routing" {
				t.Errorf("%s: ask without an action", s.Rule)
			}
		}
	}
}

func TestResolveByRule(t *testing.T) {
	t.Parallel()

	cases := []struct {
		rule   string
		on     bool
		kind   Kind
		target Target
	}{
		{"pace", false, KindAsk, TargetHandout},
		{"pace", true, KindDone, TargetNone},
		{"ci", true, KindAsk, TargetCIDoc},
		{"routing", true, KindAsk, TargetNone},
		{"unknown", false, KindAsk, TargetNone},
	}
	for _, c := range cases {
		got := Suggestion{Rule: c.rule}.Resolve(c.on)
		if got.Kind != c.kind || got.Target != c.target {
			t.Errorf("%s (dispatcher %v) = %s/%q, want %s/%q", c.rule, c.on, got.Kind, got.Target, c.kind, c.target)
		}
	}
}

func TestShownHidesRevertInSavedReports(t *testing.T) {
	t.Parallel()

	r := &Report{Suggestions: []Suggestion{{Rule: "revert", Title: "Revert it"}, {Rule: "pace", Title: "Pace"}}}
	got := r.Shown(false)
	if len(got) != 1 || got[0].Rule != "pace" {
		t.Errorf("shown = %+v, want only pace", got)
	}
	if (*Report)(nil).Shown(false) != nil {
		t.Error("a missing report shows nothing")
	}
}

// A suggestion's kind and target come from its rule alone (kindOf): the
// rules that build suggestions set neither, and the types are stats'.
func TestSuggestionKindComesFromTheRuleOnly(t *testing.T) {
	t.Parallel()

	r := Report{
		MergeHoursMedian: 1, MergeHoursP90: 10,
		HotFiles: []HotFile{{Path: "go.mod", Pulls: 4, AvgOverlap: 3, MaxOverlap: 4}},
		Runs:     10, RunsCancelled: 5, DefaultBranch: "main",
	}
	got := suggest(r)
	if len(got) != 3 {
		t.Fatalf("got %d suggestions, want pace, routing and ci: %+v", len(got), got)
	}
	for _, s := range got {
		if s.Kind != "" || s.Target != TargetNone {
			t.Errorf("%s: suggest() set kind %q, target %q", s.Rule, s.Kind, s.Target)
		}
	}
	if KindDone != stats.KindDone || NotAvailable != stats.NotAvailable {
		t.Error("replay defines its own Kind or NotAvailable")
	}
}

func TestPaceWordsSayWhyAndMatchDoneOrToDo(t *testing.T) {
	t.Parallel()
	r := Report{MergeHoursMedian: 0.2, MergeHoursP90: 1.3, MaxOpenAtOnce: 10}
	r.Suggestions = suggest(r)
	todo := r.Shown(false)
	done := r.Shown(true)
	if len(todo) != 1 || len(done) != 1 || todo[0].Kind != KindAsk || done[0].Kind != KindDone {
		t.Fatalf("todo %+v, done %+v", todo, done)
	}
	if done[0].Title != "New agent work starts only as fast as pull requests merge" {
		t.Errorf("done title %q", done[0].Title)
	}
	if !strings.Contains(done[0].Evidence, "Starting work faster than that makes them pile up and clash.") {
		t.Errorf("evidence %q", done[0].Evidence)
	}
}

func TestWriteTextGroupsSuggestions(t *testing.T) {
	t.Parallel()
	r := Report{MergeHoursMedian: 0.2, MergeHoursP90: 1.3, MaxOpenAtOnce: 10}
	r.Suggestions = suggest(r)
	var b strings.Builder
	WriteText(&b, r)
	out := b.String()
	if !strings.Contains(out, "You can change") || strings.Contains(out, "Already on") || strings.Contains(out, "would change") {
		t.Errorf("only a to-do should show one heading:\n%s", out)
	}
}

// SameFileTimes counts each pair of agent pull requests open at the same
// time that changed a same file, once; generated files count too (a lock
// file two pull requests change clashes as well, and the files list
// counts it: #3266).
func TestSameFileTimes(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		pulls []Pull
		want  int
	}{
		{"none", nil, 0},
		{"one pull", []Pull{pr(1, 0, 5, "claude/a", "a.go")}, 0},
		{"one pair, two shared files count once", []Pull{
			pr(1, 0, 5, "claude/a", "a.go", "b.go"),
			pr(2, 1, 6, "claude/b", "a.go", "b.go"),
		}, 1},
		{"three at once share a file: three pairs", []Pull{
			pr(1, 0, 5, "claude/a", "a.go"),
			pr(2, 1, 6, "claude/b", "a.go"),
			pr(3, 2, 7, "codex/c", "a.go"),
		}, 3},
		{"generated file only", []Pull{
			pr(1, 0, 5, "claude/a", "client/schema.gen.ts"),
			pr(2, 1, 6, "claude/b", "client/schema.gen.ts"),
		}, 1},
		{"not open at the same time", []Pull{
			pr(1, 0, 2, "claude/a", "a.go"),
			pr(2, 3, 6, "claude/b", "a.go"),
		}, 0},
		{"different files", []Pull{
			pr(1, 0, 5, "claude/a", "a.go"),
			pr(2, 1, 6, "claude/b", "b.go"),
		}, 0},
		{"not an agent's pull request", []Pull{
			pr(1, 0, 5, "claude/a", "a.go"),
			pr(2, 1, 6, "fix-typo", "a.go"),
		}, 0},
	}
	for _, c := range cases {
		r := Analyze(Data{Repo: "o/r", DefaultBranch: "main", From: t0, To: at(48), Pulls: c.pulls}, config.Default(), at(48))
		if r.SameFileTimes != c.want {
			t.Errorf("%s: got %d, want %d", c.name, r.SameFileTimes, c.want)
		}
	}
}

// The files list and the same-file count are one count (#3266): a file is
// listed only when it is in a pair the count counts, so the list never
// shows files while the count says 0.
func TestHotFilesFromTheSameCount(t *testing.T) {
	t.Parallel()
	five := func(branch func(i int) string, end func(i int) float64) []Pull {
		var ps []Pull
		for i := range 5 {
			ps = append(ps, pr(i+1, float64(i), end(i), branch(i), "api/openapi.yaml"))
		}
		return ps
	}
	agent := func(i int) string { return fmt.Sprintf("claude/%d", i) }
	person := func(i int) string { return fmt.Sprintf("fix-%d", i) }
	together := func(int) float64 { return 20 }
	apart := func(i int) float64 { return float64(i) + 0.5 }
	cases := []struct {
		name   string
		pulls  []Pull
		hot    []string
		listed bool
		same   int
	}{
		{"five agent pull requests at once", five(agent, together), nil, true, 10},
		{"five people's pull requests at once: neither counts them", five(person, together), nil, false, 0},
		{"configured hot file, never open at once: not listed", five(agent, apart), []string{"api/*"}, false, 0},
		{"configured hot file, two at once: listed", []Pull{
			pr(1, 0, 5, "claude/a", "api/openapi.yaml"),
			pr(2, 1, 6, "claude/b", "api/openapi.yaml"),
		}, []string{"api/*"}, true, 1},
		{"one agent's and people's at once: neither counts them", []Pull{
			pr(1, 0, 20, "claude/a", "api/openapi.yaml"),
			pr(2, 1, 20, "fix-a", "api/openapi.yaml"),
			pr(3, 2, 20, "fix-b", "api/openapi.yaml"),
			pr(4, 3, 20, "fix-c", "api/openapi.yaml"),
		}, nil, false, 0},
	}
	for _, c := range cases {
		cfg := config.Default()
		cfg.HotFiles = c.hot
		r := Analyze(Data{Repo: "o/r", DefaultBranch: "main", From: t0, To: at(48), Pulls: c.pulls}, cfg, at(48))
		if listed := len(r.HotFiles) > 0; listed != c.listed || r.SameFileTimes != c.same {
			t.Errorf("%s: listed %v (%+v), same-file times %d; want listed %v, %d", c.name, listed, r.HotFiles, r.SameFileTimes, c.listed, c.same)
		}
		if len(r.HotFiles) > 0 && r.SameFileTimes == 0 {
			t.Errorf("%s: the list shows files while the count is 0", c.name)
		}
	}
}

// redBeforeAndAfterMerge is a history where main went red before any merge
// (1 h to 3 h, no merge: not the page's measure), pull request 10 merged
// at 4 h and broke it (4.5 h to 7 h, two workflows overlapping: shared time
// counts once), and pull request 11 merged while main was already red (it
// didn't break main).
func redBeforeAndAfterMerge() Data {
	return Data{
		Repo: "acme/app", DefaultBranch: "main", From: t0, To: at(12),
		Pulls: []Pull{
			pr(10, 3.5, 4, "claude/a", "a.go"),
			pr(11, 4.6, 5.5, "claude/b", "b.go"),
		},
		Runs: []codehost.Run{
			run("ci", "main", "success", 0, 0),
			run("ci", "main", "failure", 1, 10),
			run("ci", "main", "success", 3, 0),
			run("ci", "main", "failure", 4.5, 10),
			run("lint", "main", "failure", 5, 5),
			run("ci", "main", "failure", 5.6, 10),
			run("ci", "main", "success", 6.5, 0),
			run("lint", "main", "success", 7, 0),
		},
	}
}

// default_branch_failing_hours is the Report page's "main's tests failed"
// (stats.MainTotals.Failing), worked out the same way from the events
// Mergepace records for that history; red_default_branch_hours stays all
// the time main was red, each workflow added up.
func TestFailingHoursMatchesThePage(t *testing.T) {
	t.Parallel()
	r := Analyze(redBeforeAndAfterMerge(), config.Default(), at(12))
	if r.RedMainHours != 6 {
		t.Errorf("red_default_branch_hours = %.2f, want 6 (2 + 2 + 2, unchanged)", r.RedMainHours)
	}
	if r.FailingHours != 2.5 {
		t.Errorf("default_branch_failing_hours = %.2f, want 2.5 (4.5 h to 7 h)", r.FailingHours)
	}
	// What Mergepace records for the same history, and what the page says.
	evs := []stats.Event{
		{Event: events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c1", At: at(1)}, ID: 1},
		{Event: events.Event{Repo: "acme/app", Kind: events.MainGreen, Detail: "c2", At: at(3)}, ID: 2},
		{Event: events.Event{Repo: "acme/app", Kind: events.MainRed, PR: 10, Detail: "c3", At: at(4.5)}, ID: 3},
		{Event: events.Event{Repo: "acme/app", Kind: events.MainGreen, Detail: "c5", At: at(7)}, ID: 4},
	}
	page := stats.MainTotalsOf(stats.AddBreaks(nil, evs, at(12))).Failing()
	if got := stats.Duration(time.Duration(r.FailingHours * float64(time.Hour))); got != page {
		t.Errorf("report.json says %q, the page says %q", got, page)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"default_branch_failing_hours":2.5`) || !strings.Contains(string(b), `"red_default_branch_hours":6`) {
		t.Errorf("report.json: %s", b)
	}
}

// A failing run counts as a merge breaking main only when a pull request
// merged after the previous run on main and by the time it started.
func TestFailingHoursNeedsTheMergeThatBrokeMain(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		pulls []Pull
		runs  []codehost.Run
		want  float64
	}{
		{"no merge", nil, []codehost.Run{
			run("ci", "main", "failure", 1, 10),
			run("ci", "main", "success", 3, 0),
		}, 0},
		{"merge already tested by a passing run", []Pull{pr(1, 0, 0.5, "claude/a", "a.go")}, []codehost.Run{
			run("ci", "main", "success", 0.5, 0),
			run("ci", "main", "failure", 1, 10),
			run("ci", "main", "success", 3, 0),
		}, 0},
		{"merge after the run started", []Pull{pr(1, 0, 1.5, "claude/a", "a.go")}, []codehost.Run{
			run("ci", "main", "failure", 1, 10),
			run("ci", "main", "success", 3, 0),
		}, 0},
		{"merge that broke main, still red", []Pull{pr(1, 0, 1, "claude/a", "a.go")}, []codehost.Run{
			run("ci", "main", "success", 0, 0),
			run("ci", "main", "failure", 1, 10),
		}, 11},
	}
	for _, c := range cases {
		d := Data{Repo: "acme/app", DefaultBranch: "main", From: t0, To: at(12), Pulls: c.pulls, Runs: c.runs}
		if got := Analyze(d, config.Default(), at(12)).FailingHours; got != c.want {
			t.Errorf("%s: failing hours = %.2f, want %.2f", c.name, got, c.want)
		}
	}
}

func TestTestedMergeByMergeCommit(t *testing.T) {
	t.Parallel()
	opening := run("ci", "main", "failure", 5, 10)
	opening.SHA = "bbb"
	prev := run("ci", "main", "success", 0, 10)
	prev.SHA = "aaa"
	w := Window{Workflow: "ci", From: opening.Created, To: at(9)}
	build := func(sha string) Data {
		p := pr(1, 1, 4.5, "claude/a")
		p.MergeSHA = sha
		return Data{DefaultBranch: "main", From: t0, To: at(48), Pulls: []Pull{p}, Runs: []codehost.Run{prev, opening}}
	}
	if testedMerge(w, build("BBB")) != true {
		t.Error("a merge whose commit the run tested should count")
	}
	if testedMerge(w, build("ccc")) {
		t.Error("a merge in the same window with another commit must not count")
	}
	if !testedMerge(w, build("")) {
		t.Error("an unknown merge commit should fall back to the time match")
	}
}

// A run the host calls failed for no kind replay counts (skipped, neutral,
// action required) is neither failed nor passed: it opens no red window and
// isn't counted as a failure.
func TestOtherFailureKindIsNotCounted(t *testing.T) {
	t.Parallel()
	runs := []codehost.Run{run("ci", "main", "success", 0, 10), run("ci", "main", "skipped", 5, 1)}
	d := Data{DefaultBranch: "main", From: t0, To: at(48), Runs: runs}
	r := Analyze(d, config.Default(), at(48))
	if r.RunsFailed != 0 || len(r.RedMain) != 0 {
		t.Errorf("failed = %d, red windows = %v; want none", r.RunsFailed, r.RedMain)
	}
	for _, c := range []string{"failure", "timed_out", "startup_failure"} {
		d.Runs = []codehost.Run{run("ci", "main", c, 5, 1)}
		if r := Analyze(d, config.Default(), at(48)); r.RunsFailed != 1 || len(r.RedMain) != 1 {
			t.Errorf("%s: failed = %d, red windows = %d; want 1 and 1", c, r.RunsFailed, len(r.RedMain))
		}
	}
}
