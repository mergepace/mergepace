package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// agentPull is an open agent pull request (branch claude/…).
func agentPull(n int, head string, updated time.Duration) string {
	return fmt.Sprintf(`{"number":%d,"state":"open","created_at":"%s","updated_at":"%s","head":{"ref":"claude/%d-x","sha":"%s","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`,
		n, dts(-48*time.Hour), dts(updated), n, head)
}

func TestRepoFactsMainAndTasks(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	f := h.facts(t)
	if f.Repo != "acme/app" || f.MainRed || f.FixMainHeld || f.FreeTask || f.ActiveAgents != 0 || f.PaceTarget < 1 {
		t.Fatalf("quiet repository: %+v", f)
	}

	// Red main, the fix task held, a free task.
	h.set(func() {
		h.red = true
		h.issues = []string{`{"number":7,"title":"Add a thing","body":"Paths: internal/thing/**","html_url":"https://x/7"}`}
	})
	if _, err := h.leases.Grant("acme/app", "builder-1", dispatch.FixMainTask, []string{"go.mod"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	f = h.facts(t)
	if !f.MainRed || !f.FixMainHeld || !f.FreeTask || f.ActiveAgents != 1 {
		t.Fatalf("red main, fix held, free task: %+v", f)
	}

	// The only task is held: nothing free.
	if _, err := h.leases.Grant("acme/app", "builder-2", "#7", []string{"internal/thing/**"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	if f = h.facts(t); f.FreeTask || f.ActiveAgents != 2 {
		t.Fatalf("task held: %+v", f)
	}
}

// A live claim whose agent name ends with a start ID marks that start as
// claiming (#880), case aside; a claim by a name without one marks none.
func TestRepoFactsClaimingFromAStartsClaim(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	if f := h.facts(t); f.Claiming != nil {
		t.Fatalf("no claims: %+v", f.Claiming)
	}
	if _, err := h.leases.Grant("acme/app", "octo/builder-a", "#5", []string{"a.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	if f := h.facts(t); len(f.Claiming) != 0 {
		t.Fatalf("a name without a start ID: %+v", f.Claiming)
	}
	if _, err := h.leases.Grant("acme/app", "octo/builder-a-S-7F3C01A9B2", "#6", []string{"b.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	f := h.facts(t)
	if len(f.Claiming) != 1 || !f.Claiming["s-7f3c01a9b2"] {
		t.Fatalf("claim by a start: %+v", f.Claiming)
	}
}

func TestRepoFactsLastMerge(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	merged := dispatchNow.Add(-3 * time.Hour)
	h.set(func() {
		h.merged = []string{fmt.Sprintf(`{"number":9,"state":"closed","created_at":"%s","updated_at":"%s","merged_at":"%s","closed_at":"%s","head":{"ref":"claude/9","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`,
			dts(-5*time.Hour), merged.Format(time.RFC3339), merged.Format(time.RFC3339), merged.Format(time.RFC3339))}
	})
	if f := h.facts(t); !f.LastMerge.Equal(merged) {
		t.Fatalf("last merge from the git host: %v, want %v", f.LastMerge, merged)
	}
	// The event log wins once it has a merge.
	later := dispatchNow.Add(-10 * time.Minute)
	h.app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 10, At: later})
	if f := h.facts(t); !f.LastMerge.Equal(later) {
		t.Fatalf("last merge from the event log: %v, want %v", f.LastMerge, later)
	}
}

func TestRepoFactsLooksAtMostFiftyPulls(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		for n := 60; n >= 1; n-- {
			h.pulls = append(h.pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
		}
	})
	f := h.facts(t)
	if got := h.read("reviews"); got != dispatchMaxPulls {
		t.Fatalf("read the reviews of %d pull requests, want %d", got, dispatchMaxPulls)
	}
	// Without the check, at most dispatchDecides pull requests are decided per run.
	if got := h.read("pull"); got > dispatchDecides {
		t.Fatalf("decided %d pull requests in one run, want at most %d", got, dispatchDecides)
	}
	if len(f.WaitingReview)+len(f.ReadyToMerge)+len(f.ChangesRequested) != 0 {
		t.Fatalf("facts from nothing: %+v", f)
	}
	// A second run reads no reviews again.
	h.facts(t)
	if got := h.read("reviews"); got != dispatchMaxPulls {
		t.Fatalf("second run read reviews again: %d", got)
	}
}

func TestRepoFactsPullReadErrorIsNotKept(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-time.Hour) + `"}]`
		h.bodies[1] = "Closes #12"
		h.failing["pull"] = true
	})
	if f := h.facts(t); len(f.ChangesRequested) != 0 {
		t.Fatalf("a change request with a guessed task: %+v", f.ChangesRequested)
	}
	reads := h.read("reviews")

	// The read works again and a builder holds #12: the task is the issue,
	// held, and the reviews were read again (nothing was kept).
	h.set(func() { h.failing["pull"] = false })
	if _, err := h.leases.Grant("acme/app", "builder-1", "#12", []string{"a.go"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	f := h.facts(t)
	if len(f.ChangesRequested) != 1 || f.ChangesRequested[0].Task != "#12" || !f.ChangesRequested[0].TaskHeld {
		t.Fatalf("after the read works: %+v", f.ChangesRequested)
	}
	if got := h.read("reviews"); got != reads+1 {
		t.Fatalf("reviews read %d times, want %d (a failed run keeps nothing)", got, reads+1)
	}
}

func TestKeptAnswersPerRepository(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	a := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	a.Repo = "ACME/App" // letter case doesn't matter
	h.app.keepAnswer(a)
	other := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	other.Repo = "acme/other"
	h.app.keepAnswer(other)
	if _, _, ok := h.app.keptDecision("acme/app", 1); !ok {
		t.Fatal("a decision kept as ACME/App isn't found as acme/app")
	}

	// The rules of acme/other change: only its decisions go.
	h.app.queueRepoChecks("Acme/Other")
	if _, _, ok := h.app.keptDecision("acme/other", 1); ok {
		t.Fatal("queueRepoChecks kept the repository's decision")
	}
	if _, _, ok := h.app.keptDecision("acme/app", 1); !ok {
		t.Fatal("queueRepoChecks dropped another repository's decision")
	}

	// CI changes on commit h1 of acme/app: decisions for that head go, others stay.
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	h.app.queueCommitChecks("acme/app", "h1")
	if _, _, ok := h.app.keptDecision("acme/app", 1); ok {
		t.Fatal("queueCommitChecks kept a decision for its commit")
	}
	if _, _, ok := h.app.keptDecision("acme/app", 2); !ok {
		t.Fatal("queueCommitChecks dropped a decision for another commit")
	}
}

// outsidersUseUpLookups fills h with pull requests #2 on, read before #1,
// each with a NONE non-writer's request for changes, using up the run's
// outsiders' lookups (dispatchOutsiderChecks).
func outsidersUseUpLookups(h *dispatchHost) []string {
	var pulls []string
	for n := 2; n < 2+dispatchOutsiderChecks; n++ {
		pulls = append(pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
		h.bodies[n] = fmt.Sprintf("Closes #%d", 10+n)
		h.notes[n] = "[" + noteAs(fmt.Sprintf("out%d", n), "NONE", verdictNote(fmt.Sprintf("h%d", n), "Request changes"), -time.Hour, false) + "]"
	}
	return pulls
}

func TestRepoFactsRiskyPullsNeedStrong(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour)}
		for n, head := range map[int]string{1: "h1", 2: "h2", 3: "h3"} {
			h.bodies[n] = "Closes #1" + strconv.Itoa(n)
			h.reviews[n] = `[{"state":"CHANGES_REQUESTED","commit_id":"` + head + `","user":{"login":"rev"},"submitted_at":"` + dts(-time.Hour) + `"}]`
		}
	})
	risky := answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false)
	risky.risky = true
	h.app.keepAnswer(risky)
	h.app.keepAnswer(answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false))
	// #3 has no decision yet.
	f := h.facts(t)
	strong := map[int]bool{}
	for _, w := range f.WaitingReview {
		strong[w.PR] = w.Strong
	}
	if !strong[1] || strong[2] || len(f.WaitingReview) != 2 {
		t.Fatalf("waiting review: %+v", f.WaitingReview)
	}
	tiers := map[int]dispatch.Tier{}
	for _, c := range f.ChangesRequested {
		tiers[c.PR] = c.Tier
	}
	if tiers[1] != dispatch.TierStrong || tiers[2] != dispatch.TierStandard || tiers[3] != dispatch.TierStrong {
		t.Fatalf("change request tiers (risky, plain, unknown): %+v", tiers)
	}

	// Security alerts make #2's review strong, not its fix.
	alerts := answer(2, "h2", github.ChecksPassing, mergerule.ReviewerAgent, false)
	alerts.alerts = true
	h.app.keepAnswer(alerts)
	f = h.facts(t)
	for _, w := range f.WaitingReview {
		if w.PR == 2 && !w.Strong {
			t.Fatalf("alerts, review not strong: %+v", w)
		}
	}
	for _, c := range f.ChangesRequested {
		if c.PR == 2 && c.Tier != dispatch.TierStandard {
			t.Fatalf("alerts made the fix %s", c.Tier)
		}
	}
}

