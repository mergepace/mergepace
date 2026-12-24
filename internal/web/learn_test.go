package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// reviewers is a trial's target of reviewers at once.
var reviewers = runner.Target{Setting: config.TrialReviewParallel}

// noHostCalls is a transport that fails the test on any call: the trial
// job reads saved facts only, never the code host.
type noHostCalls struct{ t *testing.T }

func (n noHostCalls) RoundTrip(r *http.Request) (*http.Response, error) {
	n.t.Errorf("the trial job called the code host: %s %s", r.Method, r.URL.Path)
	return nil, http.ErrHandlerTimeout
}

// newLearnSite is an apply site set to try reviewers at once from 1 to 4
// in organization acme, with no code host to call.
func newLearnSite(t *testing.T) (*applySite, learnSource) {
	t.Helper()
	x := newApplySite(t)
	x.app.Config.Suggestions.Apply = config.SuggestionsTry
	x.app.Config.Suggestions.Ranges.ReviewParallel = config.TrialRange{Fewest: 1, Most: 4}
	x.app.Config.Suggestions.TryOrgs = []string{"Acme"}
	x.app.Settings.Base = x.app.Config
	x.app.GitHub.HTTP = &http.Client{Transport: noHostCalls{t}}
	return x, learnSource{x.app}
}

// pauseAcme pauses acme/app, as a person would on its page.
func pauseAcme(x *applySite) error {
	_, _, err := x.app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.Paused = &settings.Pause{By: "octo", Since: x.now}
	})
	return err
}

func TestLearnSourceFacts(t *testing.T) {
	t.Parallel()
	x, src := newLearnSite(t)
	ctx := context.Background()
	f, err := src.Facts(ctx, "acme/app", reviewers, x.now)
	if err != nil {
		t.Fatal(err)
	}
	if f.Apply != config.SuggestionsTry || !f.Offered || !f.RangeOK || f.Range != (config.TrialRange{Fewest: 1, Most: 4}) ||
		f.LockedAbove || f.Paused || f.Saved != settings.DefaultReviewParallel || !f.ByHand.IsZero() {
		t.Fatalf("facts %+v", f)
	}
	if f, _ := src.Facts(ctx, "other/app", reviewers, x.now); f.Offered {
		t.Fatal("offered to an organization the server doesn't list")
	}
	if err := pauseAcme(x); err != nil {
		t.Fatal(err)
	}
	x.fl.set(&x.fl.org, levelsOrg, levels.ReviewParallel, levels.Entry{Value: 2, Lock: levels.Locked})
	if f, err := src.Facts(ctx, "acme/app", reviewers, x.now); err != nil || !f.Paused || !f.LockedAbove {
		t.Fatalf("paused and locked: %+v %v", f, err)
	}
	if err := src.SaveKept(ctx, "acme/app", reviewers, 3, "kept after a trial"); err == nil {
		t.Fatal("saved under a lock above")
	}
	if got := heldWritten(x.fl); len(got) != 0 {
		t.Fatalf("saved %v under a lock", got)
	}
}

func TestLearnSourceSaveKept(t *testing.T) {
	t.Parallel()
	x, src := newLearnSite(t)
	ctx := context.Background()
	if err := src.SaveKept(ctx, "acme/app", reviewers, 3, "kept after a trial: 3 reviewers at once instead of 2."); err != nil {
		t.Fatal(err)
	}
	saves := x.fl.savesMade()
	if len(saves) != 1 || !saves[0].who.IsServer() || heldWritten(x.fl)[levels.ReviewParallel] != 3 {
		t.Fatalf("saves %+v", saves)
	}
	// Mergepace's own save is no person's change: the trial isn't ended
	// by it.
	if f, err := src.Facts(ctx, "acme/app", reviewers, x.now); err != nil || !f.ByHand.IsZero() {
		t.Fatalf("by hand %v %v", f.ByHand, err)
	}
	// The same value again saves nothing.
	if err := src.SaveKept(ctx, "acme/app", reviewers, 3, "again"); err != nil || len(x.fl.savesMade()) != 1 {
		t.Fatalf("saved twice: %v, %d saves", err, len(x.fl.savesMade()))
	}
}

