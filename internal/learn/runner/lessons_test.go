package runner

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
)

type lessonSource struct {
	*textSource
	findings []learn.Finding
	files    []string
	filesErr error
	rules    string
	rulesErr error
}

func (s *lessonSource) KnownFiles(context.Context, string) ([]string, error) {
	return s.files, s.filesErr
}

func (s *lessonSource) AgentRules(context.Context, string) (string, error) {
	return s.rules, s.rulesErr
}

func (s *lessonSource) BlockingFindings(context.Context, string, time.Time) ([]learn.Finding, error) {
	return s.findings, nil
}

// findingsOn is pulls pull requests with a blocking finding on folder's Go
// files, as they are saved ("internal/web/*.go").
func findingsOn(folder string, pulls int, at time.Time) []learn.Finding {
	var out []learn.Finding
	for i := 1; i <= pulls; i++ {
		out = append(out, learn.Finding{Pull: i, At: at.Add(-time.Duration(i) * time.Hour), Patterns: []string{folder + "/*.go"}})
	}
	return out
}

// knownFiles are files in the folders the tests' findings name.
var knownFiles = []string{"internal/web/a.go", "internal/route/r.go"}

// knownFolders are their folders.
var knownFolders = learn.KnownFolders(knownFiles)

func newLessonRun(t *testing.T, findings []learn.Finding) (*Runner, *memStore, *lessonSource) {
	t.Helper()
	r, st, ts := newTextRun(t)
	src := &lessonSource{textSource: ts, findings: findings, files: knownFiles}
	r.Source = src
	return r, st, src
}

func TestLessonStartsFromFixedSentenceOnly(t *testing.T) {
	t.Parallel()
	r, st, _ := newLessonRun(t, findingsOn("internal/web", 3, start))
	if _, err := r.Run(context.Background(), repo, start); err != nil {
		t.Fatal(err)
	}
	tr, open, _ := st.Open(context.Background(), repo)
	if !open || !IsText(tr) || tr.Role != RoleBuilder {
		t.Fatalf("no builder text trial started: %+v", tr)
	}
	want := "Reviews often ask for changes in `internal/web`: run its tests before you push."
	if textOf(tr.New) != want {
		t.Fatalf("tried %q", textOf(tr.New))
	}
}

func TestLessonNeedsThreePullRequests(t *testing.T) {
	t.Parallel()
	r, st, _ := newLessonRun(t, findingsOn("internal/web", 2, start))
	if _, err := r.Run(context.Background(), repo, start); err != nil {
		t.Fatal(err)
	}
	if _, open, _ := st.Open(context.Background(), repo); open {
		t.Fatal("a trial started from 2 pull requests")
	}
}

func TestLessonNotTriedWithoutTry(t *testing.T) {
	t.Parallel()
	r, st, src := newLessonRun(t, findingsOn("internal/web", 3, start))
	src.tf.Apply = "ask"
	if _, err := r.Run(context.Background(), repo, start); err != nil {
		t.Fatal(err)
	}
	if _, open, _ := st.Open(context.Background(), repo); open {
		t.Fatal("a lesson was tried without try")
	}
}

