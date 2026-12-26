package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/hostsource"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
)

var _ builtElsewhere = (*hostsource.Repo)(nil)

// approvedRepo is changeRepo with reviews: octo opened change 5, and someone on
// its host reviewed it.
type approvedRepo struct {
	changeRepo
	by, sha string
	unsure  bool // not everyone who made it can be told
	built   func(claimed []int64) hostsource.Built
}

func (r approvedRepo) Reviews(context.Context, int) ([]codehost.Review, error) {
	return []codehost.Review{{AccountID: "7", Login: r.by, Verdict: codehost.Approve, SHA: r.sha}}, nil
}

func (r approvedRepo) Makers(context.Context, int) ([]string, error) {
	if r.unsure {
		return []string{"octo"}, codehost.ErrMakersUnknown
	}
	return []string{"octo", "pusher"}, nil
}

func (r approvedRepo) BuiltBy(_ context.Context, _ int, claimed []int64) (hostsource.Built, error) {
	return r.built(claimed), nil
}

const awayRepo = "forge.example:acme/web"

// decidedElsewhere is whether change 5 of r may merge under p. User 9 of the
// main host, there named ben, claimed its files.
func decidedElsewhere(t *testing.T, p mergerule.Policy, r approvedRepo, through ...approvals.Approval) bool {
	t.Helper()
	app, hits := appCountingHost(t)
	app.Config.Merge = p
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: app.GitHub, Leases: leases, Config: app.Config, Now: time.Now, SourceOf: func(string) route.Source { return r }}
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	app.KeyClaimed = app.AgentClaimed
	app.TaskClaims = func(context.Context, string, []string) ([]events.Event, error) { return nil, nil }
	app.Events.UseClaims(savedClaims{})
	app.Events.Add(events.Event{Kind: events.ClaimGranted, Repo: awayRepo, Task: "feat", Agent: "ben/builder", Maker: "ben", MakerID: 9, Paths: "main.go", At: app.Now()})
	ctx := context.Background()
	for _, a := range through {
		a.Repo, a.PR, a.SHA, a.Base, a.At = awayRepo, 5, "abc123", "main", app.Now()
		if _, _, err := app.Approvals.Record(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	ans, err := app.decideMerge(ctx, awayRepo, 5)
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Errorf("the main host was asked %d times", hits.Load())
	}
	return ans.Allowed
}

// A person's approval on the repository's own host counts for its newest
// commit, from someone who didn't make the change there.
func TestAPersonsApprovalElsewhere(t *testing.T) {
	t.Parallel()
	p := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}}
	for name, c := range map[string]struct {
		r    approvedRepo
		want bool
	}{
		"someone else":                  {approvedRepo{by: "cara", sha: "abc123"}, true},
		"an earlier commit":             {approvedRepo{by: "cara", sha: "old"}, false},
		"a commit that isn't told":      {approvedRepo{by: "cara"}, false},
		"who opened it":                 {approvedRepo{by: "Octo", sha: "abc123"}, false},
		"who pushed to it":              {approvedRepo{by: "pusher", sha: "abc123"}, false},
		"when not all makers are known": {approvedRepo{by: "cara", sha: "abc123", unsure: true}, false},
	} {
		if got := decidedElsewhere(t, p, c.r); got != c.want {
			t.Errorf("approved by %s: may merge %v, want %v", name, got, c.want)
		}
	}
}

// Under "Only another person", whoever built it can't approve it with either
// of their accounts. A login or a number that is the same on both hosts isn't
// the same person.
func TestOnlyAnotherPersonElsewhere(t *testing.T) {
	t.Parallel()
	review := mergerule.Review{OtherPerson: true}
	people := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.People, People: 1}, Review: review}
	agent := mergerule.Policy{Default: mergerule.Outcome{Kind: mergerule.ReviewerAgent}, Review: review}
	// octo there is user 1 here; user 9 here, who claimed it, is benny there.
	known := func(claimed []int64) hostsource.Built {
		return hostsource.Built{Users: append(claimed, 1), Logins: []string{"octo", "pusher", "benny"}}
	}
	unlinked := func(claimed []int64) hostsource.Built {
		b := known(claimed)
		b.Unlinked = true
		return b
	}
	unknown := func(claimed []int64) hostsource.Built {
		b := known(claimed)
		b.Unknown = true
		return b
	}
	for name, c := range map[string]struct {
		by    string
		built func([]int64) hostsource.Built
		want  bool
	}{
		"someone else":                           {"cara", known, true},
		"who claimed it, by their name there":    {"benny", known, false},
		"another person with the claimer's name": {"ben", known, true},
		"when the claimer linked no account":     {"cara", unlinked, false},
		"when a maker isn't told":                {"cara", unknown, false},
	} {
		if got := decidedElsewhere(t, people, approvedRepo{by: c.by, sha: "abc123", built: c.built}); got != c.want {
			t.Errorf("approved there by %s: may merge %v, want %v", name, got, c.want)
		}
	}
	for name, c := range map[string]struct {
		login string
		id    int64
		built func([]int64) hostsource.Built
		want  bool
	}{
		"someone else":                          {"cara", 7, known, true},
		"who opened it there":                   {"tava", 1, known, false},
		"who claimed it":                        {"renamed", 9, known, false},
		"another person with the opener's name": {"octo", 7, known, true},
		"someone else, the claimer has no link": {"cara", 7, unlinked, true},
		"someone else, when a maker isn't told": {"cara", 7, unknown, false},
	} {
		r := approvedRepo{by: "nobody", built: c.built}
		r.roleRepo = roleRepo{user: c.id, role: codehost.RoleMember}
		if got := decidedElsewhere(t, agent, r, approvals.Approval{Agent: c.login + "/reviewer", MakerID: c.id}); got != c.want {
			t.Errorf("approved through Mergepace by %s: may merge %v, want %v", name, got, c.want)
		}
	}
}
