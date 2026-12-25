package web

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
)

// Mergepace merges only the work of a task an agent claimed through
// Mergepace (#500): a claude/x branch nobody claimed isn't merged, while
// can_merge's answer stays "allowed".
func TestMergepaceMergesOnlyClaimedTasks(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("nobody claimed it: merged %v", got)
	}
	if ans, err := app.decideMerge(context.Background(), "acme/app", 42); err != nil || !ans.Allowed {
		t.Fatalf("the rules' answer changed: %+v, %v", ans.Decision, err)
	}

	// A claim of another task, or a claim given back without the grant,
	// doesn't count.
	app, h = unclaimedSite(t, true)
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "b1", Task: "#9"})
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/other", Kind: events.ClaimGranted, Agent: "b1", Task: "claude/x"})
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimReleased, Agent: "b1", Task: "claude/x"})
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("another task's claim: merged %v", got)
	}
}

// The claim counts from the recent events or from the saved claim history
// alone, by the issue the pull request closes or by its branch.
func TestMergepaceMergesClaimedTasks(t *testing.T) {
	t.Parallel()

	// A recent claim of the issue it closes.
	app, h := unclaimedSite(t, true)
	h.mu.Lock()
	h.body = "Closes #7"
	h.mu.Unlock()
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1", Task: "#7"})
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("recent claim: %v", got)
	}

	// Only in the saved history (a restart since).
	app, h = unclaimedSite(t, true)
	h.mu.Lock()
	h.body = "Fixes #7"
	h.mu.Unlock()
	var asked []string
	app.TaskClaims = func(_ context.Context, repo string, tasks []string) ([]events.Event, error) {
		asked = tasks
		return []events.Event{{Repo: repo, Kind: events.ClaimGranted, Agent: "builder-1", Task: "#7"}}, nil
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("saved claim: %v (asked for %v)", got, asked)
	}

	// No task ref: its branch was claimed (claim_task with the branch name).
	app, h = unclaimedSite(t, true)
	app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) {
		return []events.Event{{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-1", Task: "Claude/X"}}, nil
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("claimed branch: %v", got)
	}
}

// Fail closed: without the claim history (no database, or an error)
// Mergepace doesn't merge, and the next check asks again.
func TestMergepaceMergesNeedsTheClaimHistory(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	app.TaskClaims = nil
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("no database: merged %v", got)
	}

	app, h = unclaimedSite(t, true)
	asks := 0
	down := true
	app.TaskClaims = func(_ context.Context, repo string, _ []string) ([]events.Event, error) {
		asks++
		if down {
			return nil, errors.New("database down")
		}
		return []events.Event{{Repo: repo, Kind: events.ClaimGranted, Agent: "builder-1", Task: "claude/x"}}, nil
	}
	ans := mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true, tasks: []string{"claude/x"}}
	app.mergeAllowed(context.Background(), ans)
	app.mergeAllowed(context.Background(), ans)
	if got := merges(h); len(got) != 0 || asks != 2 {
		t.Fatalf("history down: merged %v, asked %d times", got, asks)
	}
	down = false
	app.mergeAllowed(context.Background(), ans)
	if got := merges(h); len(got) != 1 {
		t.Fatalf("history back: merged %v", got)
	}
}

// A pull request with no task at all (no branch, nothing it closes) is
// never merged, and the history isn't asked.
func TestMergeAllowedNoTask(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) {
		t.Fatal("asked the history for no task")
		return nil, nil
	}
	app.mergeAllowed(context.Background(), mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", Decision: mergeAnswerAllowed(), byAgent: true, changesKnown: true})
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
}

// builderSite is unclaimedSite with #42 opened by sam (account 7) on a
// fix/... branch (not an agent's by name) in acme/app itself, fixing #3176.
// Its task's claim isn't among the recent events any more (only its
// release is): the saved claim history has it, made by maker.
func builderSite(t *testing.T, maker int64) (*Server, *prHost) {
	t.Helper()
	app, h := unclaimedSite(t, true)
	h.mu.Lock()
	h.ref, h.author, h.authorID, h.body = "fix/3176-first-run-cache", "sam", 7, "Fixes #3176"
	h.headRepo, h.baseRepo = `{"full_name":"acme/app"}`, `{"full_name":"acme/app"}`
	h.mu.Unlock()
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimReleased, Agent: "sam/builder-1", Task: "#3176"})
	app.TaskClaims = func(_ context.Context, repo string, tasks []string) ([]events.Event, error) {
		return []events.Event{{At: time.Now().Add(-6 * time.Hour), Repo: repo, Kind: events.ClaimGranted, Agent: "sam/builder-1", Task: "#3176", MakerID: maker, Maker: "sam"}}, nil
	}
	return app, h
}

