package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/usage"
)

// kindsFacts is base with three kinds in force (Database strong, Security
// standard, Tests advice only), a strong and a standard reviewer
// connection, room for 4 reviewers, and pull request #7 waiting at aaa
// with a whole file list.
func kindsFacts(files ...string) Facts {
	f := base()
	f.ReviewParallel = 4
	f.Launchers = map[Role]int{RoleBuilder: 1, RoleReviewer: 2}
	f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStandard: 1}, RoleReviewer: {TierStandard: 1, TierStrong: 1}}
	f.Kinds = []reviewkinds.Kind{
		{Name: "Database", Files: []string{"**/migrations/**", "**/*.sql"}, Text: "locks", Size: reviewkinds.SizeStrong},
		{Name: "Security", Files: []string{"internal/auth/**"}, Text: "who may", Size: reviewkinds.SizeStandard},
		{Name: "Tests", Files: []string{"**/*_test.go"}, Text: "fails without", Size: reviewkinds.SizeStandard, Advice: true},
	}
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaaaaaa", Changes: &reviewkinds.Changes{Files: files, Whole: true}}}
	return f
}

// kindsOf is the kinds of d's starts, "" for the general reviewer, in order.
func kindsOf(d Decision) []string {
	var out []string
	for _, s := range d.Starts {
		out = append(out, string(s.Rule)+":"+s.Kind)
	}
	return out
}

// One start for each kind the change calls, beside the general reviewer,
// once per kind and commit (docs/design/kinds/README.md, "Who reviews
// what"); a strong kind goes to a strong connection.
func TestReviewKindsStartOnePerKindAndCommit(t *testing.T) {
	t.Parallel()
	f := kindsFacts("db/migrations/0001.sql", "internal/auth/login.go", "README.md")
	d := Decide(f)
	if got := strings.Join(kindsOf(d), " "); got != "review: review_kind:Database review_kind:Security" {
		t.Fatalf("starts: %s (held %+v)", got, d.Held)
	}
	db, sec := d.Starts[1], d.Starts[2]
	if db.Role != RoleReviewer || db.PR != 7 || db.Head != "aaaaaaa" || db.Tier != TierStrong || db.LauncherTier != TierStrong {
		t.Errorf("Database start: %+v", db)
	}
	if sec.Tier != TierStandard || !strings.Contains(sec.Reason, "Review it for Security only") {
		t.Errorf("Security start: %+v", sec)
	}

	// The next run: the general reviewer holds its hand-out, and each kind
	// was started for this commit, one (Database) with a different case:
	// nothing more starts for aaa.
	f.Handouts = []Handout{{PR: 7, Head: "aaaaaaa", StartID: "s-1", At: ago(0)}}
	f.Starts = []Start{
		{ID: "s-1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaaaaaa", At: ago(0)},
		{ID: "s-00000a02", Role: RoleReviewer, Rule: RuleReviewKind, PR: 7, Head: "aaaaaaa", Kind: "database", At: ago(0), Ended: true},
		{ID: "s-00000a03", Role: RoleReviewer, Rule: RuleReviewKind, PR: 7, Head: "aaaaaaa", Kind: "Security", At: ago(0), Ended: true},
	}
	f.ReviewEvents = []events.Event{
		{Kind: events.Approved, PR: 7, Detail: "aaaaaaa", Agent: "octo/reviewer-s-00000a02", At: ago(0)},
		{Kind: events.Approved, PR: 7, Detail: "aaaaaaa", Agent: "octo/reviewer-s-00000a03", At: ago(0)},
	}
	if d := Decide(f); len(d.Starts) != 0 {
		t.Fatalf("started again for the same commit: %v", kindsOf(d))
	}
	// A new commit asks each kind again.
	f.WaitingReview[0].Head = "bbbbbbb"
	f.Handouts = nil
	if got := strings.Join(kindsOf(Decide(f)), " "); got != "review: review_kind:Database review_kind:Security" {
		t.Fatalf("new commit: %s", got)
	}
}

