package route

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
)

// startClaims collects what Router.NoteStartClaim is given.
type startClaims struct {
	mu  sync.Mutex
	got []noted
}

type noted struct {
	repo, id, holder, task string
	c                      StartClaim
}

func (s *startClaims) note(_ context.Context, repo, id, holder, task string, c StartClaim) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, noted{repo, id, holder, task, c})
}

func (s *startClaims) take() []noted {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.got
	s.got = nil
	return out
}

// #3481: a fix builder's claim refused for a file an open pull request
// holds is recorded on its start, with the pull request and the file, from
// Mergepace's own answer; a grant is recorded too. A caller with no start
// ID in its name, or no holder, records nothing.
func TestClaimNotesRefusalOnTheStart(t *testing.T) {
	t.Parallel()
	f := ownFake()
	f.open = append(f.open, samePull(40, "claude/39-other", "claude[bot]", 39))
	f.files[40] = []string{"internal/web/merge.go", "docs/other.md"}
	r := newRouter(t, f)
	clock := now
	r.Now = func() time.Time { return clock }
	var notes startClaims
	r.NoteStartClaim = notes.note
	ctx := WithHolder(context.Background(), "acct:7")

	res, err := r.Claim(ctx, "acme/app", "octo/builder-b-s-0123abcd", "#35", []string{"internal/web/merge.go", "docs/other.md"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Conflict {
		t.Fatalf("got %+v, want a conflict with PR #40", res)
	}
	want := noted{"acme/app", "s-0123abcd", "acct:7", "#35", StartClaim{HeldBy: 40, File: "docs/other.md"}}
	if got := notes.take(); len(got) != 1 || got[0] != want {
		t.Fatalf("noted %+v, want %+v", got, want)
	}

	// No start ID in the name, or no holder: nothing is noted.
	if _, err := r.Claim(ctx, "acme/app", "octo/builder-b", "#35", []string{"docs/other.md"}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Claim(context.Background(), "acme/app", "octo/builder-b-s-0123abcd", "#35", []string{"docs/other.md"}); err != nil {
		t.Fatal(err)
	}
	if got := notes.take(); len(got) != 0 {
		t.Fatalf("noted %+v for a caller without a start ID or holder", got)
	}

	// Granted: noted as granted.
	res, err = r.Claim(ctx, "acme/app", "octo/builder-b-s-0123abcd", "#35", []string{"internal/web/merge.go"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned {
		t.Fatalf("got %+v, want assigned", res)
	}
	if got := notes.take(); len(got) != 1 || got[0].c != (StartClaim{Granted: true}) || got[0].id != "s-0123abcd" {
		t.Fatalf("noted %+v, want the grant", got)
	}
}

// #3561 noted a claim refused because main is broken. Since a red main
// stops merges, not work (#3939), a start's claim on another task is
// granted while main is red, and noted as granted: the dispatcher's
// "waiting for main" hold (Start.HeldMain) is no longer made.
func TestClaimWhileMainIsRedIsNotedGranted(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	var notes startClaims
	r.NoteStartClaim = notes.note
	ctx := WithHolder(context.Background(), "acct:7")
	res, err := r.Claim(ctx, "acme/app", "builder-1-s-00aa11bb", "fix-css", []string{"web/src/app.css"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned {
		t.Fatalf("got %+v, want it granted while main is red", res)
	}
	if got := notes.take(); len(got) != 1 || got[0].c != (StartClaim{Granted: true}) || got[0].task != "fix-css" {
		t.Fatalf("noted %+v, want the grant", got)
	}
}

// Only a grant, a pull request or another agent's claim holding files, a
// broken main and a task held for a person are worth noting (#4393): the
// pace target, a task that couldn't be read or anything else leaves the
// start counted as before.
func TestStartClaimOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		res  Result
		want StartClaim
		ok   bool
	}{
		{"pull request", Result{Status: Conflict, Skipped: []Skip{{With: "PR #12", Kind: SkipFiles, Blockers: []string{"#12"}, Conflicts: []string{"a.go ↔ a_test.go"}}}}, StartClaim{HeldBy: 12, File: "a.go"}, true},
		{"another agent's claim", Result{Status: Conflict, Skipped: []Skip{{With: "octo/b on #318", Kind: SkipFiles, Blockers: []string{"#318"}, Conflicts: []string{"a.go ↔ a_test.go"}}}}, StartClaim{HeldClaim: "#318", File: "a.go"}, true},
		{"claim of another task than its blocker", Result{Status: Conflict, Skipped: []Skip{{With: "octo/b on #318", Kind: SkipFiles, Blockers: []string{"#319"}}}}, StartClaim{}, false},
		{"held for a person", Result{Status: Wait, Why: NoFreeTask, Skipped: []Skip{{Task: "#35", Kind: SkipNeedsPerson}}}, StartClaim{HeldPerson: true}, true},
		{"task couldn't be read", Result{Status: Wait, Why: NoFreeTask}, StartClaim{}, false},
		{"mismatched blocker", Result{Status: Conflict, Skipped: []Skip{{With: "PR #12", Kind: SkipFiles, Blockers: []string{"#13"}}}}, StartClaim{}, false},
		{"task held", Result{Status: Conflict, Skipped: []Skip{{With: "octo/b on #35"}}}, StartClaim{}, false},
		{"pace (#816)", Result{Status: Wait, Why: PaceReached}, StartClaim{HeldPace: true}, true},
		{"main", Result{Status: Wait, Why: MainBroken}, StartClaim{MainBroken: true}, true},
	} {
		got, ok := startClaimOf(tc.res)
		if got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %+v, %v; want %+v, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// #4393: a fix builder's claim refused because another agent's claim
// holds a file it asked for is recorded on its start, with that claim's
// task and the file.
func TestClaimNotesOtherClaimOnTheStart(t *testing.T) {
	t.Parallel()
	r := newRouter(t, ownFake())
	var notes startClaims
	r.NoteStartClaim = notes.note
	ctx := WithHolder(context.Background(), "acct:7")
	if res, err := r.Claim(context.Background(), "acme/app", "octo/builder-a", "#36", []string{"internal/store/repoids.go"}); err != nil || res.Status != Assigned {
		t.Fatalf("first claim: %+v %v", res, err)
	}
	res, err := r.Claim(ctx, "acme/app", "octo/builder-b-s-0123abcd", "#35", []string{"internal/web/merge.go", "internal/store/repoids.go"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Conflict {
		t.Fatalf("got %+v, want a conflict with the claim on #36", res)
	}
	want := noted{"acme/app", "s-0123abcd", "acct:7", "#35", StartClaim{HeldClaim: "#36", File: "internal/store/repoids.go"}}
	if got := notes.take(); len(got) != 1 || got[0] != want {
		t.Fatalf("noted %+v, want %+v", got, want)
	}
}

// #4393: a fix builder's claim refused because its task is held for a
// person is recorded on its start, and HeldForPerson tells the dispatcher
// whether it still is: allowed on Today, it no longer is.
func TestClaimNotesHeldForPersonOnTheStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := ideasFake()
	r := ideasRouter(t, f, config.IdeasDecide)
	var notes startClaims
	r.NoteStartClaim = notes.note
	res, err := r.Claim(WithHolder(ctx, "acct:7"), "acme/app", "octo/builder-b-s-0123abcd", "#40", []string{".github/workflows/ci.yml"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Wait || res.Lease != nil {
		t.Fatalf("got %+v, want held for a person", res)
	}
	want := noted{"acme/app", "s-0123abcd", "acct:7", "#40", StartClaim{HeldPerson: true}}
	if got := notes.take(); len(got) != 1 || got[0] != want {
		t.Fatalf("noted %+v, want %+v", got, want)
	}

	got, err := r.HeldForPerson(ctx, "acme/app", []string{"#40", "#42", "#99"})
	if err != nil || len(got) != 1 || !got["#40"] {
		t.Fatalf("held for a person: %v %v, want #40 only", got, err)
	}
	// Allowed for its Paths line: no longer held.
	allowed := ideasRouter(t, ideasFake(), config.IdeasDecide)
	allowed.TaskAllows = func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"#40": PathsKey([]string{".github/**"})}, nil
	}
	if got, err := allowed.HeldForPerson(ctx, "acme/app", []string{"#40"}); err != nil || len(got) != 0 {
		t.Fatalf("after the allow: %v %v, want none", got, err)
	}
	// Ideas below decide holds nothing.
	ask := ideasRouter(t, ideasFake(), config.IdeasAsk)
	if got, err := ask.HeldForPerson(ctx, "acme/app", []string{"#40"}); err != nil || len(got) != 0 {
		t.Fatalf("ideas at ask: %v %v, want none", got, err)
	}
}

// #5040: a fixer for a "Part of #35" pull request has the start's task
// "#35", but its builder claims the pull request's branch name. The refusal
// is recorded under the start's task too, so the dispatcher holds the next
// start; a claim on an unrelated branch is recorded under that name only.
func TestClaimByBranchNotesRefusalUnderPartOfTask(t *testing.T) {
	t.Parallel()
	f := ownFake()
	own := samePull(41, "claude/35-part", "claude[bot]")
	own.PartOf = []int{35}
	f.open = append(f.open, own, samePull(40, "claude/39-other", "claude[bot]", 39))
	f.files[41] = []string{"internal/web/a.go"}
	f.files[40] = []string{"docs/other.md"}
	r := newRouter(t, f)
	var notes startClaims
	r.NoteStartClaim = notes.note
	ctx := WithHolder(context.Background(), "acct:7")

	res, err := r.Claim(ctx, "acme/app", "octo/builder-b-s-0123abcd", "claude/35-part", []string{"internal/web/a.go", "docs/other.md"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Conflict {
		t.Fatalf("got %+v, want a conflict with PR #40", res)
	}
	got := notes.take()
	tasks := map[string]StartClaim{}
	for _, n := range got {
		tasks[n.task] = n.c
	}
	want := StartClaim{HeldBy: 40, File: "docs/other.md"}
	if len(got) != 2 || tasks["claude/35-part"] != want || tasks["#35"] != want {
		t.Fatalf("noted %+v, want the refusal under the branch and #35", got)
	}

	// A branch that is nobody's own pull request: its name only.
	if _, err := r.Claim(ctx, "acme/app", "octo/builder-b-s-0123abcd", "no-such-branch", []string{"docs/other.md"}); err != nil {
		t.Fatal(err)
	}
	if got := notes.take(); len(got) != 1 || got[0].task != "no-such-branch" {
		t.Fatalf("noted %+v, want the branch name only", got)
	}
}
