package route

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/mergepace/mergepace/internal/github"
)

// issuesGate holds every read of the task list until released, so many
// claims are in flight at once.
type issuesGate struct {
	*fake
	gate chan struct{}
}

func (g *issuesGate) OpenIssues(ctx context.Context, owner, name, label string) ([]github.Issue, error) {
	<-g.gate
	return g.fake.OpenIssues(ctx, owner, name, label)
}

// A claim without files right after an event (the list isn't remembered)
// reads the list again instead of saying the task isn't on it (#1824); a
// list it can't read is an error, never "not on the list"; and a ref the
// list that was read doesn't hold isn't on it.
func TestListedPathsReadsWhenNotRemembered(t *testing.T) {
	t.Parallel()
	f := baseFake()
	r := newRouter(t, f)
	ctx := context.Background()
	if _, ok := r.TaskPaths("acme/app", "#10"); ok {
		t.Fatal("TaskPaths found #10 before any list was read")
	}
	paths, ok, err := r.ListedPaths(ctx, "acme/app", "#10")
	if err != nil || !ok || !slices.Equal(paths, []string{"api/openapi.yaml", "backend/api/**"}) {
		t.Fatalf("not remembered: %v %v %v, want #10's Paths line", paths, ok, err)
	}
	reads := f.issueReads
	if _, ok, err := r.ListedPaths(ctx, "acme/app", "#11"); err != nil || !ok || f.issueReads != reads {
		t.Fatalf("remembered: ok %v, err %v, %d reads, want the remembered list", ok, err, f.issueReads-reads)
	}
	if _, ok, err := r.ListedPaths(ctx, "acme/app", "#99"); err != nil || ok {
		t.Fatalf("#99: ok %v, err %v, want not on the list", ok, err)
	}
	f.mu.Lock()
	f.issuesErr = errors.New("down")
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if _, ok, err := r.ListedPaths(ctx, "acme/app", "#10"); err == nil || ok {
		t.Fatalf("unreadable: ok %v, err %v, want an error", ok, err)
	}
}

// Many agents that claim at the same moment, with the list not
// remembered, make one read of it (#1824).
func TestListedPathsOneReadForMany(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := baseFake()
		g := &issuesGate{fake: f, gate: make(chan struct{})}
		r := newRouter(t, f)
		r.Src = g
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				if _, ok, err := r.ListedPaths(context.Background(), "acme/app", "#10"); err != nil || !ok {
					t.Errorf("ok %v, err %v", ok, err)
				}
			})
		}
		synctest.Wait()
		close(g.gate)
		wg.Wait()
		if f.issueReads != 1 {
			t.Fatalf("10 claims made %d reads of the task list, want 1", f.issueReads)
		}
	})
}

// Files a claim names for a task on the list that its Paths line doesn't
// cover go through add_files' rule (#1824): an agent-rules or CI file, or a
// risky file, isn't claimed and is named in the answer; the others are.
// Naming only such files claims nothing. A ref that isn't on the list, and
// a task with no Paths line, keep every file as before; a renewed claim
// keeps its own files.
func TestClaimLeavesOutFilesOnlyAPersonAdds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRouter(t, baseFakeNoPulls())
	res, err := r.Claim(ctx, "acme/app", "builder-1", "#10", []string{"backend/api/users.go", "docs/a.md", ".github/workflows/ci.yml", "internal/store/migrations/9_x.sql"})
	if err != nil || res.Status != Assigned || res.Lease == nil {
		t.Fatalf("claim: %+v, %v", res, err)
	}
	if !slices.Equal(res.Lease.Paths, []string{"backend/api/users.go", "docs/a.md"}) {
		t.Errorf("claimed %v, want only the files add_files would add", res.Lease.Paths)
	}
	for _, want := range []string{".github/workflows/ci.yml", "internal/store/migrations/9_x.sql", "Not added"} {
		if !strings.Contains(res.Reason, want) {
			t.Errorf("reason %q doesn't name %q", res.Reason, want)
		}
	}
	// Renewed: the claim keeps its files, whatever is sent.
	again, err := r.Claim(ctx, "acme/app", "builder-1", "#10", []string{"AGENTS.md"})
	if err != nil || again.Lease == nil || !slices.Equal(again.Lease.Paths, res.Lease.Paths) {
		t.Fatalf("renewed: %+v, %v, want the same files", again, err)
	}

	only, err := r.Claim(ctx, "acme/app", "builder-2", "#11", []string{"AGENTS.md", ".github/**"})
	if err != nil || only.Status != Wait || only.Lease != nil || !strings.Contains(only.Reason, "AGENTS.md") {
		t.Fatalf("only files a person adds: %+v, %v, want nothing claimed", only, err)
	}
	for _, c := range []struct{ task, path string }{{"my-own-work", ".github/workflows/x.yml"}, {"#12", "guide/**"}} {
		got, err := r.Claim(ctx, "acme/app", "builder-3-"+c.task, c.task, []string{c.path})
		if err != nil || got.Status != Assigned || got.Lease == nil || !slices.Equal(got.Lease.Paths, []string{c.path}) {
			t.Errorf("%s: %+v, %v, want claimed as before", c.task, got, err)
		}
	}
}

// When the list can't be read, nothing can be compared: a claim's files
// all go through the rule (fail closed).
func TestClaimFilesListUnreadFailsClosed(t *testing.T) {
	t.Parallel()
	f := baseFakeNoPulls()
	f.issuesErr = errors.New("down")
	r := newRouter(t, f)
	give, ask := r.claimFiles(context.Background(), "acme/app", "my-own-work", []string{"docs/a.md", ".github/x.yml"})
	if !slices.Equal(give, []string{"docs/a.md"}) || !slices.Equal(ask, []string{".github/x.yml"}) {
		t.Fatalf("give %v, ask %v", give, ask)
	}
}

// A claim of a task from any source carries the task's text, as next_task
// does (#1824): title, link, its text and done-when, not only its ref.
func TestClaimCarriesTaskText(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFakeNoPulls())
	r.TaskSources = []TaskSource{GitHubIssues{}, listSource{name: "tracker", owns: func(ref string) bool { return strings.HasPrefix(ref, "ENG-") },
		tasks: []Task{{Ref: "ENG-7", Title: "Fix login", URL: "https://tracker.example/ENG-7", DoneWhen: "login works", CheckText: "What: fix it\nDone when:\n- login works", Paths: []string{"web/login/**"}}}}}
	ctx := context.Background()
	for _, c := range []struct{ ref, title, text, path string }{{"ENG-7", "Fix login", "What: fix it", "web/login/a.go"}, {"#10", "Edit the API", "Paths: api/openapi.yaml", "api/openapi.yaml"}} {
		r.Invalidate("acme/app") // not remembered: the claim reads the list
		res, err := r.Claim(ctx, "acme/app", "builder-"+c.ref, c.ref, []string{c.path})
		if err != nil || res.Status != Assigned || res.Task == nil {
			t.Fatalf("%s: %+v, %v", c.ref, res, err)
		}
		if res.Task.Title != c.title || res.Task.URL == "" && c.ref == "ENG-7" || !strings.Contains(res.Task.BodyText(), c.text) {
			t.Errorf("%s: task %+v, want its title and text", c.ref, res.Task)
		}
	}
}