// Dispatch and claims agree on an agent-branch pull request opened by an
// app's bot that agents.authors doesn't list: no builder is started for
// its failing CI or its conflict, since its claim would name no own pull
// request. Once listed (any letter case), both count it.
func TestRepoFactsBuilderOnlyForPullsAClaimOwns(t *testing.T) {
	t.Parallel()

	botPull := func(n int, head string) string {
		return fmt.Sprintf(`{"number":%d,"state":"open","created_at":"%s","updated_at":"%s","head":{"ref":"claude/%d-x","sha":"%s","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"Claude[bot]"},"body":"Closes #1%d"}`,
			n, dts(-48*time.Hour), dts(-time.Hour), n, head, n)
	}
	for _, c := range []struct {
		name    string
		authors []string
		want    bool
	}{
		{"default config", nil, false},
		{"listed, other letter case", []string{"claude[bot]"}, true},
	} {
		h := newDispatchHost(t)
		h.people = true
		h.app.Router.Config.Agents.Authors = c.authors
		h.set(func() {
			h.pulls = []string{botPull(1, "h1"), botPull(2, "h2"), botPull(3, "h3")}
			h.bodies[1], h.bodies[2], h.bodies[3] = "Closes #11", "Closes #12", "Closes #13"
			// #3: someone with write access asks for changes.
			h.perms["rev"] = "write"
			h.notes[3] = "[" + note("rev", verdictNote("h3", "Request changes"), -time.Minute, false) + "]"
		})
		h.app.keepAnswer(answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false))
		conflicted := answer(2, "h2", github.ChecksNone, mergerule.ReviewerAgent, false)
		conflicted.conflict, conflicted.base, conflicted.conflictAt = true, "main", dispatchNow.Add(-time.Hour)
		h.app.keepAnswer(conflicted)
		f := h.facts(t)
		if got := len(f.CIFailing) == 1 && len(f.Conflicts) == 1 && len(f.ChangesRequested) == 1; got != c.want || (!c.want && (len(f.CIFailing) != 0 || len(f.Conflicts) != 0 || len(f.ChangesRequested) != 0)) {
			t.Fatalf("%s: CI failing %+v, conflicts %+v, changes requested %+v; want builders: %v", c.name, f.CIFailing, f.Conflicts, f.ChangesRequested, c.want)
		}
		// The claim a started builder would make agrees.
		for _, task := range []string{"#11", "#12", "#13"} {
			res, err := h.app.Router.Claim(context.Background(), "acme/app", "octo/builder-1", task, []string{"z.go"})
			if err != nil {
				t.Fatal(err)
			}
			if (res.Own != nil) != c.want {
				t.Fatalf("%s: claim of %s: own %+v; want own: %v", c.name, task, res.Own, c.want)
			}
			h.leases.Release(res.Lease.ID)
		}
	}
}

