package route

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// Questions.Waiting reads each repository at most once per questionsFor,
// whatever asks; a source that can't be read says so (unread), is kept as
// unread for the same time, and never answers an empty "nothing waits".
func TestQuestionsWaitingCached(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"] = "write"
	h.issues = []string{questionIssue(5, "needs-answer")}
	h.comments[5] = []string{questionComment("lead", "MEMBER", "Question: which?", 10)}
	var mu sync.Mutex
	now := questionBase.Add(time.Hour)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Src: gh, Config: cfg, Now: clock}}
	ctx := context.Background()

	list, unread := q.Waiting(ctx, "acme/app")
	if unread || len(list) != 1 || list[0].Ref != "#5" || !list[0].At.Equal(questionBase.Add(10*time.Minute)) {
		t.Fatalf("got %+v (unread %v), want #5", list, unread)
	}
	advance(questionsFor - time.Second)
	if list, unread := q.Waiting(ctx, "ACME/app"); unread || len(list) != 1 || h.read("issues") != 1 {
		t.Fatalf("within %s: %+v (unread %v), %d reads; want the kept read", questionsFor, list, unread, h.read("issues"))
	}

	// After a minute it is read again; now the host fails: unread, and
	// kept that way for the next minute without reading again.
	advance(2 * time.Second)
	h.mu.Lock()
	h.fail["issues"] = true
	h.mu.Unlock()
	if list, unread := q.Waiting(ctx, "acme/app"); !unread || list != nil {
		t.Fatalf("failed read: %+v (unread %v), want unread and no list", list, unread)
	}
	// Counted per call, not per request: a retried failing read sends more.
	failedReads := h.read("issues")
	if list, unread := q.Waiting(ctx, "acme/app"); !unread || list != nil {
		t.Fatalf("kept failure: %+v (unread %v), want unread and no list", list, unread)
	}
	if n := h.read("issues"); n != failedReads {
		t.Fatalf("%d issue list reads within the minute after a failure, want none (a failure is kept too)", n-failedReads)
	}

	// Back up after a minute: read again.
	h.mu.Lock()
	h.fail["issues"] = false
	h.mu.Unlock()
	advance(questionsFor)
	if list, unread := q.Waiting(ctx, "acme/app"); unread || len(list) != 1 {
		t.Fatalf("back up: %+v (unread %v)", list, unread)
	}
}

// Without a question label, or with settings that can't be read, nothing
// is read: none, or unread.
func TestQuestionsWaitingNoLabelOrSettings(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = ""
	if list, unread := (&Questions{Router: &Router{Src: gh, Config: cfg}}).Waiting(context.Background(), "acme/app"); list != nil || unread {
		t.Fatalf("no label: %+v (unread %v)", list, unread)
	}
	r := &Router{Src: gh, ConfigFor: func(string) (config.Config, error) { return config.Config{}, context.DeadlineExceeded }}
	if list, unread := (&Questions{Router: r}).Waiting(context.Background(), "acme/app"); list != nil || !unread {
		t.Fatalf("settings unread: %+v (unread %v), want unread", list, unread)
	}
	if n := h.read("issues"); n != 0 {
		t.Fatalf("%d reads, want none", n)
	}
}

// blockingQuestions is a task source whose QuestionsWaiting waits for
// release, counting its reads.
type blockingQuestions struct {
	GitHubIssues
	in, release chan struct{}
	mu          sync.Mutex
	reads       int
}

func (b *blockingQuestions) QuestionsWaiting(context.Context, string, string) ([]Question, error) {
	b.mu.Lock()
	b.reads++
	b.mu.Unlock()
	b.in <- struct{}{}
	<-b.release
	return []Question{{Ref: "#5", At: questionBase}}, nil
}

// While a repository's read is under way, other callers don't read again:
// with no earlier answer they wait for it and get its answer, never an empty
// "nothing waits" or a false "unread".
func TestQuestionsWaitingOneReadAtATime(t *testing.T) {
	t.Parallel()
	b := &blockingQuestions{in: make(chan struct{}), release: make(chan struct{})}
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{b}, Now: func() time.Time { return questionBase }}}
	ctx := context.Background()
	done := make(chan []Question)
	go func() {
		list, _ := q.Waiting(ctx, "acme/app")
		done <- list
	}()
	<-b.in
	second := make(chan []Question)
	go func() {
		list, unread := q.Waiting(ctx, "acme/app")
		if unread {
			t.Error("the waiting caller got unread")
		}
		second <- list
	}()
	close(b.release)
	if list := <-done; len(list) != 1 {
		t.Fatalf("the read: %+v", list)
	}
	if list := <-second; len(list) != 1 {
		t.Fatalf("the waiting caller: %+v", list)
	}
	if list, unread := q.Waiting(ctx, "acme/app"); unread || len(list) != 1 {
		t.Fatalf("after the read: %+v (unread %v)", list, unread)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reads != 1 {
		t.Fatalf("%d reads, want 1", b.reads)
	}
}

