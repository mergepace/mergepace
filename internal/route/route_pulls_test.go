package route

import (
	"context"
	"fmt"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #2522: a pull request on a fix/... branch whose task an agent claimed
// through Mergepace counts as an agent's for the board (OpenPulls) and, green
// with nobody on it, in Unreviewed, through Router.AgentPull. Without the
// hook only replay.IsAgent decides, as before.
func TestAgentPullHook(t *testing.T) {
	read := func(hook bool) *snapshot {
		f := baseFake()
		p := samePull(1, "fix/thing", "alice", 10)
		p.Head.SHA = "aaaaaaaaaaaa1"
		f.open = []github.PullRequest{p}
		cf := &commitFake{fake: f, state: map[string]string{"aaaaaaaaaaaa1": github.ChecksPassing}}
		r := newRouter(t, f)
		r.Src = cf
		r.Events = &events.Log{}
		if hook {
			r.AgentPull = func(_ context.Context, _ string, p codehost.Change, _ config.Config) bool {
				return p.Head == "fix/thing"
			}
		}
		snap, err := r.readSnapshot(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	if s := read(false); s.signals.OpenPulls != 0 || s.signals.Unreviewed != 0 {
		t.Fatalf("without the hook: OpenPulls %d, Unreviewed %d, want 0, 0", s.signals.OpenPulls, s.signals.Unreviewed)
	}
	if s := read(true); s.signals.OpenPulls != 1 || s.signals.Unreviewed != 1 {
		t.Fatalf("with the hook: OpenPulls %d, Unreviewed %d, want 1, 1", s.signals.OpenPulls, s.signals.Unreviewed)
	}
}

func TestUnreviewedSignal(t *testing.T) {
	f := baseFake()
	mk := func(n int, sha string) github.PullRequest {
		p := samePull(n, fmt.Sprintf("claude/%d-x", n), "claude[bot]", n)
		p.Head.SHA = sha
		return p
	}
	f.open = []github.PullRequest{
		mk(1, "aaaaaaaaaaaa1"), // green, nobody on it: counted
		mk(2, "bbbbbbbbbbbb2"), // tests still running
		mk(3, "cccccccccccc3"), // green, handed to a reviewer
		mk(4, "dddddddddddd4"), // green, a reviewer start not called in yet
		mk(5, "eeeeeeeeeeee5"), // green, a verdict on it
		mk(6, "ffffffffffff6"), // green, a start that failed: counted
	}
	f.open = append(f.open, samePull(7, "feature", "alice", 70)) // not an agent's
	f.open[len(f.open)-1].Head.SHA = "gggggggggggg7"
	cf := &commitFake{fake: f, state: map[string]string{
		"aaaaaaaaaaaa1": github.ChecksPassing, "bbbbbbbbbbbb2": github.ChecksPending,
		"cccccccccccc3": github.ChecksPassing, "dddddddddddd4": github.ChecksPassing,
		"eeeeeeeeeeee5": github.ChecksPassing, "ffffffffffff6": github.ChecksPassing,
		"gggggggggggg7": github.ChecksPassing,
	}}
	r := newRouter(t, f)
	r.Src = cf
	r.Events = &events.Log{}
	r.Events.Add(dispatch.HandoutEvent("acme/app", dispatch.Handout{PR: 3, Head: "cccccccccccc3", StartID: "s-1", At: now}))
	r.Events.Add(events.Event{At: now, Repo: "acme/app", Kind: events.Review, PR: 5, Agent: "rev", Detail: "approved eeeeeeeeeeee"})
	r.HeadStarts = func(_ context.Context, _ string, heads []string) ([]launcher.Start, error) {
		return []launcher.Start{
			{Role: launcher.RoleReviewer, Rule: string(dispatch.RuleReview), PR: 4, Head: "dddddddddddd4", Result: launcher.ResultSent},
			{Role: launcher.RoleReviewer, Rule: string(dispatch.RuleReview), PR: 6, Head: "ffffffffffff6", Result: launcher.ResultFailed},
		}, nil
	}
	snap, err := r.readSnapshot(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.signals.Unreviewed; got != 2 {
		t.Fatalf("Unreviewed = %d, want 2 (pull requests 1 and 6)", got)
	}
	if snap.signals.OpenPulls != 6 {
		t.Fatalf("OpenPulls = %d, want 6", snap.signals.OpenPulls)
	}
	// A green head is read once; the pending one again.
	before := cf.reads
	if _, err := r.readSnapshot(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if cf.reads-before != 1 {
		t.Fatalf("second snapshot read %d heads' checks, want 1 (only the pending one)", cf.reads-before)
	}
}

// #1647: only a review from an account the merge rules count ends a pull
// request's wait for a reviewer in the pace signals. A drive-by review
// leaves it waiting; a write-access or trusted reviewer's review, one
// whose access can't be found out, and an approval through Mergepace end
// it. Without the hook every review counts, as before. The hook is asked
// once per snapshot, for the reviews' authors only.
func TestUnreviewedSignalReviewAccess(t *testing.T) {
	t.Parallel()

	heads := map[int]string{1: "aaaaaaaaaaaa1", 2: "bbbbbbbbbbbb2", 3: "cccccccccccc3", 4: "dddddddddddd4", 5: "eeeeeeeeeeee5"}
	setup := func(hook func(ctx context.Context, repo string, logins []string) dispatch.ReviewCounts) *Router {
		f := baseFake()
		state := map[string]string{}
		for n := 1; n <= 5; n++ {
			p := samePull(n, fmt.Sprintf("claude/%d-x", n), "claude[bot]", n)
			p.Head.SHA = heads[n]
			f.open = append(f.open, p)
			state[heads[n]] = github.ChecksPassing
		}
		r := newRouter(t, f)
		r.Src = &commitFake{fake: f, state: state}
		r.Events = &events.Log{}
		review := func(pr int, who string) {
			r.Events.Add(events.Event{At: now, Repo: "acme/app", Kind: events.Review, PR: pr, Agent: who, Detail: "approved " + heads[pr][:12]})
		}
		review(1, "passer-by") // the attack: still waiting
		review(2, "maintainer")
		review(3, "Helper[bot]") // a trusted reviewer
		review(4, "flaky")       // access can't be found out
		r.Events.Add(events.Event{At: now, Repo: "acme/app", Kind: events.Approved, PR: 5, Agent: "rev", Detail: heads[5]})
		r.ReviewCounts = hook
		return r
	}
	unreviewed := func(r *Router) int {
		snap, err := r.readSnapshot(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		return snap.signals.Unreviewed
	}

	var asked [][]string
	r := setup(func(_ context.Context, repo string, logins []string) dispatch.ReviewCounts {
		asked = append(asked, logins)
		return func(login string, pr int) bool {
			// As web.PaceReviewCounts answers: a writer, a trusted
			// reviewer and an unknown account count; a reader doesn't.
			if pr <= 0 {
				t.Errorf("counts(%s) without its pull request", login)
			}
			return login != "passer-by"
		}
	})
	if got := unreviewed(r); got != 1 {
		t.Fatalf("Unreviewed = %d, want 1 (the drive-by review on #1)", got)
	}
	if len(asked) != 1 || len(asked[0]) != 4 {
		t.Fatalf("hook asked %v, want once for the 4 reviews' authors", asked)
	}
	if got := unreviewed(setup(nil)); got != 0 {
		t.Fatalf("without the hook Unreviewed = %d, want 0 (every review counts)", got)
	}
}

// #1418 item 9: OpenPulls hands out copies: changing a pull request's labels
// in the answer leaves the snapshot alone.
func TestOpenPullsClonesLabels(t *testing.T) {
	f := baseFake()
	f.open = []github.PullRequest{{Number: 7, Labels: []github.Label{{Name: "needs-answer"}}}}
	r := newRouter(t, f)
	first, err := r.OpenChanges(context.Background(), "acme/app")
	if err != nil || len(first) != 1 || len(first[0].Labels) != 1 {
		t.Fatalf("%v %v", first, err)
	}
	first[0].Labels[0] = "changed"
	again, _ := r.OpenChanges(context.Background(), "acme/app")
	if again[0].Labels[0] != "needs-answer" {
		t.Errorf("the snapshot's label changed to %q", again[0].Labels[0])
	}
}