// No kind is called by files outside its own, and none at all with no
// kinds in force; a list that isn't whole calls every needed kind (fail
// closed), advice-only kinds only by what is known.
func TestReviewKindsCalledByFiles(t *testing.T) {
	t.Parallel()
	if got := kindsOf(Decide(kindsFacts("README.md"))); strings.Join(got, " ") != "review:" {
		t.Fatalf("no kind's files: %v", got)
	}
	f := kindsFacts("db/x_test.go")
	if got := strings.Join(kindsOf(Decide(f)), " "); got != "review: review_kind:Tests" {
		t.Fatalf("an advice-only kind still reads: %s", got)
	}
	f.Kinds = nil
	if got := kindsOf(Decide(f)); strings.Join(got, " ") != "review:" {
		t.Fatalf("no kinds in force: %v", got)
	}
	f = kindsFacts("README.md")
	f.WaitingReview[0].Changes.Whole = false
	if got := strings.Join(kindsOf(Decide(f)), " "); got != "review: review_kind:Database review_kind:Security" {
		t.Fatalf("a list that isn't whole: %s", got)
	}
}

// A strong kind waits for a strong reviewer connection, and the hold says
// so; the general reviewer and a standard kind still start.
func TestReviewKindStrongWaits(t *testing.T) {
	t.Parallel()
	f := kindsFacts("db/migrations/0001.sql", "internal/auth/login.go")
	f.LauncherTiers[RoleReviewer] = map[Tier]int{TierStandard: 2}
	d := Decide(f)
	if got := strings.Join(kindsOf(d), " "); got != "review: review_kind:Security" {
		t.Fatalf("starts: %s", got)
	}
	var found bool
	for _, h := range d.Held {
		if h.Why == KindNoStrongWhy("Database", 7) && h.Code == HoldNoLauncher && h.PR == 7 && h.Role == RoleReviewer {
			found = true
		}
	}
	if !found {
		t.Fatalf("no hold says the Database review waits for a strong connection: %+v", d.Held)
	}
}

// Kind starts count in "Reviewers at once" and in the day's starts, as
// any review does, and a running one holds a place.
func TestReviewKindsCountInLimits(t *testing.T) {
	t.Parallel()
	f := kindsFacts("db/migrations/0001.sql", "internal/auth/login.go")
	f.ReviewParallel = 2
	d := Decide(f)
	if got := strings.Join(kindsOf(d), " "); got != "review: review_kind:Database" {
		t.Fatalf("2 at once: %s", got)
	}
	if !strings.Contains(holdText(d.Held), "the Security review of #7 waits for one of them") {
		t.Errorf("no Reviewers at once hold for Security: %+v", d.Held)
	}

	f = kindsFacts("db/migrations/0001.sql")
	f.StartsToday = f.Budget - 1
	d = Decide(f)
	if got := strings.Join(kindsOf(d), " "); got != "review:" {
		t.Fatalf("one start left today: %s", got)
	}
	if !strings.Contains(holdText(d.Held), "All 24 agent starts of the last 24 hours are used.") {
		t.Errorf("no budget hold: %+v", d.Held)
	}

	// A kind's reviewer at work on another pull request takes a place: the
	// general reviewer of #7 waits for it.
	f = kindsFacts("README.md")
	f.ReviewParallel = 1
	f.Starts = []Start{{ID: "s-9", Role: RoleReviewer, Rule: RuleReviewKind, PR: 5, Head: "zzz", Kind: "Database", At: ago(0)}}
	d = Decide(f)
	if len(d.Starts) != 0 || !strings.Contains(holdText(d.Held), "#7 waits for one of them") {
		t.Fatalf("a running kind's reviewer didn't count: %v %+v", kindsOf(d), d.Held)
	}
}

// A kind's start never stands in for the general reviewer: one made for
// the head, with no hand-out, doesn't keep the general reviewer off it,
// nor count as a reviewer that ended without a verdict.
func TestReviewKindNotGeneral(t *testing.T) {
	t.Parallel()
	f := kindsFacts("db/migrations/0001.sql")
	f.Starts = []Start{
		{ID: "s-00000a02", Role: RoleReviewer, Rule: RuleReviewKind, PR: 7, Head: "aaaaaaa", Kind: "Database", At: ago(0), Ended: true},
		{ID: "s-00000a03", Role: RoleReviewer, Rule: RuleReviewKind, PR: 7, Head: "aaaaaaa", Kind: "Database", At: ago(0), Ended: true},
	}
	if got := strings.Join(kindsOf(Decide(f)), " "); got != "review:" {
		t.Fatalf("starts: %s", got)
	}
}