// panickyQuestions is a task source whose first QuestionsWaiting panics;
// later ones answer #5.
type panickyQuestions struct {
	GitHubIssues
	mu    sync.Mutex
	reads int
}

func (p *panickyQuestions) QuestionsWaiting(context.Context, string, string) ([]Question, error) {
	p.mu.Lock()
	p.reads++
	n := p.reads
	p.mu.Unlock()
	if n == 1 {
		panic("source broke")
	}
	return []Question{{Ref: "#5", At: questionBase}}, nil
}

// A source that panics mid-read doesn't leave the read marked under way:
// the next call reads again rather than keeping the last answer forever. The
// caller gets "unread" (can't tell), not the panic.
func TestQuestionsWaitingSourcePanics(t *testing.T) {
	t.Parallel()
	p := &panickyQuestions{}
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{p}, Now: func() time.Time { return questionBase }}}
	ctx := context.Background()
	if list, unread := q.Waiting(ctx, "acme/app"); !unread || list != nil {
		t.Fatalf("a panicking read: %+v (unread %v), want unread", list, unread)
	}
	if list, unread := q.Waiting(ctx, "acme/app"); unread || len(list) != 1 || list[0].Ref != "#5" {
		t.Fatalf("after a panic: %+v (unread %v), want a new read with #5", list, unread)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.reads != 2 {
		t.Fatalf("%d reads, want 2", p.reads)
	}
}

// Questions.Plans reads the plan label's issues as Waiting reads questions:
// at most once per questionsFor per repository, kept apart from the
// questions; with no plan label, or settings that can't be read, nothing
// is read.
func TestPlansCached(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms["lead"] = "write"
	h.issues = []string{questionIssue(5, "needs-answer"), questionIssue(6, "to-plan")}
	h.comments[5] = []string{questionComment("lead", "MEMBER", "Question: which?", 10)}
	h.events[6] = []string{labelled("labeled", "lead", "to-plan", 12)}
	now := questionBase.Add(time.Hour)
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	cfg.Tasks.PlanLabel = "to-plan"
	q := &Questions{Router: &Router{Src: gh, Config: cfg, Now: func() time.Time { return now }}}
	ctx := context.Background()

	if list, unread := q.Waiting(ctx, "acme/app"); unread || len(list) != 1 || list[0].Ref != "#5" {
		t.Fatalf("questions: %+v (unread %v)", list, unread)
	}
	for range 2 {
		list, unread := q.Plans(ctx, "acme/app")
		if unread || len(list) != 1 || list[0].Ref != "#6" || !list[0].At.Equal(questionBase.Add(12*time.Minute)) {
			t.Fatalf("plans: %+v (unread %v), want #6", list, unread)
		}
	}
	if n := h.read("events"); n != 1 {
		t.Fatalf("%d event reads, want 1 (kept for %s)", n, questionsFor)
	}

	cfg.Tasks.PlanLabel = ""
	if list, unread := (&Questions{Router: &Router{Src: gh, Config: cfg}}).Plans(ctx, "acme/app"); list != nil || unread {
		t.Fatalf("no plan label: %+v (unread %v)", list, unread)
	}
	r := &Router{Src: gh, ConfigFor: func(string) (config.Config, error) { return config.Config{}, context.DeadlineExceeded }}
	if list, unread := (&Questions{Router: r}).Plans(ctx, "acme/app"); list != nil || !unread {
		t.Fatalf("settings unread: %+v (unread %v), want unread", list, unread)
	}

	// A host that fails says unread, never "nothing to plan".
	h.mu.Lock()
	h.fail["events"] = true
	h.mu.Unlock()
	now = now.Add(questionsFor)
	if list, unread := q.Plans(ctx, "acme/app"); !unread || list != nil {
		t.Fatalf("failed read: %+v (unread %v)", list, unread)
	}
}

// The caller that started a read gives up mid-read while a second one waits:
// the second gets the real list, and the next check finds it kept.
func TestQuestionsFirstCallerCancelled(t *testing.T) {
	t.Parallel()
	b := &blockingQuestions{in: make(chan struct{}), release: make(chan struct{})}
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "needs-answer"
	q := &Questions{Router: &Router{Config: cfg, TaskSources: []TaskSource{b}, Now: func() time.Time { return questionBase }}}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan bool)
	go func() {
		_, unread := q.Waiting(ctx, "acme/app")
		first <- unread
	}()
	<-b.in
	second := make(chan []Question)
	go func() {
		list, unread := q.Waiting(context.Background(), "acme/app")
		if unread {
			t.Error("the second caller got unread")
		}
		second <- list
	}()
	cancel()
	if !<-first {
		t.Error("the cancelled caller should get unread")
	}
	close(b.release)
	if list := <-second; len(list) != 1 {
		t.Fatalf("second caller: %+v, want the real list", list)
	}
	if list, unread := q.Waiting(context.Background(), "acme/app"); unread || len(list) != 1 {
		t.Fatalf("next check: %+v (unread %v), want the kept list", list, unread)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reads != 1 {
		t.Fatalf("%d reads, want 1", b.reads)
	}
}

