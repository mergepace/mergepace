package route

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/usage"
)

// Near the end of a plan window next_task and claim_task hand out no new big
// task (from 80%), then no new task (from 90%), and say so (#1475).
func TestHandOutPlanSlow(t *testing.T) {
	t.Parallel()
	soon := now.Add(80 * time.Minute)
	for _, c := range []struct {
		name string
		slow usage.PlanSlow
		only bool // the big task alone
		task string
		why  string
	}{
		{"nothing nearly used", usage.PlanSlow{}, false, "#20", ""},
		{"80% passes over the big task", usage.PlanSlow{Big: soon}, false, "#21", ""},
		{"80% and nothing else", usage.PlanSlow{Big: soon}, true, "", "Your agents' plan is 80% used, so no new big task is handed out and the work in progress can finish. Stop now; new work starts again at 16:20 UTC."},
		{"90%", usage.PlanSlow{Big: soon, New: soon}, false, "", "Your agents' plan is 90% used, so no new task is handed out and the work in progress can finish. Stop now; new work starts again at 16:20 UTC."},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			f := baseFake()
			smallAndBig(f, 2*time.Hour)
			f.issues[0].Labels = append(f.issues[0].Labels, github.Label{Name: "agent-strong"})
			if c.only {
				f.issues = f.issues[:1]
			}
			r := usageRouter(t, f, &fakeUsage{limits: UsageLimits{On: true, PlanSlow: c.slow}, left: 1e9}, nil)
			res := next(t, r, "builder-1")
			if c.task != "" {
				if res.Status != Assigned || res.Task.Ref != c.task {
					t.Fatalf("got %+v, want %s", res, c.task)
				}
				return
			}
			if res.Status != Wait || res.Why != PlanLimit || res.Reason != c.why {
				t.Fatalf("next_task: %+v", res)
			}
			res, err := r.Claim(context.Background(), "acme/app", "builder-1", "#20", []string{"big/x.go"})
			if err != nil || res.Status != Wait || res.Why != PlanLimit || !strings.HasPrefix(res.Reason, "Your agents' plan is") {
				t.Fatalf("claim_task: %+v, %v", res, err)
			}
		})
	}
}