// builderMayOwn follows the router's rule (route.MayOwn): never a fork, a
// pull request with no branch or one whose head is the default branch, and
// never an unlisted app's bot.
func TestBuilderMayOwn(t *testing.T) {
	t.Parallel()

	pull := func(login, ref string, fork bool) github.PullRequest {
		var p github.PullRequest
		p.User.Login, p.Head.Ref = login, ref
		p.Head.Repo = &github.Repo{FullName: "acme/app"}
		p.Base.Repo = &github.Repo{FullName: "acme/app"}
		if fork {
			p.Head.Repo = &github.Repo{FullName: "someone/app"}
		}
		return p
	}
	listed := config.Config{}
	listed.Agents.Authors = []string{"Claude[bot]"}
	for _, c := range []struct {
		name string
		p    github.PullRequest
		cfg  config.Config
		want bool
	}{
		{"a person's branch", pull("octo", "claude/1-x", false), config.Config{}, true},
		{"head on the default branch", pull("octo", "main", false), config.Config{}, false},
		{"no branch", pull("octo", "", false), config.Config{}, false},
		{"no author", pull("", "claude/1-x", false), config.Config{}, false},
		{"a fork", pull("octo", "claude/1-x", true), config.Config{}, false},
		{"an unlisted bot", pull("claude[bot]", "claude/1-x", false), config.Config{}, false},
		{"a listed bot", pull("claude[bot]", "claude/1-x", false), listed, true},
		{"a listed bot on the default branch", pull("claude[bot]", "main", false), listed, false},
	} {
		if got := builderMayOwn(c.p.Neutral(), "main", c.cfg); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// #895: the builder answered the review in a comment and pushed nothing.
// Only its own comment, newest after the verdict, counts as an answer: not
// a reviewer's note on the head, not a refused claim, and not when a person
// spoke last; a stranger's comment changes nothing.
func TestRepoFactsBuilderAnswerWithoutPush(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Router.Config.Agents.Authors = []string{"Agent-Account"}
	h.set(func() {
		for n := 1; n <= 7; n++ {
			h.pulls = append(h.pulls, agentPull(n, fmt.Sprintf("h%d", n), -time.Hour))
			h.bodies[n] = fmt.Sprintf("Closes #%d", 10+n)
			h.notes[n] = "[" + note("rev", verdictNote(fmt.Sprintf("h%d", n), "Request changes"), -3*time.Hour, false)
		}
		h.perms["rev"], h.perms["alex"], h.perms["dev"] = "write", "admin", "write"
		// #1: the author's answer, then a stranger's comment.
		h.notes[1] += "," + noteAs("alex", "OWNER", "That finding is wrong: the check already runs in x.go:12.", -2*time.Hour, false) +
			"," + noteAs("visitor", "NONE", "+1", -time.Hour, false) + "]"
		// #2: an agent account's answer.
		h.notes[2] += "," + noteAs("agent-account", "NONE", "Answered without a change: see the design.", -2*time.Hour, false) + "]"
		// #3: a reviewer's note on the head from the shared account.
		h.notes[3] += "," + noteAs("alex", "OWNER", "Second review on h3: still needs the fix.", -2*time.Hour, false) + "]"
		// #4: the builder couldn't claim the task.
		h.notes[4] += "," + noteAs("alex", "OWNER", "Can't claim this task yet: files in use.", -2*time.Hour, false) + "]"
		// #5: the builder answered, then a person spoke.
		h.notes[5] += "," + noteAs("alex", "OWNER", "Not changing this.", -2*time.Hour, false) +
			"," + note("dev", "Please do change it.", -time.Hour, false) + "]"
		// #6: nothing after the verdict.
		h.notes[6] += "]"
		// #7: the author's answer, then a second reviewer's notes on the
		// head: the answer still counts (#2736).
		h.notes[7] += "," + noteAs("alex", "OWNER", "Settled on the task: no change needed.", -2*time.Hour, false) +
			"," + noteAs("alex", "OWNER", "Reviewing h7: reviewer-s-abc", -90*time.Minute, false) +
			"," + noteAs("alex", "OWNER", "Second review on h7: Approve", -80*time.Minute, false) + "]"
		for n := 1; n <= 7; n++ {
			h.app.keepAnswer(answer(n, fmt.Sprintf("h%d", n), github.ChecksPassing, mergerule.ReviewerAgent, false))
		}
	})
	f := h.facts(t)
	answered := map[int]bool{}
	for _, c := range f.ChangesRequested {
		answered[c.PR] = !c.AnsweredAt.IsZero()
	}
	for pr, want := range map[int]bool{1: true, 2: true, 3: false, 4: false, 5: false, 6: false, 7: true} {
		if got, ok := answered[pr]; !ok || got != want {
			t.Errorf("#%d answered %v (listed %v), want %v", pr, got, ok, want)
		}
	}
	if c := f.ChangesRequested[0]; c.PR != 1 || !c.AnsweredAt.Equal(dispatchNow.Add(-2*time.Hour)) {
		t.Errorf("#1: %+v", c)
	}
	for _, w := range f.WaitingReview {
		if !w.ChangesAsked || (!w.AnsweredAt.IsZero()) != (w.PR == 1 || w.PR == 2 || w.PR == 7) {
			t.Errorf("waiting review %+v", w)
		}
	}
	decide := func(starts []dispatch.Start) string {
		d := dispatch.Decide(dispatch.Facts{Now: dispatchNow, RepoFacts: f, StartFacts: dispatch.StartFacts{Budget: 24,
			Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1, dispatch.RoleReviewer: 1}, Starts: starts}})
		var got []string
		for _, s := range d.Starts {
			got = append(got, fmt.Sprintf("%s #%d", s.Rule, s.PR))
		}
		return strings.Join(got, ", ")
	}
	// No builder was started for those reviews: the comments after them
	// aren't a builder's answer (every agent may post as the same account,
	// #1148), so #1 gets a builder.
	if got := decide(nil); got != "changes #1" {
		t.Fatalf("starts %v, want a builder for #1", got)
	}
	// Builders started for #1's and #2's reviews ran before the answers:
	// the dispatcher starts a reviewer for #1's head, and no builder for
	// the answered reviews.
	var starts []dispatch.Start
	for _, c := range f.ChangesRequested {
		if c.PR == 1 || c.PR == 2 {
			starts = append(starts, dispatch.Start{Role: dispatch.RoleBuilder, Rule: dispatch.RuleChanges, PR: c.PR, ReviewID: c.ReviewID, Task: c.Task,
				At: dispatchNow.Add(-150 * time.Minute), CalledIn: true, LastSeen: dispatchNow.Add(-125 * time.Minute)})
		}
	}
	if got := decide(starts); got != "review #1, changes #3" {
		t.Fatalf("starts %v, want a second reviewer for #1 and a builder for #3", got)
	}
}

// #973: a pull request whose files are held by another claim or pull request
// gets no fixer; it is listed in FilesHeld until they are free.
func TestRepoFactsFilesHeld(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.files = map[int]string{1: `[{"filename":"internal/store/store.go"}]`, 2: `[{"filename":"docs/a.md"}]`}
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-time.Hour) + `"}]`
		h.bodies[1] = "Closes #12"
	})
	f := h.facts(t)
	if len(f.ChangesRequested) != 1 || len(f.FilesHeld) != 0 || len(f.FilesUnread) != 0 {
		t.Fatalf("free files: changes %+v held %v unread %v", f.ChangesRequested, f.FilesHeld, f.FilesUnread)
	}
	// Another agent claims a file of #1.
	if _, err := h.leases.Grant("acme/app", "builder-2", "#40", []string{"internal/store/**"}, time.Hour, dispatchNow); err != nil {
		t.Fatal(err)
	}
	f = h.facts(t)
	if got := f.FilesHeld[1]; got != "builder-2 on #40" {
		t.Fatalf("FilesHeld = %v, want #1 held by builder-2 on #40", f.FilesHeld)
	}
}