// Questions.Ideas (#2651) reads the issues with the idea label (the fixed
// name, compared as GitHub compares labels) whose label an account with
// write access last added, only with ideas at decide and the planner at
// all: an outsider's idea, or one from an account whose permission isn't
// known, never counts, and a permission that can't be read says unread.
func TestIdeasWaiting(t *testing.T) {
	t.Parallel()
	h, gh := newQuestionHost(t)
	h.perms = map[string]string{"lead": "write", "odd": "superuser"}
	h.issues = []string{questionIssue(5, "idea"), questionIssue(6, "Idea"), questionIssue(7, "IDEA"), questionIssue(8, "to-plan"), questionIssue(9, "ideas")}
	h.events[5] = []string{labelled("labeled", "lead", "idea", 10)}
	h.events[6] = []string{labelled("labeled", "outsider", "Idea", 11)} // opened with the label by someone who may only read
	h.events[7] = []string{labelled("labeled", "odd", "idea", 12)}      // a permission Mergepace doesn't know
	h.events[8] = []string{labelled("labeled", "lead", "to-plan", 13)}
	h.events[9] = []string{labelled("labeled", "lead", "ideas", 14)}
	now := questionBase.Add(time.Hour)
	cfg := config.Default()
	cfg.Tasks.PlanLabel = "to-plan"
	cfg.Planner = config.PlannerAll
	cfg.Ideas = config.IdeasDecide
	q := &Questions{Router: &Router{Src: gh, Config: cfg, Now: func() time.Time { return now }}}
	ctx := context.Background()

	list, unread := q.Ideas(ctx, "acme/app")
	if unread || len(list) != 1 || list[0].Ref != "#5" || !list[0].At.Equal(questionBase.Add(10*time.Minute)) {
		t.Fatalf("ideas: %+v (unread %v), want #5", list, unread)
	}
	// Kept apart from the plans.
	if list, unread := q.Plans(ctx, "acme/app"); unread || len(list) != 1 || list[0].Ref != "#8" {
		t.Fatalf("plans: %+v (unread %v), want #8", list, unread)
	}

	// Ideas at ask, or the planner below all: none, and nothing is read.
	for _, c := range []struct{ ideas, planner string }{{config.IdeasAsk, config.PlannerAll}, {"", config.PlannerAll}, {"anyone", config.PlannerAll}, {config.IdeasDecide, config.PlannerQuestionsAndPlans}, {config.IdeasDecide, ""}} {
		c2 := cfg
		c2.Ideas, c2.Planner = c.ideas, c.planner
		before := h.read("issues")
		if list, unread := (&Questions{Router: &Router{Src: gh, Config: c2, Now: func() time.Time { return now }}}).Ideas(ctx, "acme/app"); list != nil || unread {
			t.Errorf("ideas %q, planner %q: %+v (unread %v), want none", c.ideas, c.planner, list, unread)
		}
		if h.read("issues") != before {
			t.Errorf("ideas %q, planner %q: the issues were read", c.ideas, c.planner)
		}
	}

	// A permission lookup that fails says unread, never "no idea waits".
	// (A new host and account: the writer cache keeps the answers above.)
	h2, gh2 := newQuestionHost(t)
	h2.issues = []string{questionIssue(5, "idea")}
	h2.events[5] = []string{labelled("labeled", "newcomer", "idea", 10)}
	h2.fail["permission"] = true
	if list, unread := (&Questions{Router: &Router{Src: gh2, Config: cfg, Now: func() time.Time { return now }}}).Ideas(ctx, "acme/app"); !unread || list != nil {
		t.Fatalf("failed lookup: %+v (unread %v), want unread", list, unread)
	}
}

// Another task source supplies waiting questions through AskedSource, and
// Questions.AskedSince reads it for the repository's question label, kept
// for questionsFor; a source without it lists none.
type askedFake struct {
	TaskSource
	list   []Question
	labels []string
}

func (*askedFake) Name() string { return "github" }

func (a *askedFake) AskedSince(_ context.Context, _, label string) ([]Question, error) {
	a.labels = append(a.labels, label)
	return a.list, nil
}

func TestQuestionsAskedSinceFakeSource(t *testing.T) {
	t.Parallel()
	f := &askedFake{list: []Question{{Ref: "T-1", At: questionBase}}}
	cfg := config.Default()
	cfg.Tasks.QuestionLabel = "ask"
	q := &Questions{Router: &Router{TaskSources: []TaskSource{f}, Config: cfg, Now: func() time.Time { return questionBase }}}
	for range 2 {
		if list, unread := q.AskedSince(context.Background(), "acme/app"); unread || len(list) != 1 || list[0].Ref != "T-1" {
			t.Fatalf("got %+v (unread %v)", list, unread)
		}
	}
	if len(f.labels) != 1 || f.labels[0] != "ask" {
		t.Errorf("source read with %v, want once with the repository's label", f.labels)
	}
}