// A kind waits as the general reviewer does: while the task is still
// claimed, and while a review asks for changes on the head.
func TestReviewKindsWait(t *testing.T) {
	t.Parallel()
	f := kindsFacts("db/migrations/0001.sql")
	f.WaitingReview[0].TaskHeld = true
	if d := Decide(f); len(d.Starts) != 0 {
		t.Fatalf("task held: %v", kindsOf(d))
	}
	f = kindsFacts("db/migrations/0001.sql")
	f.WaitingReview[0].ChangesAsked = true
	for _, s := range Decide(f).Starts {
		if s.Rule == RuleReviewKind {
			t.Fatalf("changes asked: %+v", s)
		}
	}
}

// The runner records a kind's start with its kind, in the row it sends
// from, and the kind's reviewer takes no hand-out: the general reviewer
// keeps the head's.
func TestRunReviewKindStart(t *testing.T) {
	h := newHarness(t)
	h.runner.Events = &events.Log{}
	h.addLauncher("l-reviewer0001", "acme/app", launcher.RoleReviewer)
	h.facts = RepoFacts{ReviewParallel: 4,
		Kinds:         []reviewkinds.Kind{{Name: "Security", Files: []string{"auth/**"}, Text: "who may", Size: reviewkinds.SizeStandard}},
		WaitingReview: []PRHead{{PR: 7, Head: "abc1234567890", Changes: &reviewkinds.Changes{Files: []string{"auth/login.go"}, Whole: true}}}}
	h.run()
	made := h.store.made(0)
	if len(made) != 2 || made[0].Kind != "" || made[1].Kind != "Security" || made[1].Rule != string(RuleReviewKind) || made[1].Role != launcher.RoleReviewer || made[1].PR != 7 {
		t.Fatalf("starts: %+v", made)
	}
	live := LiveHandouts(h.runner.Events.Recent("acme/app", events.KeepPerRepo), h.clock.Now())
	if len(live) != 1 || live[0].StartID != made[0].ID {
		t.Fatalf("hand-outs: %+v, want only the general reviewer's (%s)", live, made[0].ID)
	}
}

// A kind's start counts against the usage budgets as any start does: a
// fully used budget holds it with the budget's code, and the runner
// reserves its estimate as a review (docs/design/kinds/README.md).
func TestReviewKindUsageBudget(t *testing.T) {
	t.Parallel()
	est := ruleEstimates(nil, now)
	if est[RuleReviewKind] <= 0 || est[RuleReviewKind] != est[RuleReview] {
		t.Fatalf("a kind's estimate %d, want the reviewer's %d", est[RuleReviewKind], est[RuleReview])
	}
	f := kindsFacts("db/migrations/0001.sql")
	f.Usage = UsageFacts{Estimate: est, Budgets: []BudgetState{{Amount: 1000, Counted: 1000, PaceRoom: -1}}}
	d := Decide(f)
	if len(d.Starts) != 0 {
		t.Fatalf("started with the budget used up: %v", kindsOf(d))
	}
	held := 0
	for _, h := range d.Held {
		if h.Code == HoldUsageBudget && h.Role == RoleReviewer {
			held++
		}
	}
	if held != 2 {
		t.Fatalf("held %+v, want the general reviewer and Database held for the budget", d.Held)
	}

	u := &usageRun{est: est}
	it := u.reservation(StartRequest{Rule: RuleReviewKind, PR: 7, Tier: TierStrong}, launcher.Launcher{})
	if it.HighEnd != est[RuleReviewKind] || it.Kind != usage.ReserveReview || !it.Finishing || it.PR != 7 {
		t.Errorf("reservation %+v, want %d reserved as a review", it, est[RuleReviewKind])
	}
}