// The dispatcher's facts are read for the repository with its current ID
// (#1124): a replaced repository has the defaults, and while the ID can't
// be read there are none, so nothing is started.
func TestRepoFactsRepoID(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.app.Now = func() time.Time { return dispatchNow }
	h.app.Settings = &settings.Store{Base: h.app.Config}
	ids := &repoIDHost{}
	withRepoIDs(h.app, ids)
	h.app.Settings.CurrentID = h.app.CurrentRepoID
	ids.set("acme/app", "42")
	if _, _, err := h.app.Settings.Update("acme/app", func(st *settings.Settings) { st.ReviewParallel = 4 }); err != nil {
		t.Fatal(err)
	}
	if f := h.facts(t); f.ReviewParallel != 4 {
		t.Fatalf("own: %d reviewers", f.ReviewParallel)
	}
	ids.set("acme/app", "43")
	if f := h.facts(t); f.ReviewParallel != settings.DefaultReviewParallel {
		t.Fatalf("replaced: %d reviewers, want the default", f.ReviewParallel)
	}
	ids.set("acme/app", "")
	if _, err := h.app.RepoFacts(context.Background(), "acme/app"); !errors.Is(err, settings.ErrRepoIDUnknown) {
		t.Fatalf("ID unknown: %v", err)
	}
}

