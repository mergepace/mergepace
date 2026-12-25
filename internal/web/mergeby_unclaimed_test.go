package web

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/route"
)

// recentBuilderSite is builderSite with the builder's claim among the recent
// events too, as a claim given two hours ago is.
func recentBuilderSite(t *testing.T) (*Server, *prHost) {
	t.Helper()
	app, h := builderSite(t, 7)
	app.Events.Add(events.Event{At: time.Now(), Repo: "acme/app", Kind: events.ClaimGranted, Agent: "sam/builder-1", Task: "#3176", MakerID: 7, Maker: "sam"})
	return app, h
}

// A pull request an agent's account opened that says "Refs #N" names no task
// (#5172): Mergepace doesn't merge it, and says why where held merges show.
func TestMergepaceHoldsAPullRequestThatNamesNoClaimedTask(t *testing.T) {
	t.Parallel()

	app, h := recentBuilderSite(t)
	h.mu.Lock()
	h.body = "Refs #3176"
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	if line := heldLine(t, app); !strings.Contains(line, unclaimedWhy) {
		t.Fatalf("held line %q doesn't say why", line)
	}
}

// An agent's branch (byAgent) with no claim is held with the reason too.
func TestMergepaceHoldsAnAgentBranchWithNoClaim(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	if line := heldLine(t, app); !strings.Contains(line, unclaimedWhy) {
		t.Fatalf("held line %q doesn't say why", line)
	}
}

// Once the description names the claimed task, the next check merges it:
// nothing was marked tried, and the reason goes.
func TestMergepaceMergesOnceTheDescriptionNamesTheTask(t *testing.T) {
	t.Parallel()

	app, h := recentBuilderSite(t)
	h.mu.Lock()
	h.body = "Refs #3176"
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	h.mu.Lock()
	h.body = "Part of #3176"
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); !reflect.DeepEqual(got, []string{"PUT squash abc123"}) {
		t.Fatalf("merges: %v", got)
	}
	if line := heldLine(t, app); strings.Contains(line, unclaimedWhy) {
		t.Fatalf("still held: %q", line)
	}
}

// A pull request that names its task, which nobody claimed yet (a person's
// chat opened it before the task was allowed, #1084), is held saying what
// is missing: the claim, maybe after an Allow on Today, not a named task.
func TestMergepaceHoldSaysTheNamedTaskIsntClaimed(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	h.mu.Lock()
	h.body = "Closes #1027"
	h.mu.Unlock()
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	line := heldLine(t, app)
	if strings.Contains(line, "names no task") || !strings.Contains(line, "it names #1027, but no agent claimed that task") || !strings.Contains(line, "Needs you") {
		t.Fatalf("held line %q doesn't say the task isn't claimed", line)
	}
	if !isUnclaimedWhy(unclaimedNamedWhy([]string{"fix/x", "#1027"})) {
		t.Fatal("isUnclaimedWhy doesn't tell the named wording")
	}
	for _, c := range []struct {
		tasks []string
		want  string
	}{
		{nil, ""},
		{[]string{"fix/x", "LIN-482"}, ""},
		{[]string{"fix/x", "#4", "#4"}, "it names #4, but no agent claimed that task"},
		{[]string{"#4", "#5"}, "it names #4, #5, but no agent claimed those tasks"},
	} {
		if got := unclaimedNamedWhy(c.tasks); (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
			t.Errorf("unclaimedNamedWhy(%q) = %q, want %q in it", c.tasks, got, c.want)
		}
	}
}

// A person's pull request with no claim in the repository gets no line, and
// the code host isn't asked about its author.
func TestMergepaceSaysNothingForAPersonsPullRequest(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	h.mu.Lock()
	h.ref, h.author, h.authorID, h.body = "feature/mine", "sam", 7, "Refs #3176"
	h.headRepo, h.baseRepo = `{"full_name":"acme/app"}`, `{"full_name":"acme/app"}`
	h.mu.Unlock()
	ans := ownClaimAnswer()
	ans.tasks = []string{"feature/mine"}
	if app.unclaimedAgentPull(context.Background(), ans) {
		t.Fatal("a person's pull request would get the reason")
	}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	if line := heldLine(t, app); strings.Contains(line, unclaimedWhy) {
		t.Fatalf("held line %q", line)
	}
}

// trackerLookup is a task tracker with no tasks: connected says
// whether a repository is connected to it, err that it can't be looked up.
type trackerLookup struct {
	connected bool
	err       error
}

func (trackerLookup) Name() string { return "tracker" }
func (trackerLookup) Tasks(context.Context, string) ([]route.Task, error) {
	return nil, nil
}
func (trackerLookup) Owns(ref string) bool                       { return strings.HasPrefix(ref, "LIN-") }
func (trackerLookup) Done(context.Context, string, string) error { return nil }
func (f trackerLookup) Connected(context.Context, string) (bool, error) {
	return f.connected, f.err
}

// In a repository connected to a task tracker, the hold names the form of
// the tracker's tasks too (#874), and it still counts as the unclaimed
// hold (a person merges it, so it isn't brought up to date).
func TestMergepaceHoldNamesTheTrackersForm(t *testing.T) {
	t.Parallel()

	app, h := unclaimedSite(t, true)
	settleBackground(t, app)
	app.Router.TaskSources = []route.TaskSource{route.GitHubIssues{}, trackerLookup{connected: true}}
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	line := heldLine(t, app)
	if !strings.Contains(line, unclaimedTrackerWhy) || !strings.Contains(line, `"Fixes LIN-482"`) {
		t.Fatalf("held line %q doesn't name the tracker's form", line)
	}
	if !isUnclaimedWhy(unclaimedTrackerWhy) || !isUnclaimedWhy(unclaimedWhy) || isUnclaimedWhy(heldClaimsWhy) {
		t.Fatal("isUnclaimedWhy doesn't tell the unclaimed hold")
	}
}

// Which wording: the tracker's form only when a tracker is connected to the
// repository, or when that can't be looked up.
func TestUnclaimedWhyFor(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name string
		srcs []route.TaskSource
		want string
	}{
		{"no sources", nil, unclaimedWhy},
		{"GitHub issues only", []route.TaskSource{route.GitHubIssues{}}, unclaimedWhy},
		{"tracker not connected", []route.TaskSource{route.GitHubIssues{}, trackerLookup{}}, unclaimedWhy},
		{"tracker connected", []route.TaskSource{trackerLookup{connected: true}}, unclaimedTrackerWhy},
		{"can't be looked up", []route.TaskSource{trackerLookup{err: errors.New("down")}}, unclaimedTrackerWhy},
	} {
		if got := unclaimedWhyFor(context.Background(), &route.Router{TaskSources: c.srcs}, "acme/app"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	if got := unclaimedWhyFor(context.Background(), nil, "acme/app"); got != unclaimedWhy {
		t.Errorf("no router: %q", got)
	}
}