// A head whose rules allow it but that waits for a needed kind's approval
// (WaitingKinds, #1234) gets only the reviewers of the kinds it calls,
// once per kind and commit: never the general reviewer again.
func TestReviewKindsWaitingKindsOnly(t *testing.T) {
	t.Parallel()
	f := kindsFacts()
	f.WaitingReview = nil
	f.WaitingKinds = []PRHead{{PR: 9, Head: "ccccccc", Changes: &reviewkinds.Changes{Files: []string{"db/migrations/0002.sql"}, Whole: true}}}
	d := Decide(f)
	if got := strings.Join(kindsOf(d), " "); got != "review_kind:Database" {
		t.Fatalf("starts: %s (held %+v)", got, d.Held)
	}
	if s := d.Starts[0]; s.PR != 9 || s.Head != "ccccccc" || s.Tier != TierStrong {
		t.Fatalf("Database start: %+v", s)
	}
	f.Starts = []Start{{ID: "s-00000a04", Role: RoleReviewer, Rule: RuleReviewKind, PR: 9, Head: "ccccccc", Kind: "Database", At: ago(0), Ended: true}}
	f.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 9, Detail: "ccccccc", Agent: "octo/reviewer-s-00000a04", At: ago(0)}}
	if d := Decide(f); len(d.Starts) != 0 {
		t.Fatalf("started again for the same commit: %v", kindsOf(d))
	}
	// Its approval of an earlier commit stays: it isn't asked again (#1235).
	f.Starts = nil
	f.KindsStay = map[int][]string{9: {"database"}}
	if d := Decide(f); len(d.Starts) != 0 {
		t.Fatalf("started a kind whose approval stays: %v", kindsOf(d))
	}
	f.KindsStay = map[int][]string{9: {"Security"}, 8: {"Database"}}
	if d := Decide(f); len(d.Starts) != 1 {
		t.Fatalf("another kind's or pull request's approval stays: starts %v", kindsOf(d))
	}
	f.KindsStay = nil
	// Changes asked on the head: its builder's push gives a new commit.
	f.Starts = nil
	f.WaitingKinds[0].ChangesAsked = true
	if d := Decide(f); len(d.Starts) != 0 {
		t.Fatalf("started while changes are asked: %v", kindsOf(d))
	}
}

// Try the app (docs/design/kinds/tryit.md) starts only for a head whose
// tests passed (WaitingReview, WaitingKinds), once per commit, and is told
// to try that commit with the guide's steps. A head whose CI fails, or that
// isn't in those lists (a fork's pull request never is), gets none.
func TestReviewKindTryItOnlyAfterTests(t *testing.T) {
	t.Parallel()
	f := kindsFacts("README.md")
	f.Kinds = append(f.Kinds, reviewkinds.Kind{Name: reviewkinds.TryItName, Files: []string{reviewkinds.EveryPull}, Text: "use it", Size: reviewkinds.SizeStandard, Advice: true})
	d := Decide(f)
	if got := strings.Join(kindsOf(d), " "); got != "review: review_kind:Try the app" {
		t.Fatalf("starts: %s (held %+v)", got, d.Held)
	}
	if r := d.Starts[1].Reason; !strings.Contains(r, "pull request #7 in acme/app passed its tests at aaaaaaa") || !strings.Contains(r, "docs/qa.md on the default branch") {
		t.Errorf("Try the app's start text: %q", r)
	}

	// Its tests failed on the head: not waiting for review, so nothing
	// tries it.
	f.WaitingReview = nil
	f.CIFailing = []CIFailure{{PR: 7, Head: "aaaaaaa", Task: "#1"}}
	for _, s := range Decide(f).Starts {
		if s.Kind != "" {
			t.Fatalf("a kind started for a head whose tests failed: %+v", s)
		}
	}
}