// A stopped run reads no more files: what's left counts as unread, so
// nothing is started on it.
func TestFilesHeldStopsWhenCancelled(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	held, unread := h.app.filesHeld(ctx, "acme/app", dispatch.RepoFacts{
		ChangesRequested: []dispatch.ChangeRequest{{PR: 1}}, CIFailing: []dispatch.CIFailure{{PR: 2}}})
	if len(held) != 0 || !unread[1] || !unread[2] {
		t.Fatalf("held %v, unread %v", held, unread)
	}
}

// A pull request that says it is part of an issue ("Part of #15") does
// that issue's task, as the router counts it: a builder started to fix it
// is started for #15, not for its branch (#1153).
func TestRepoFactsPartOfTask(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.reviews[1] = `[{"state":"CHANGES_REQUESTED","commit_id":"h1","user":{"login":"rev"},"submitted_at":"` + dts(-30*time.Minute) + `"}]`
		h.bodies[1] = "Does one step.\n\nPart of #15"
	})
	f := h.facts(t)
	if len(f.ChangesRequested) != 1 || f.ChangesRequested[0].Task != "#15" {
		t.Fatalf("changes requested: %+v; want the task #15", f.ChangesRequested)
	}
}

// AgentPulls is the open agent pull requests the router counts
// (Status.AgentPulls, #1430): a person's pull request isn't one.
func TestRepoFactsAgentPulls(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	if f := h.facts(t); f.AgentPulls != 0 {
		t.Fatalf("no pull requests: AgentPulls %d", f.AgentPulls)
	}
	h.set(func() {
		h.pulls = []string{
			agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour),
			`{"number":6,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"feature/x","sha":"h6","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`,
		}
	})
	f := h.facts(t)
	st, err := h.app.Router.Status(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if f.AgentPulls != 2 || f.AgentPulls != st.AgentPulls {
		t.Fatalf("AgentPulls %d, want 2 as Status says (%d)", f.AgentPulls, st.AgentPulls)
	}
}

