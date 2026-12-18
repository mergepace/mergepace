package route

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// joinedFake is a JoinedStore with a fixed answer.
type joinedFake struct {
	aside map[string]string
	err   error
}

func (j joinedFake) MadeTaskSetAside(context.Context, string) (map[string]string, error) {
	return j.aside, j.err
}

// joinedRouter is a router with two free tasks, #40 first, and j.
func joinedRouter(t *testing.T, j JoinedStore) *Router {
	t.Helper()
	f := &fake{
		issues: []github.Issue{
			{Number: 40, Title: "Rename a", Body: "Paths: a/x.go", CreatedAt: now.Add(-2 * time.Minute)},
			{Number: 41, Title: "Rename b", Body: "Paths: b/x.go", CreatedAt: now.Add(-time.Minute)},
		},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}
	r := newRouter(t, f)
	r.Joined = j
	return r
}

// #34: a task joined into a new one that Mergepace couldn't close is never
// handed out, and the read notes it as still listed; with none set aside
// both go out as before.
func TestJoinedSetAside(t *testing.T) {
	t.Parallel()
	r := joinedRouter(t, joinedFake{aside: map[string]string{"#40": "mp-aaaaaa"}})
	if _, ok := r.JoinedStillListed("acme/app"); ok {
		t.Fatal("still listed known before any read")
	}
	res := next(t, r, "builder-1")
	if res.Status != Assigned || res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("got %+v, want #41: #40 is joined", res)
	}
	if refs, ok := r.JoinedStillListed("Acme/App"); !ok || !slices.Equal(refs, []string{"#40"}) {
		t.Fatalf("still listed = %v, %v; want #40", refs, ok)
	}
	// What the read kept is there for a page, the joined task left out.
	if c := r.CachedTasks("acme/app"); len(c) != 1 || c[0].Ref != "#41" || c[0].BodyText() != "Paths: b/x.go" {
		t.Fatalf("cached = %+v, want #41 only, with its body", c)
	}
	if got := (Task{Body: "made", checkText: "read"}).BodyText(); got != "made" {
		t.Errorf("BodyText of a task Mergepace wrote = %q", got)
	}
	if c := r.CachedTasks("other/app"); c != nil {
		t.Fatalf("another repository's cached = %+v", c)
	}
	res = next(t, joinedRouter(t, joinedFake{}), "builder-1")
	if res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("none joined: got %+v, want #40", res)
	}
}

// #34: when the joined tasks can't be read, nothing is handed out (fail
// closed: a joined task must never go out).
func TestJoinedUnreadable(t *testing.T) {
	t.Parallel()
	res, err := joinedRouter(t, joinedFake{err: errors.New("database down")}).Next(context.Background(), "acme/app", "builder-1")
	if err == nil || res.Task != nil || res.Lease != nil {
		t.Fatalf("got %+v, %v; want an error and nothing handed out", res, err)
	}
}