func TestLearnSourceDays(t *testing.T) {
	t.Parallel()
	x, src := newLearnSite(t)
	day0 := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	fs := newFakeStats()
	fs.days = []store.StatsDay{
		{Repo: "acme/app", Day: day0, Parts: map[string]store.StatsDayPart{stats.PartReviewAgent: {Seconds: 600, Starts: 2}},
			MainBreaks: 1, PRsReviewed: 3, PRsChangesAsked: 1},
		{Repo: "acme/app", Day: day0.Add(24 * time.Hour)},
	}
	fs.days = append(fs.days, store.StatsDay{Repo: "acme/app", Day: day0, Agent: "octo/builder", Merged: 2},
		store.StatsDay{Repo: "acme/app", Day: day0, Agent: "person", Account: true, Merged: 5})
	x.app.Usage = fs
	at := day0.Add(2 * time.Hour)
	x.app.Events.Add(events.Event{At: at, Repo: "acme/app", Kind: events.PRMerged, PR: 41})
	x.app.Events.Add(events.Event{At: at.Add(time.Hour), Repo: "acme/app", Kind: events.PRMerged, PR: 42})
	// Mergepace's own revert of #41 counts on #41's day; #42's, 8 days
	// after it merged, is past the 7 days and doesn't.
	x.app.Events.Add(events.Event{At: at.Add(2 * time.Hour), Repo: "acme/app", Kind: events.AutoReverted, PR: 41})
	x.app.Events.Add(events.Event{At: at.Add(8 * 24 * time.Hour), Repo: "acme/app", Kind: events.AutoReverted, PR: 42})
	days, err := src.Days(context.Background(), "acme/app", day0, day0.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(days) != 2 || !days[0].Day.Equal(day0) {
		t.Fatalf("days %+v", days)
	}
	want := days[0]
	want.Waits, want.WaitSeconds, want.FlowSeconds, want.Breaks = 2, 600, 600, 1
	want.Reviewed, want.Asked, want.Merged, want.Undone = 3, 1, 2, 1
	if days[0] != want {
		t.Fatalf("day 0 %+v, want %+v", days[0], want)
	}
	x.app.Usage = nil
	if _, err := src.Days(context.Background(), "acme/app", day0, day0); err == nil {
		t.Fatal("no stats kept, but days read")
	}
}

func TestReviewersWouldHelp(t *testing.T) {
	t.Parallel()
	if !reviewersWouldHelp(stats.Suggestion{ID: stats.SuggestReviewerWait, Kind: stats.KindDone}) {
		t.Fatal("the variant where more reviewers help")
	}
	for _, sg := range []stats.Suggestion{
		{ID: stats.SuggestReviewerWait, Kind: stats.KindAsk, Anchor: stats.AnchorBudget},
		{ID: stats.SuggestMergeWait, Kind: stats.KindDone},
	} {
		if reviewersWouldHelp(sg) {
			t.Errorf("%+v", sg)
		}
	}
}

// The other numbers and the changes Mergepace already makes are read as
// the router lays a trial over them: without one (#556).
func TestLearnSourceOtherFacts(t *testing.T) {
	t.Parallel()
	x, src := newLearnSite(t)
	ctx := context.Background()
	cfg, err := x.app.Router.SavedConfigOf("acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		tg   runner.Target
		want int
	}{
		{runner.Target{Setting: config.TrialAgents}, cfg.Pace.MaxAgents},
		{runner.Target{Setting: config.TrialMaxOpenPerFolder}, cfg.OpenPerFolder()},
		{runner.Target{Setting: runner.SettingFoldersFirst}, 1},
		{runner.Target{Setting: runner.SettingOneAtATime, Path: "web/server.go"}, 0},
	} {
		f, err := src.Facts(ctx, "acme/app", c.tg, x.now)
		if err != nil {
			t.Fatal(err)
		}
		if f.Saved != c.want || f.Apply != config.SuggestionsTry || !f.Offered {
			t.Errorf("%+v: %+v, want saved %d", c.tg, f, c.want)
		}
	}
	if f, _ := src.Facts(ctx, "acme/app", runner.Target{Setting: config.TrialAgents}, x.now); f.RangeOK {
		t.Fatal("agents tried with no range for it")
	}
	if _, err := src.Facts(ctx, "acme/app", runner.Target{Setting: "label"}, x.now); err == nil {
		t.Fatal("facts of a setting no trial changes")
	}
}

// A kept most agents at once is saved as the most of "Agents at the same
// time", with the fewest no higher.
func TestLearnSourceSaveKeptAgents(t *testing.T) {
	t.Parallel()
	x, src := newLearnSite(t)
	if err := src.SaveKept(context.Background(), "acme/app", runner.Target{Setting: config.TrialAgents}, 3, "kept after a trial"); err != nil {
		t.Fatal(err)
	}
	got, _ := heldWritten(x.fl)[levels.Agents].(levels.AgentRange)
	if got.Most != 3 || got.Fewest > 3 {
		t.Fatalf("saved %+v", heldWritten(x.fl)[levels.Agents])
	}
}

// Each Report problem maps to the trial that may help it.
func TestTrialProblemOf(t *testing.T) {
	t.Parallel()
	file := stats.Suggestion{ID: stats.SuggestFileClash, Kind: stats.KindAuto, Numbers: []stats.Number{{Label: "File", Value: "web/server.go"}}, TimeInvolved: time.Hour}
	for _, c := range []struct {
		sg   stats.Suggestion
		want runner.Target
		ok   bool
	}{
		{stats.Suggestion{ID: stats.SuggestReviewerWait, Kind: stats.KindDone}, runner.Target{Setting: config.TrialReviewParallel}, true},
		{stats.Suggestion{ID: stats.SuggestReviewerWait, Kind: stats.KindAsk}, runner.Target{}, false},
		{stats.Suggestion{ID: stats.SuggestRoomForMore, Kind: stats.KindAsk}, runner.Target{Setting: config.TrialAgents}, true},
		{stats.Suggestion{ID: stats.SuggestFolderQueue, Kind: stats.KindDone}, runner.Target{Setting: config.TrialMaxOpenPerFolder}, true},
		{stats.Suggestion{ID: stats.SuggestFolderQueue, Kind: stats.KindAuto}, runner.Target{Setting: runner.SettingFoldersFirst}, true},
		{stats.Suggestion{ID: stats.SuggestFolderQueue, Kind: stats.KindAsk}, runner.Target{}, false},
		{file, runner.Target{Setting: runner.SettingOneAtATime, Path: "web/server.go"}, true},
		{stats.Suggestion{ID: stats.SuggestWaitsOnTask, Kind: stats.KindAuto, HostLink: stats.HostTask, HostRef: "#4"}, runner.Target{}, false},
	} {
		p, ok := trialProblemOf(c.sg)
		if ok != c.ok || p.Target != c.want {
			t.Errorf("%s %s: %+v %v", c.sg.ID, c.sg.Kind, p, ok)
		}
	}
	if p, _ := trialProblemOf(file); p.Waited != time.Hour || p.Source != "report:"+stats.SuggestFileClash {
		t.Fatalf("problem %+v", p)
	}
}

// Under try, offered, the auto changes that can be switched by day are
// left to a trial, and a task handed out first says it isn't measured.
func TestTriedLeavesChangesToTrials(t *testing.T) {
	t.Parallel()
	x, _ := newLearnSite(t)
	ap := suggestApplier{s: x.app, db: func() SuggestApplyStore { return x.applied }}
	ctx := context.Background()
	folders := stats.AutoTarget{Setting: stats.TargetFoldersFirst}
	if f := ap.Facts(ctx, "acme/app", stats.Suggestion{}, folders, x.now); !f.Tried {
		t.Fatalf("facts %+v", f)
	}
	if f := ap.Facts(ctx, "other/app", stats.Suggestion{}, folders, x.now); f.Tried {
		t.Fatal("tried in an organization the server doesn't offer it to")
	}
	first := stats.Suggestion{ID: stats.SuggestWaitsOnTask, Numbers: []stats.Number{{Label: "#1", Value: "1 h"}}}
	if b := ap.because(ctx, "acme/app", first, stats.AutoTarget{Setting: stats.TargetFirst, Ref: "#4"}); !strings.Contains(b, stats.NotMeasured) {
		t.Fatalf("because %q", b)
	}
	if b := ap.because(ctx, "acme/app", first, folders); strings.Contains(b, stats.NotMeasured) {
		t.Fatalf("folders first because %q", b)
	}
}

// learnSource is a runner.LessonSource, so the trial job tries lessons:
// without it startLesson returns at once (#914).
func TestLearnSourceIsALessonSource(t *testing.T) {
	t.Parallel()
	var src runner.Source = learnSource{}
	if _, ok := src.(runner.LessonSource); !ok {
		t.Fatal("learnSource isn't a runner.LessonSource: no lesson ever starts")
	}
}

// lessonTrials is learn.Store on a database, as the server's.
type lessonTrials struct{ db *store.DB }

func (d lessonTrials) Open(ctx context.Context, repo string) (learn.Trial, bool, error) {
	r, ok, err := d.db.OpenTrial(ctx, repo)
	return r.Trial, ok, err
}

func (d lessonTrials) Start(ctx context.Context, t learn.Trial) (learn.Trial, error) {
	r, err := d.db.StartTrial(ctx, t)
	return r.Trial, err
}

func (d lessonTrials) Finish(ctx context.Context, id int64, state string, why learn.Why, now time.Time) error {
	return d.db.FinishTrial(ctx, id, state, why, now)
}

func (d lessonTrials) Results(ctx context.Context, repo string, limit int) ([]learn.Trial, error) {
	rs, err := d.db.TrialResults(ctx, repo, limit)
	out := make([]learn.Trial, len(rs))
	for i, r := range rs {
		out[i] = r.Trial
	}
	return out, err
}

func (d lessonTrials) TriedSince(ctx context.Context, repo, changeKey string, since time.Time) (bool, error) {
	return d.db.TriedSince(ctx, repo, changeKey, since)
}

// lessonRun is a text site on a database whose reviews' blocking findings
// named internal/web's Go files on pulls pull requests in the last day,
// whose saved merges changed a file there, with no code host to call; set
// changes the site before the trial job runs once, and the database is
// returned to read what it started.
func lessonRun(t *testing.T, pulls int, set func(x *applySite)) *store.DB {
	t.Helper()
	x, _ := textSite(t)
	x.app.GitHub.HTTP = &http.Client{Transport: noHostCalls{t}}
	db := sharedDB(t)
	x.app.Launch.Store, x.app.Usage = db, db
	x.app.MergedFiles = historyMerges{merges: []pathsuggest.Merge{{Number: 1, Files: []string{"internal/web/learn.go", "README.md"}}}}
	ctx := context.Background()
	for pr := 1; pr <= pulls; pr++ {
		if _, err := db.AddReviewFindings(ctx, "acme/app", pr, fmt.Sprintf("r-%d", pr), []string{"internal/web/*.go", "*.md"}, x.now.Add(-time.Hour), x.now); err != nil {
			t.Fatal(err)
		}
	}
	if set != nil {
		set(x)
	}
	r := &runner.Runner{Store: lessonTrials{db}, Source: learnSource{x.app}, Seed: func() uint64 { return 7 }}
	if _, err := r.Run(ctx, "acme/app", x.now); err != nil {
		t.Logf("run: %v", err)
	}
	return db
}

// Through the real source and the database: 3 pull requests with blocking
// findings in internal/web start one lesson for builders, from the fixed
// sentence and the folder alone; 2 don't, nor when try isn't in force or
// offered, everything is paused, or a rule for agents already says it
// (#914).
func TestLessonStartsFromSavedFindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := lessonRun(t, 3, nil)
	tr, open, err := db.OpenTrial(ctx, "acme/app")
	if err != nil || !open || !runner.IsText(tr.Trial) || tr.Role != runner.RoleBuilder || tr.Source != runner.SourceLesson+":internal/web" {
		t.Fatalf("no lesson started: %+v %v %v", tr, open, err)
	}
	var added string
	if err := json.Unmarshal(tr.New, &added); err != nil {
		t.Fatal(err)
	}
	if want := "Reviews often ask for changes in `internal/web`: run its tests before you push."; added != want {
		t.Fatalf("tried %q, want %q", added, want)
	}
	for name, c := range map[string]struct {
		pulls int
		set   func(x *applySite)
	}{
		"2 pull requests":  {2, nil},
		"try not in force": {3, notTry},
		"not offered": {3, func(x *applySite) {
			x.app.Config.Suggestions.TryOrgs = nil
			x.app.Settings.Base = x.app.Config
		}},
		"paused": {3, func(x *applySite) {
			if err := pauseAcme(x); err != nil {
				t.Error(err)
			}
		}},
		"a rule already says it": {3, func(x *applySite) {
			setOwnRules(t, x.app, agentrules.Block{Title: instructionsTitle("builder"), Text: "Run the tests.", Roles: []string{"builder"}},
				agentrules.Block{Title: "Web", Text: "Run the tests in internal/web before you push."})
		}},
		"no saved merges": {3, func(x *applySite) { x.app.MergedFiles = historyMerges{} }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := lessonRun(t, c.pulls, c.set)
			if tr, open, err := db.OpenTrial(ctx, "acme/app"); err != nil || open {
				t.Fatalf("started %+v (%v)", tr, err)
			}
		})
	}
}

// The saved counts become one entry per pull request with its patterns,
// newest first (#914).
func TestLessonFindings(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	got := lessonFindings([]store.FindingCount{
		{Pattern: "internal/web/*.go", PRs: []int{3, 1}, Last: at},
		{Pattern: "internal/web/*.html", PRs: []int{2, 1}, Last: at.Add(-time.Hour)},
	})
	want := []learn.Finding{
		{Pull: 3, At: at, Patterns: []string{"internal/web/*.go"}},
		{Pull: 1, At: at, Patterns: []string{"internal/web/*.go", "internal/web/*.html"}},
		{Pull: 2, At: at.Add(-time.Hour), Patterns: []string{"internal/web/*.html"}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i].Pull != want[i].Pull || !got[i].At.Equal(want[i].At) || !slices.Equal(got[i].Patterns, want[i].Patterns) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
	}
}