// endlessHeadStarts finds starts by head as *store.DB does, without their
// end (HeadStarts doesn't read it).
type endlessHeadStarts struct{ *fakeLaunchers }

func (f endlessHeadStarts) HeadStarts(_ context.Context, repo string, heads []string) ([]launcher.Start, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []launcher.Start
	for _, st := range f.starts {
		if strings.EqualFold(st.Repo, repo) && slices.Contains(heads, st.Head) {
			st.Ended = time.Time{}
			out = append(out, st)
		}
	}
	return out, nil
}

// With several free tasks, one new-work builder starts for each, up to the
// pace, while none of them has claimed yet; never more than the free
// tasks (#2399).
func TestRepoFactsFreeTasksStartABuilderEach(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.issues = []string{
			`{"number":7,"title":"Add a thing","body":"Paths: internal/thing/**","html_url":"https://x/7","labels":[{"name":"agent-ready"}]}`,
			`{"number":8,"title":"Add another","body":"Paths: internal/other/**","html_url":"https://x/8","labels":[{"name":"agent-ready"}]}`,
			`{"number":9,"title":"Add a third","body":"Paths: internal/third/**","html_url":"https://x/9","labels":[{"name":"agent-ready"}]}`,
		}
	})
	rf := h.facts(t)
	if !rf.FreeTask || rf.FreeTasks != 3 {
		t.Fatalf("three free tasks: FreeTask %v, FreeTasks %d", rf.FreeTask, rf.FreeTasks)
	}
	// Room for more builders than tasks: only the free tasks hold them.
	rf.PaceTarget, rf.MinAgents, rf.MaxAgents = 5, 5, 5
	rf.LastMerge = dispatchNow.Add(-time.Hour)

	var starts []dispatch.Start
	for i := range 5 {
		now := dispatchNow.Add(time.Duration(i) * 2 * time.Minute)
		d := dispatch.Decide(dispatch.Facts{Now: now, RepoFacts: rf, StartFacts: dispatch.StartFacts{Budget: 100, Launchers: map[dispatch.Role]int{dispatch.RoleBuilder: 1}, Starts: starts}})
		var newWork int
		for _, s := range d.Starts {
			if s.Rule == dispatch.RuleNewWork {
				newWork++
				starts = append(starts, dispatch.Start{ID: fmt.Sprintf("s-00000000b%d", i), Role: dispatch.RoleBuilder, Rule: dispatch.RuleNewWork, At: now})
			}
		}
		if i < 3 && newWork != 1 {
			t.Fatalf("run %d with %d builders on their way for 3 free tasks: %d started, held %+v", i, len(starts)-newWork, newWork, d.Held)
		}
		if i >= 3 && newWork != 0 {
			t.Fatalf("run %d: a builder started with as many on their way as free tasks", i)
		}
	}
	if len(starts) != 3 {
		t.Fatalf("%d builders started for 3 free tasks", len(starts))
	}
}