func TestLessonOneAtATime(t *testing.T) {
	t.Parallel()
	r, st, _ := newLessonRun(t, append(findingsOn("internal/web", 3, start), findingsOn("internal/route", 4, start)...))
	ctx := context.Background()
	if _, err := r.Run(ctx, repo, start); err != nil {
		t.Fatal(err)
	}
	first, _, _ := st.Open(ctx, repo)
	if _, err := r.Run(ctx, repo, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, tr := range st.trials {
		if tr.Source != "" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d trials, want 1 at a time", n)
	}
	if textOf(first.New) == "" || first.Source != SourceLesson+":internal/route" {
		t.Fatalf("the pattern with most pull requests goes first, got %q", first.Source)
	}
}

func TestLessonSkipsWhatARuleAlreadySaysAndLessonsInForce(t *testing.T) {
	t.Parallel()
	web, _ := learn.Sentence("internal/web")
	was := "Run the tests in internal/web before you push.\n" + web
	f := append(findingsOn("internal/web", 3, start), findingsOn("internal/route", 3, start)...)
	idea, ok := LessonIdea(was, "", f, knownFolders, start)
	if !ok || idea.Source != SourceLesson+":internal/route" {
		t.Fatalf("got %+v %v", idea, ok)
	}
	if _, ok := LessonIdea("", "Run tests in internal/route.", findingsOn("internal/route", 3, start), knownFolders, start); ok {
		t.Fatal("tried a lesson a rule already says")
	}
}

func TestLessonStopsOnARuleForAgentsThroughTheRunner(t *testing.T) {
	t.Parallel()
	r, st, src := newLessonRun(t, findingsOn("internal/web", 3, start))
	src.rules = "Run the tests in internal/web before you push."
	if _, err := r.Run(context.Background(), repo, start); err != nil {
		t.Fatal(err)
	}
	if _, open, _ := st.Open(context.Background(), repo); open {
		t.Fatal("a lesson was tried that a rule for agents already says")
	}
}

func TestLessonFailsClosedWhenRulesCannotBeRead(t *testing.T) {
	t.Parallel()
	r, st, src := newLessonRun(t, findingsOn("internal/web", 3, start))
	src.rulesErr = errors.New("rules unavailable")
	_, _ = r.Run(context.Background(), repo, start)
	if _, open, _ := st.Open(context.Background(), repo); open {
		t.Fatal("a lesson was tried without reading the rules for agents")
	}
}

// Only a folder the repository is known to have becomes a lesson: with no
// saved files, or when they can't be read, none starts (#914).
func TestLessonNeedsKnownFolders(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*lessonSource){
		"none saved":    func(s *lessonSource) { s.files = nil },
		"other folders": func(s *lessonSource) { s.files = []string{"docs/a.md"} },
		"unread":        func(s *lessonSource) { s.filesErr = errors.New("files unavailable") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, st, src := newLessonRun(t, findingsOn("internal/web", 3, start))
			set(src)
			_, _ = r.Run(context.Background(), repo, start)
			if _, open, _ := st.Open(context.Background(), repo); open {
				t.Fatal("a lesson was tried on a folder the repository isn't known to have")
			}
		})
	}
}

// A number trial that can start goes before a lesson (#914).
func TestNumberTrialGoesBeforeALesson(t *testing.T) {
	t.Parallel()
	r, st, src := newLessonRun(t, findingsOn("internal/web", 3, start))
	src.problems = []Problem{{Target: Target{Setting: config.TrialReviewParallel}, Source: SourceReviewerWait, Waited: time.Hour}}
	if _, err := r.Run(context.Background(), repo, start); err != nil {
		t.Fatal(err)
	}
	tr, open, _ := st.Open(context.Background(), repo)
	if !open || IsText(tr) || tr.Setting != config.TrialReviewParallel {
		t.Fatalf("started %+v, want the number trial", tr)
	}
}

func TestLessonCapPerRole(t *testing.T) {
	t.Parallel()
	was := ""
	for i := 0; i < learn.MaxLessons; i++ {
		s, _ := learn.Sentence("pkg/p" + string(rune('a'+i)))
		was += s + "\n"
	}
	if _, ok := LessonIdea(was, "", findingsOn("internal/web", 3, start), knownFolders, start); ok {
		t.Fatal("an 11th lesson was tried")
	}
}

func TestLessonDroppedIsNotTriedAgainWithin90Days(t *testing.T) {
	t.Parallel()
	r, st, _ := newLessonRun(t, append(findingsOn("internal/web", 3, start), findingsOn("internal/route", 3, start)...))
	ctx := context.Background()
	if _, err := r.Run(ctx, repo, start); err != nil {
		t.Fatal(err)
	}
	st.trials[0].State, st.trials[0].Ends = stateDropped, start
	if _, err := r.Run(ctx, repo, start.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(st.trials) != 2 || st.trials[0].Source == st.trials[1].Source {
		t.Fatalf("the dropped lesson came back or no other started: %+v", st.trials)
	}
}

func TestLessonsDueAfter90Days(t *testing.T) {
	t.Parallel()
	s, _ := learn.Sentence("internal/web")
	tr := learn.Trial{State: stateKept, Role: RoleBuilder, Source: SourceLesson + ":internal/web", New: mustJSON(s), Ends: start}
	keptAt := start.Add(WatchFor)
	if got := LessonsDue(s, []learn.Trial{tr}, keptAt.Add(89*day)); len(got) != 0 {
		t.Fatalf("due early: %v", got)
	}
	if got := LessonsDue(s, []learn.Trial{tr}, keptAt.Add(90*day)); len(got) != 1 || got[0] != "internal/web" {
		t.Fatalf("got %v", got)
	}
	if got := LessonsDue("", []learn.Trial{tr}, keptAt.Add(91*day)); len(got) != 0 {
		t.Fatalf("a lesson no longer in force is due: %v", got)
	}
}

func mustJSON(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}
