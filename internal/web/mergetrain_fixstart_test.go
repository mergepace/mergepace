package web

import (
	"context"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// trainAgentPull is acme/app's open pull request n by an agent, at head, on
// its own branch: one a builder could own.
func trainAgentPull(n int, head string) github.PullRequest {
	var p github.PullRequest
	p.Number = n
	p.User.Login = "agent-bot"
	p.Head.SHA, p.Head.Ref = head, "fix/"+itoa(n)
	p.Head.Repo = &github.Repo{FullName: "acme/app"}
	p.Base.Repo = &github.Repo{FullName: "acme/app"}
	return p
}

// knownTask makes pull request n's task at head known to the dispatcher,
// as an earlier read kept it, so failingTask reads nothing.
func knownTask(app *Server, n int, head, task string) {
	q := app.queue()
	q.mu.Lock()
	q.dispatch.tasks.put(checkKey("acme/app", n), taskSeen{head: head, task: task})
	q.mu.Unlock()
}

// trainFacts is what the dispatcher adds for repo's open pulls from the
// saved leavings, with fixWait the tasks held.
func trainFacts(app *Server, open []github.PullRequest, fixWait map[string]bool) dispatch.RepoFacts {
	f := dispatch.RepoFacts{Repo: "acme/app"}
	app.trainFixFacts(context.Background(), "acme/app", "acme", "app", "main", neutral(open), config.Config{}, fixWait, map[int]bool{}, &f)
	return f
}

// kicks counts the dispatcher runs asked for.
func kicks(app *Server) func() int {
	var mu sync.Mutex
	n := 0
	app.Launch.KickIfLaunchers = func(string) {
		mu.Lock()
		n++
		mu.Unlock()
	}
	return func() int {
		mu.Lock()
		defer mu.Unlock()
		return n
	}
}

// A pull request that fails alone in a split train is saved as left out
// with its failing check, the dispatcher runs at once, and its facts list
// it as failing in the train at that head (#5975), so a ci_failing builder
// starts naming the check. A restart (a new server on the same store)
// still lists it.
func TestTrainFailedAloneStartsABuilder(t *testing.T) {
	t.Parallel()
	app, ops, mem := trainSplitSite(t, 4)
	kicked := kicks(app)
	ops.breaks = map[int]bool{3: true}
	readyAll(t, app, 1, 2, 3, 4)
	runTrains(t, app, mem, 20)
	left, _ := mem.MergeTrainLeftOut(context.Background(), "acme/app", app.Now().Add(-trainLeftFor))
	if len(left) != 1 || left[0].PR != 3 || left[0].Head != trainSHA("3") || left[0].Check != "test" || left[0].Why != "failed in train: test" {
		t.Fatalf("saved left out %+v, want #3 failed in train: test", left)
	}
	if kicked() == 0 {
		t.Error("the dispatcher wasn't asked to run")
	}
	open := []github.PullRequest{trainAgentPull(3, trainSHA("3")), trainAgentPull(4, trainSHA("4"))}
	knownTask(app, 3, trainSHA("3"), "#33")
	f := trainFacts(app, open, nil)
	want := dispatch.CIFailure{PR: 3, Head: trainSHA("3"), Task: "#33", TrainCheck: "test"}
	if len(f.CIFailing) != 1 || f.CIFailing[0].PR != want.PR || f.CIFailing[0].Head != want.Head || f.CIFailing[0].Task != want.Task || f.CIFailing[0].TrainCheck != "test" || f.CIFailing[0].TaskHeld {
		t.Fatalf("failing %+v, want %+v", f.CIFailing, want)
	}
	if len(f.Conflicts) != 0 {
		t.Errorf("conflicts %+v, want none", f.Conflicts)
	}

	again, _ := checkSite(t, "", "")
	again.train().store = mem
	knownTask(again, 3, trainSHA("3"), "#33")
	if f := trainFacts(again, open, nil); len(f.CIFailing) != 1 || f.CIFailing[0].TrainCheck != "test" {
		t.Fatalf("after a restart: failing %+v, want #3 failed in train", f.CIFailing)
	}
}

// A pull request a train leaves out for a conflict is saved with the
// pull requests it conflicts with (the made-up host writes "~1" for #1),
// and the dispatcher runs (#5975). While the clash is only with the train
// (the code host lists no conflict with main) no builder is started for
// it, so the head's one conflict start isn't used up with nothing to merge
// (#5983's review); once the train lands and the code host says it
// conflicts with main on that same head, its conflict is listed, with the
// train's words for the start text.
func TestTrainConflictStartsABuilder(t *testing.T) {
	t.Parallel()
	app, _, mem, f := trainSite(t)
	f.AddChange("r1", 4, trainSHA("4"), codehost.Files{Paths: []string{"f1"}}) // clashes with #1
	kicked := kicks(app)
	readyAll(t, app, 1, 4, 2)
	if r := running(t, mem); len(r.Pulls) != 2 {
		t.Fatalf("train of %+v, want #1 and #2", r.Pulls)
	}
	left, _ := mem.MergeTrainLeftOut(context.Background(), "acme/app", app.Now().Add(-trainLeftFor))
	if len(left) != 1 || left[0].PR != 4 || left[0].Head != trainSHA("4") || left[0].Check != "" || left[0].Why != "conflicts with ~1 in the train" {
		t.Fatalf("saved left out %+v, want #4 conflicting with #1", left)
	}
	if !isLeft(app, 4) || kicked() == 0 {
		t.Errorf("left %v, dispatcher asked %d times", isLeft(app, 4), kicked())
	}
	knownTask(app, 4, trainSHA("4"), "#44")
	open := []github.PullRequest{trainAgentPull(4, trainSHA("4"))}
	facts := trainFacts(app, open, nil)
	if len(facts.Conflicts) != 0 || len(facts.CIFailing) != 0 {
		t.Fatalf("while the clash is only in the train: conflicts %+v, failing %+v, want none", facts.Conflicts, facts.CIFailing)
	}

	// The train landed: the code host now says #4 conflicts with main on
	// the same head.
	real := dispatch.Conflict{PR: 4, Head: trainSHA("4"), Base: "main", Task: "#44"}
	facts = dispatch.RepoFacts{Repo: "acme/app", Conflicts: []dispatch.Conflict{real}}
	app.trainFixFacts(context.Background(), "acme/app", "acme", "app", "main", neutral(open), config.Config{}, nil, nil, &facts)
	if len(facts.Conflicts) != 1 || facts.Conflicts[0].PR != 4 || facts.Conflicts[0].Head != trainSHA("4") || facts.Conflicts[0].Train != left[0].Why {
		t.Fatalf("conflicts %+v, want #4's conflict with main naming the train", facts.Conflicts)
	}
}

// A list of changed files the code host cut short (TooMany) isn't used: the
// leaver's text names the whole train, not one pull request.
func TestTrainConflictWithCutShortFilesNamesTheTrain(t *testing.T) {
	t.Parallel()
	app, _, mem, f := trainSite(t)
	f.AddChange("r1", 4, trainSHA("4"), codehost.Files{Paths: []string{"f1"}, TooMany: true})
	readyAll(t, app, 1, 4, 2)
	left, _ := mem.MergeTrainLeftOut(context.Background(), "acme/app", app.Now().Add(-trainLeftFor))
	if len(left) != 1 || left[0].PR != 4 || left[0].Why != "conflicts with the train (~1)" {
		t.Fatalf("saved left out %+v, want #4 conflicting with the whole train", left)
	}
}

// Only a leaving on the pull request's current head counts, of one a
// builder could own and not a draft; one already listed for its own
// failing CI isn't listed twice; a held task is said; a conflict is never
// listed by itself, only named on the code host's own conflict on that
// head; with conflicts turned off, a conflict starts nothing.
func TestTrainFixFactsLimits(t *testing.T) {
	t.Parallel()
	app, _, mem, _ := trainSite(t)
	ctx := context.Background()
	now := app.Now()
	for _, l := range []store.MergeTrainLeft{
		{PR: 1, Head: trainSHA("1"), Check: "test", Why: "failed in train: test", At: now},
		{PR: 2, Head: trainSHA("2"), Why: "conflicts with the train (#1)", At: now},
		{PR: 5, Head: trainSHA("5"), Check: "test", Why: "failed in train: test", At: now},
		{PR: 6, Head: trainSHA("6"), Check: "test", Why: "failed in train: test", At: now},
		{PR: 7, Head: trainSHA("7"), Check: "test", Why: "failed in train: test", At: now},
		{PR: 8, Head: trainSHA("8"), Check: "test", Why: "failed in train: test", At: now.Add(-trainLeftFor - 1)},
	} {
		if err := mem.SaveMergeTrainLeft(ctx, "acme/app", l, now.Add(-trainLeftFor)); err != nil {
			t.Fatal(err)
		}
	}
	draft := trainAgentPull(6, trainSHA("6"))
	draft.Draft = true
	fork := trainAgentPull(7, trainSHA("7"))
	fork.Head.Repo = &github.Repo{FullName: "someone/app"}
	open := []github.PullRequest{
		trainAgentPull(1, trainSHA("1")),
		trainAgentPull(2, trainSHA("2")),
		trainAgentPull(5, trainSHA("5b")), // pushed since
		draft, fork,
		trainAgentPull(8, trainSHA("8")),
	}
	for _, p := range open {
		knownTask(app, p.Number, p.Head.SHA, "#"+itoa(p.Number*11))
	}
	f := trainFacts(app, open, map[string]bool{"#11": true})
	if len(f.CIFailing) != 1 || f.CIFailing[0].PR != 1 || !f.CIFailing[0].TaskHeld {
		t.Errorf("failing %+v, want only #1, its task held", f.CIFailing)
	}
	if len(f.Conflicts) != 0 {
		t.Errorf("conflicts %+v, want none: a clash only with the train starts nothing", f.Conflicts)
	}

	// Already listed for its own failing CI: not twice. #2's own conflict
	// with main on that head gets the train's words; a moved base (#5) and
	// a conflict on another head (#2 pushed since) don't.
	f = dispatch.RepoFacts{Repo: "acme/app",
		CIFailing: []dispatch.CIFailure{{PR: 1, Head: trainSHA("1")}},
		Conflicts: []dispatch.Conflict{{PR: 2, Head: trainSHA("2")}, {PR: 2, Head: trainSHA("2b")}, {PR: 2, Head: trainSHA("2"), Moved: true}}}
	app.trainFixFacts(ctx, "acme/app", "acme", "app", "main", neutral(open), config.Config{}, nil, nil, &f)
	if len(f.CIFailing) != 1 || f.CIFailing[0].TrainCheck != "" {
		t.Errorf("listed twice: %+v", f.CIFailing)
	}
	if len(f.Conflicts) != 3 || f.Conflicts[0].Train != "conflicts with the train (#1)" || f.Conflicts[1].Train != "" || f.Conflicts[2].Train != "" {
		t.Errorf("conflicts %+v, want the words only on #2's own conflict on its head", f.Conflicts)
	}

	// Conflicts turned off: the conflict starts nothing.
	cfg := config.Config{Conflicts: "off"}
	f = dispatch.RepoFacts{Repo: "acme/app"}
	app.trainFixFacts(ctx, "acme/app", "acme", "app", "main", neutral(open), cfg, nil, nil, &f)
	if len(f.Conflicts) != 0 || len(f.CIFailing) != 1 {
		t.Errorf("with conflicts off: %+v %+v", f.Conflicts, f.CIFailing)
	}
}

// A pull request a train left out for a failed check keeps its place when
// the dispatcher reads failing CI again: its own CI isn't what failed.
func TestFreshCIFailingKeepsTrainFailure(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	c := dispatch.CIFailure{PR: 3, Head: trainSHA("3"), Task: "#33", TrainCheck: "test"}
	got, err := app.freshCIFailing(context.Background(), "acme/app", "acme", "app", dispatch.RepoFacts{Repo: "acme/app", CIFailing: []dispatch.CIFailure{c}}, nil)
	if err != nil || len(got) != 1 || got[0].TrainCheck != "test" {
		t.Fatalf("got %+v %v, want #3 kept", got, err)
	}
}