func (b bodySource) GetPull(_ context.Context, _, _ string, number int) (github.PullDetail, error) {
	var d github.PullDetail
	d.Number, d.Body = number, b.body
	return d, nil
}

// After a restart no merge decision is kept. A green agent pull request the
// rules send to a reviewer agent is still counted as waiting, by the
// dispatcher and by the agent plan, and the decision is read once for the
// head (#3611).
func TestRepoFactsWorksOutTheDecisionAfterARestart(t *testing.T) {
	t.Parallel()

	app, _ := checkSite(t, "", "")
	app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	// The fake's open list names no head; give it one, as GitHub's does.
	upstream, inner := app.GitHub.BaseURL, app.GitHub.HTTP // trusts the fake's certificate
	front := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req, err := http.NewRequestWithContext(r.Context(), r.Method, upstream+r.URL.RequestURI(), r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		resp, err := inner.Do(req)
		if err != nil {
			t.Error(err)
			return
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if r.URL.Path == "/repos/acme/app/pulls" {
			body = bytes.ReplaceAll(body, []byte(`"head":{"ref"`), []byte(`"head":{"sha":"abc123","ref"`))
		}
		w.WriteHeader(resp.StatusCode)
		w.Write(body)
	}))
	t.Cleanup(front.Close)
	app.GitHub.BaseURL = front.URL
	ctx := context.Background()
	open, err := app.Router.OpenPulls(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok := app.keptDecision("acme/app", 42); ok {
		t.Fatal("a decision was kept before anything ran")
	}

	// The plan asked first, with nothing kept: it works the decision out
	// itself, and keeps it.
	got, _, unknown := app.planWaiting(ctx, "acme/app", open, nil)
	if len(got) != 1 || len(unknown) != 0 {
		t.Fatalf("plan after a restart: waiting %+v, unknown %v", got, unknown)
	}
	app.dropAnswers("acme/app")

	// The dispatcher's facts count it as waiting for a reviewer.
	f, err := app.RepoFacts(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.WaitingReview) != 1 || f.WaitingReview[0].PR != 42 || f.WaitingReview[0].Head != "abc123" {
		t.Fatalf("waiting review after a restart: %+v", f.WaitingReview)
	}
}

