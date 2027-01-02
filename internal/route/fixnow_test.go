package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

func TestFixNow(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)
	m := lease.Released{Task: "#12", At: at}
	prs := map[int]bool{8: true}
	ev := func(kind, detail string, pr int, d time.Duration) events.Event {
		return events.Event{Kind: kind, Detail: detail, PR: pr, At: at.Add(d)}
	}
	for _, tc := range []struct {
		name string
		m    lease.Released
		prs  map[int]bool
		evs  []events.Event
		want bool
	}{
		{"tests failed after", m, prs, []events.Event{ev(events.CIFailed, "", 8, 14*time.Second)}, true},
		{"changes asked after", m, prs, []events.Event{ev(events.Review, "changes_asked abc", 8, time.Second)}, true},
		{"failure from before the give-back", m, prs, []events.Event{ev(events.CIFailed, "", 8, -time.Second)}, false},
		{"approval isn't a reason", m, prs, []events.Event{ev(events.Review, "approved abc", 8, time.Second)}, false},
		{"another pull request", m, prs, []events.Event{ev(events.CIFailed, "", 9, time.Second)}, false},
		{"tests passed", m, prs, []events.Event{ev(events.CIPassed, "", 8, time.Second)}, false},
		{"pull request not known", m, nil, []events.Event{ev(events.CIFailed, "", 8, time.Second)}, false},
		{"time can't be read", lease.Released{Task: "#12"}, prs, []events.Event{ev(events.CIFailed, "", 8, time.Second)}, false},
		{"no events", m, prs, nil, false},
	} {
		if got := fixNow(tc.m, tc.prs, tc.evs); got != tc.want {
			t.Errorf("%s: fixNow = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// After a claim is given back and the tests of its pull request fail, the
// dispatcher's wait list and claim_task both let the fix start at once;
// without the failure both still wait out the grace.
func TestHandedInFixNow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		failed bool
	}{{"tests failed", true}, {"nothing failed", false}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := releaseFake()
			f.open = []github.PullRequest{samePull(8, "claude/12-docs", "octo", 12)}
			f.files[8] = []string{"docs/notes.md"}
			r := newRouter(t, f)
			log := &events.Log{}
			r.Events = log
			clock := now
			r.Now = func() time.Time { return clock }
			ctx := context.Background()
			paths := []string{"docs/notes.md"}
			res, err := r.Claim(ctx, "acme/app", "octo/builder-1", "#12", paths)
			if err != nil || res.Lease == nil {
				t.Fatalf("first: %+v, %v", res, err)
			}
			if err := r.Leases.Release(res.Lease.ID); err != nil {
				t.Fatal(err)
			}
			clock = clock.Add(14 * time.Second)
			if tc.failed {
				log.Add(events.Event{At: clock, Repo: "acme/app", Kind: events.CIFailed, PR: 8})
			}
			clock = clock.Add(time.Second)
			waits, err := r.HandedIn("acme/app", clock)
			if err != nil {
				t.Fatal(err)
			}
			res, err = r.Claim(ctx, "acme/app", "octo/builder-1", "#12", paths)
			if err != nil {
				t.Fatal(err)
			}
			if tc.failed {
				if res.Status != Assigned || waits["#12"] {
					t.Fatalf("failed tests: claim %+v, waits %v; want assigned, no wait", res, waits)
				}
				return
			}
			if res.Status != Wait || !waits["#12"] {
				t.Fatalf("nothing failed: claim %+v, waits %v; want both to wait", res, waits)
			}
		})
	}
}