// A builder that claims through Mergepace and opens its pull request on a
// branch without an agent's prefix (#3331): Mergepace merges it once
// allowed, though the claim is older than the recent events and released,
// and says it does (mergesItself).
func TestMergepaceMergesItsAuthorsClaimedTask(t *testing.T) {
	t.Parallel()

	app, h := builderSite(t, 7)
	ans, err := app.decideMerge(context.Background(), "acme/app", 42)
	if err != nil || !ans.Allowed || ans.byAgent {
		t.Fatalf("decision: allowed %v, byAgent %v, %v (%s)", ans.Allowed, ans.byAgent, err, ans.Why)
	}
	if !app.mergesItself(context.Background(), ans) {
		t.Error("mergesItself = false for its author's claimed task")
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges: %v", got)
	}
}

// Nothing gets looser: a pull request on such a branch whose task another
// account claimed, or a claim with no known maker, or one from a fork (or
// whose branch's repository or author isn't known) is never merged by
// Mergepace, and mergesItself says so.
func TestMergepaceMergesNotOthersClaims(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		maker int64
		host  func(h *prHost)
	}{
		"another account's claim":   {maker: 8},
		"no known maker":            {maker: 0},
		"from a fork":               {maker: 7, host: func(h *prHost) { h.headRepo = `{"full_name":"sam/app"}` }},
		"branch repository unknown": {maker: 7, host: func(h *prHost) { h.headRepo = "" }},
		"author unknown":            {maker: 7, host: func(h *prHost) { h.authorID = 0 }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := builderSite(t, c.maker)
			if c.host != nil {
				h.mu.Lock()
				c.host(h)
				h.mu.Unlock()
			}
			ans := ownClaimAnswer()
			if app.mergesItself(context.Background(), ans) {
				t.Error("mergesItself = true")
			}
			app.mergeAllowed(context.Background(), ans)
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := merges(h); len(got) != 0 {
				t.Fatalf("merged %v", got)
			}
		})
	}
}

// ownClaimAnswer is an allowed answer about builderSite's #42.
func ownClaimAnswer() mergeAnswer {
	return mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: "passing", Decision: mergeAnswerAllowed(), changesKnown: true, tasks: []string{"fix/3176-first-run-cache", "#3176"}}
}

// Fail closed: when the pull request can't be read for its author, or the
// claim history can't be read, Mergepace doesn't merge, nothing is marked
// tried, and the next check merges once they can be read.
func TestMergepaceMergesItsAuthorsClaimNeedsReads(t *testing.T) {
	t.Parallel()

	app, h := builderSite(t, 7)
	h.mu.Lock()
	h.fail = 1000
	h.mu.Unlock()
	app.mergeAllowed(context.Background(), ownClaimAnswer())
	if got := merges(h); len(got) != 0 {
		t.Fatalf("pull request unreadable: merged %v", got)
	}
	h.mu.Lock()
	h.fail = 0
	h.mu.Unlock()

	saved := app.TaskClaims
	app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) {
		return nil, errors.New("database down")
	}
	if app.mergesItself(context.Background(), ownClaimAnswer()) {
		t.Error("history down: mergesItself = true")
	}
	app.mergeAllowed(context.Background(), ownClaimAnswer())
	if got := merges(h); len(got) != 0 {
		t.Fatalf("history down: merged %v", got)
	}
	app.TaskClaims = saved
	app.mergeAllowed(context.Background(), ownClaimAnswer())
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("readable again: %v", got)
	}
}

// A pull request Mergepace merges through its author's claim (#3331), held
// by the merges-per-hour cap, counts in the board's held reason (#3423); a
// person's pull request with no claim doesn't.
func TestMergesWaitingCountsAuthorsClaim(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		maker int64
		want  int
	}{
		"author claimed it":     {maker: 7, want: 1},
		"another account's":     {maker: 8, want: 0},
		"no claim by an author": {maker: 0, want: 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			app, h := builderSite(t, c.maker)
			setBrake(t, app, 2, "")
			now := time.Now()
			app.Now = func() time.Time { return now }
			app.Events.Add(events.Event{At: now.Add(-50 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 40, Detail: "agent claude/a"})
			app.Events.Add(events.Event{At: now.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "agent claude/b"})
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := merges(h); len(got) != 0 {
				t.Fatalf("merged over the cap: %v", got)
			}
			if got := app.mergesWaiting("acme/app", []route.InFlight{{PR: 42}}); got != c.want {
				t.Fatalf("mergesWaiting = %d, want %d", got, c.want)
			}
		})
	}
}

