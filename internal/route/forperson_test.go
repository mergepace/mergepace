package route

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
)

func forPersonFake(body string) *fake {
	return &fake{
		issues: []github.Issue{{Number: 40, Title: "Tidy CI", Body: body, CreatedAt: now.Add(-3 * time.Minute)}},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}
}

// A task with "For: a person" is never handed out, before or after its
// Allow; a start's claim is refused with the reason; a person's own
// hand-guided session gets it; it counts as no free work.
func TestForPerson(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	allowed := func(context.Context, string, []string) (map[string]string, error) {
		return map[string]string{"#40": PathsKey([]string{".github/**"})}, nil
	}
	for _, c := range []struct {
		name   string
		allows func(context.Context, string, []string) (map[string]string, error)
	}{{"before the Allow", nil}, {"after the Allow", allowed}} {
		r := ideasRouter(t, forPersonFake("Paths: .github/**\nFor: a person"), config.IdeasDecide)
		r.TaskAllows = c.allows
		if res := next(t, r, "builder-1-s-abc"); res.Task != nil {
			t.Fatalf("%s: next_task gave %+v", c.name, res)
		}
		cl, err := r.Claim(ctx, "acme/app", "builder-1-s-abc", "#40", []string{".github/workflows/ci.yml"})
		if err != nil {
			t.Fatal(err)
		}
		if cl.Status != Wait || cl.Lease != nil {
			t.Fatalf("%s: a start's claim gave %+v", c.name, cl)
		}
		q, err := r.Queue(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if q.Ready != 0 {
			t.Fatalf("%s: %d free tasks, want 0", c.name, q.Ready)
		}
	}

	// Allowed: it waits for a person to do it, and a start is told why.
	r := ideasRouter(t, forPersonFake("Paths: docs/x.md\nFor: a person"), config.IdeasAsk)
	cl, err := r.Claim(ctx, "acme/app", "builder-1-s-abc", "#40", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cl.Status != Wait || !strings.Contains(cl.Reason, "For: a person") {
		t.Fatalf("refusal %+v", cl)
	}
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Tasks) != 1 || q.Tasks[0].WaitsFor != ForPersonWaits || q.Waits.Person != 1 {
		t.Fatalf("queue %+v", q)
	}

	// A person's own session gets it.
	cl, err = r.Claim(ctx, "acme/app", "octo/person", "#40", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cl.Status != Assigned {
		t.Fatalf("hand-guided claim gave %+v", cl)
	}
}

// Without the line the task is handed out as usual, and a line in a code
// block or with another value holds nothing.
func TestForPersonLineTakenOut(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"Paths: docs/x.md", "Paths: docs/x.md\n```\nFor: a person\n```", "Paths: docs/x.md\nFor: a builder"} {
		r := ideasRouter(t, forPersonFake(body), config.IdeasAsk)
		if res := next(t, r, "builder-1"); res.Task == nil || res.Task.Ref != "#40" {
			t.Fatalf("%q: next_task gave %+v", body, res)
		}
	}
}

// #1986: ForPersonTasks lists the tasks with the line, in lower case, and

func TestForPersonTasks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := ideasRouter(t, forPersonFake("Paths: docs/x.md\nFor: a person"), config.IdeasAsk)
	refs, unread := r.ForPersonTasks(ctx, "acme/app")
	if unread || !refs["#40"] || len(refs) != 1 {
		t.Fatalf("refs %v unread %v, want #40 only", refs, unread)
	}
	r = ideasRouter(t, forPersonFake("Paths: docs/x.md"), config.IdeasAsk)
	if refs, unread = r.ForPersonTasks(ctx, "acme/app"); unread || len(refs) != 0 {
		t.Fatalf("refs %v unread %v, want none", refs, unread)
	}
}