// A pull request whose decision can't be worked out is named in the plan,
// never counted as "nothing waits" (#3611).
func TestAgentPlanNamesAPullRequestItCantDecide(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.failing["pull"] = true
	})
	h.app.Config.Merge = mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}
	ctx := context.Background()
	open, err := h.app.Router.OpenPulls(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	p := h.app.planFor(ctx, "acme/app", route.Status{}, nil, open)
	if !strings.Contains(p.Reviewers.Text, "not known yet whether #1 wait for a review") {
		t.Fatalf("reviewers line %q", p.Reviewers.Text)
	}
}

// Two open agent pull requests that touch each other's files and both need a
// fixer don't wait for each other (#3847): the older one is free, the newer
// one stays held by it.
func TestRepoFactsFilesHeldOlderGoesFirst(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour)}
		h.files = map[int]string{
			1: `[{"filename":"x/a.go"},{"filename":"x/shared.go"}]`,
			2: `[{"filename":"x/a_test.go"},{"filename":"x/shared.go"}]`,
		}
		for _, n := range []string{"1", "2"} {
			h.reviews[atoiT(t, n)] = `[{"state":"CHANGES_REQUESTED","commit_id":"h` + n + `","user":{"login":"rev"},"submitted_at":"` + dts(-time.Hour) + `"}]`
		}
		h.bodies[1], h.bodies[2] = "Closes #12", "Closes #13"
	})
	f := h.facts(t)
	if len(f.ChangesRequested) != 2 {
		t.Fatalf("changes requested: %+v", f.ChangesRequested)
	}
	if _, held := f.FilesHeld[1]; held || f.FilesHeld[2] != "PR #1" {
		t.Fatalf("FilesHeld = %v, want only #2, held by PR #1", f.FilesHeld)
	}
}

func atoiT(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// #6643: a hand-off's pull request, written by Mergepace's own App, gets
// builders (a failing CI, changes asked, a conflict, missing agent checks)
// as a listed agent's does, but only one Mergepace opened for a hand-off,
// on a branch of the repository other than the default.
func TestBuilderMayOwnAHandoffPull(t *testing.T) {
	t.Parallel()

	_, app, h := mergeSite(t)
	app.appLogin = func(context.Context) string { return "mergepace-app[bot]" }
	ctx := t.Context()
	pull := func(ref string) github.PullRequest {
		var p github.PullRequest
		p.Number, p.User.Login, p.Head.Ref = 42, "mergepace-app[bot]", ref
		p.Head.Repo = &github.Repo{FullName: "acme/app"}
		p.Base.Repo = &github.Repo{FullName: "acme/app"}
		return p
	}
	set := func(ref string) {
		h.mu.Lock()
		h.ref, h.author = ref, "mergepace-app[bot]"
		h.mu.Unlock()
	}
	set("feat/12-a-thing")
	if app.builderMayOwnPull(ctx, "acme/app", pull("feat/12-a-thing").Neutral(), "main", config.Config{}) {
		t.Fatal("the App's pull request with no hand-off gets builders")
	}
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.HandoffPROpened, PR: 42, Task: "#12", Detail: "feat/12-a-thing"})
	if !app.builderMayOwnPull(ctx, "acme/app", pull("feat/12-a-thing").Neutral(), "main", config.Config{}) {
		t.Fatal("a hand-off's pull request gets no builder")
	}
	if builderMayOwnListed(pull("main").Neutral(), "main", config.Config{}, true) {
		t.Fatal("a hand-off's pull request on the default branch gets builders")
	}
}