// A re-kept decision for the same head keeps authorClaimed, so the held
// reason still counts it; a new head starts over (#3423).
func TestKeepAnswerCarriesAuthorClaimed(t *testing.T) {
	t.Parallel()

	app, h := builderSite(t, 7)
	setBrake(t, app, 2, "")
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.Events.Add(events.Event{At: now.Add(-50 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 40, Detail: "agent claude/a"})
	app.Events.Add(events.Event{At: now.Add(-20 * time.Minute), Repo: "acme/app", Kind: events.PRMerged, PR: 41, Detail: "agent claude/b"})
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged over the cap: %v", got)
	}
	flight := []route.InFlight{{PR: 42}}
	if got := app.mergesWaiting("acme/app", flight); got != 1 {
		t.Fatalf("mergesWaiting = %d, want 1", got)
	}
	kept, _, ok := app.keptDecision("acme/app", 42)
	if !ok || !kept.authorClaimed {
		t.Fatalf("kept decision: ok=%v authorClaimed=%v", ok, kept.authorClaimed)
	}

	fresh := kept
	fresh.authorClaimed = false
	app.keepAnswer(fresh)
	if got := app.mergesWaiting("acme/app", flight); got != 1 {
		t.Fatalf("after re-keeping the same head: mergesWaiting = %d, want 1", got)
	}

	newHead := kept
	newHead.authorClaimed = false
	newHead.Head = "newhead"
	app.keepAnswer(newHead)
	if got := app.mergesWaiting("acme/app", flight); got != 0 {
		t.Fatalf("after a new head: mergesWaiting = %d, want 0", got)
	}
}

// trackerClaim is a claim of a tracker's task LIN-482 made with the key of
// account maker, saved in the claim history only.
func trackerClaim(app *Server, maker int64) {
	app.TaskClaims = func(_ context.Context, repo string, tasks []string) ([]events.Event, error) {
		return []events.Event{{At: time.Now().Add(-time.Hour), Repo: repo, Kind: events.ClaimGranted, Agent: "sam/builder-1", Task: "LIN-482", MakerID: maker, Maker: "sam"}}, nil
	}
}

// A pull request that finishes a tracker's task ("Fixes LIN-482", in any
// form route.ClosingRefs reads) is merged as one that says "Fixes #12" is
// (#874): from an agent's branch when an agent claimed it, and from any
// branch when its own author's key claimed it.
func TestMergepaceMergesATrackersTask(t *testing.T) {
	t.Parallel()

	for _, body := range []string{"Fixes LIN-482", "closes: lin-482", "Done LIN-482.", "Resolved LIN-482: the login page"} {
		t.Run("agent's branch/"+body, func(t *testing.T) {
			t.Parallel()
			app, h := unclaimedSite(t, true)
			h.mu.Lock()
			h.body = body
			h.mu.Unlock()
			trackerClaim(app, 0)
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
				t.Fatalf("merges: %v", got)
			}
		})
		t.Run("author's key/"+body, func(t *testing.T) {
			t.Parallel()
			app, h := builderSite(t, 7)
			h.mu.Lock()
			h.body = body
			h.mu.Unlock()
			trackerClaim(app, 7)
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
				t.Fatalf("merges: %v", got)
			}
		})
	}
}

// Nothing else gets merged by a tracker's ref (#874): words that name no
// claimed task, a ref that isn't a closing one, another account's claim
// and a fork's pull request count for nothing.
func TestMergepaceMergesNoOtherTrackersTask(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		agent bool // an agent's branch (else sam's fix/... branch)
		body  string
		maker int64
		host  func(h *prHost)
	}{
		"words, not a task":             {agent: true, body: "Fixes the login bug (LIN-482 is related)"},
		"not a closing word":            {agent: true, body: "Refs LIN-482"},
		"another task":                  {agent: true, body: "Fixes LIN-483"},
		"another account's claim":       {body: "Fixes LIN-482", maker: 8},
		"no known maker":                {body: "Fixes LIN-482"},
		"from a fork":                   {body: "Fixes LIN-482", maker: 7, host: func(h *prHost) { h.headRepo = `{"full_name":"sam/app"}` }},
		"words, on its author's branch": {body: "Fixes the bug", maker: 7},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var app *Server
			var h *prHost
			if c.agent {
				app, h = unclaimedSite(t, true)
			} else {
				app, h = builderSite(t, c.maker)
			}
			h.mu.Lock()
			h.body = c.body
			if c.host != nil {
				c.host(h)
			}
			h.mu.Unlock()
			trackerClaim(app, c.maker)
			app.runCheck(context.Background(), "acme/app", 42, 0)
			if got := merges(h); len(got) != 0 {
				t.Fatalf("merged %v", got)
			}
		})
	}
}