// Try the app waits while a preview of the head's exact commit is being
// made (#1523), and only then: a ready or failed preview, one of an older
// commit, one that didn't come within deploy.PreviewWait and none at all
// start it at once (its run starts the app itself without an address). The
// other kinds and the general reviewer never wait for it.
func TestReviewKindTryItWaitsForPreview(t *testing.T) {
	t.Parallel()
	tryIt := reviewkinds.Kind{Name: reviewkinds.TryItName, Files: []string{reviewkinds.EveryPull}, Text: "use it", Size: reviewkinds.SizeStandard, Advice: true}
	f := kindsFacts("internal/auth/login.go")
	f.Kinds = append(f.Kinds, tryIt)
	f.Previews = map[int]deploy.Preview{7: {Repo: "acme/app", Commit: "AAAAAAA", State: deploy.PreviewBuilding, At: ago(10 * time.Minute)}}
	d := Decide(f)
	if got := strings.Join(kindsOf(d), " "); got != "review: review_kind:Security" {
		t.Fatalf("starts while the preview is made: %s", got)
	}
	want := PreviewWaitWhy(7, ago(10*time.Minute).Add(deploy.PreviewWait), now)
	if !slices.ContainsFunc(d.Held, func(h Hold) bool { return h.Reason == HeldWaiting && h.PR == 7 && h.Why == want }) {
		t.Fatalf("no hold says it waits for the preview: %+v", d.Held)
	}
	for name, p := range map[string]deploy.Preview{
		"ready":         {Commit: "aaaaaaa", State: deploy.PreviewReady, URL: "https://pr-7.example.com", At: ago(time.Minute)},
		"failed":        {Commit: "aaaaaaa", State: deploy.PreviewFailed, At: ago(time.Minute)},
		"older commit":  {Commit: "zzz", State: deploy.PreviewBuilding, At: ago(time.Minute)},
		"never came":    {Commit: "aaaaaaa", State: deploy.PreviewBuilding, At: ago(deploy.PreviewWait)},
		"never started": {},
	} {
		f.Previews = map[int]deploy.Preview{7: p}
		if name == "never started" {
			f.Previews = nil
		}
		if got := strings.Join(kindsOf(Decide(f)), " "); got != "review: review_kind:Security review_kind:Try the app" {
			t.Errorf("%s: %s", name, got)
		}
	}
}

// A kind's run that ended with no verdict for the head doesn't cover it
// (#1934): the kind starts again, up to MaxReviewerStarts ended runs, so
// there is no loop. A run still working, or one that gave a verdict, covers
// the head as before.
func TestReviewKindEndedWithoutVerdictStartsAgain(t *testing.T) {
	t.Parallel()
	kindStart := func(id, kind string, ended bool) Start {
		return Start{ID: id, Role: RoleReviewer, Rule: RuleReviewKind, PR: 7, Head: "aaaaaaa", Kind: kind, At: ago(time.Minute), Ended: ended}
	}
	base := func(starts ...Start) Facts {
		f := kindsFacts("db/migrations/0001.sql")
		f.Handouts = []Handout{{PR: 7, Head: "aaaaaaa", StartID: "s-1", At: ago(0)}}
		f.Starts = append([]Start{{ID: "s-1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaaaaaa", At: ago(0)}}, starts...)
		return f
	}
	dbStarts := func(f Facts) int {
		n := 0
		for _, s := range Decide(f).Starts {
			if s.Rule == RuleReviewKind && s.Kind == "Database" {
				n++
			}
		}
		return n
	}
	if n := dbStarts(base(kindStart("s-2", "Database", true))); n != 1 {
		t.Errorf("one run ended with no verdict: %d Database starts, want 1", n)
	}
	if n := dbStarts(base(kindStart("s-2", "Database", true), kindStart("s-3", "Database", true))); n != 0 {
		t.Errorf("%d ended runs: %d Database starts, want 0", MaxReviewerStarts, n)
	}
	if n := dbStarts(base(kindStart("s-2", "Database", false))); n != 0 {
		t.Errorf("a run still working: %d Database starts, want 0", n)
	}
	f := base(kindStart("s-00000a02", "Database", true))
	f.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 7, Detail: "aaaaaaa", Agent: "octo/reviewer-s-00000a02", At: ago(0)}}
	if n := dbStarts(f); n != 0 {
		t.Errorf("a run that gave a verdict: %d Database starts, want 0", n)
	}
}
