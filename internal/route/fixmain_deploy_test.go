package route

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// pullPaths is a PullWorkflowStore with a fixed answer.
type pullPaths struct {
	paths []string
	err   error
}

func (p pullPaths) PullWorkflows(context.Context, string) ([]string, error) { return p.paths, p.err }

// deployRouter is a router whose main has two failing runs, lint
// (.github/workflows/<lintPath>) and test (<testPath>), with store as the
// kept pull request workflows.
func deployRouter(t *testing.T, lintPath, testPath string, store PullWorkflowStore) *Router {
	t.Helper()
	f := baseFake()
	f.runs = redRunsWithIDs()
	for i := range f.runs {
		switch f.runs[i].ID {
		case "41":
			f.runs[i].WorkflowPath = lintPath
		case "42":
			f.runs[i].WorkflowPath = testPath
		}
	}
	r := newRouter(t, f)
	r.PullWorkflows = store
	return r
}

func TestFailingDeployAloneStartsNoFixer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := deployRouter(t, ".github/workflows/deploy.yml", ".github/workflows/release.yml", pullPaths{paths: []string{".github/workflows/ci.yml"}})
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task != nil && res.Task.Ref == FixMainRef {
		t.Fatalf("next_task handed out fix-main for a failing deploy: %+v", res)
	}
	res, _ = r.Claim(ctx, "acme/app", "builder-2", FixMainRef, nil)
	if res.Status != Wait || res.Why != MainBroken || res.Lease != nil ||
		!strings.Contains(res.Reason, `"test" and "lint" failed on main`) && !strings.Contains(res.Reason, `"lint" and "test" failed on main`) {
		t.Fatalf("claim_task: %+v, want a wait that names the failing workflows", res)
	}
	st, err := r.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if !st.MainRed || !st.MainDeployOnly || len(st.MainFailing) != 2 {
		t.Fatalf("status: red %v, deploy only %v, failing %v; want main red, deploy only, both named", st.MainRed, st.MainDeployOnly, st.MainFailing)
	}
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range q.Tasks {
		if task.Ref == FixMainRef {
			t.Fatal("the fix-main task is listed while only deploys fail")
		}
	}
}

// In doubt, a failing run counts as a test run and the fixer starts.
func TestFailingTestRunStartsFixer(t *testing.T) {
	t.Parallel()
	const ci, deploy = ".github/workflows/ci.yml", ".github/workflows/deploy.yml"
	tests := []struct {
		name       string
		lint, test string
		store      PullWorkflowStore
	}{
		{"a test run fails with the deploy", deploy, ci, pullPaths{paths: []string{ci}}},
		{"no kept pull request runs", deploy, deploy, pullPaths{}},
		{"the list can't be read", deploy, deploy, pullPaths{paths: []string{ci}, err: errors.New("down")}},
		{"a run has no file", deploy, "", pullPaths{paths: []string{ci}}},
		{"no way to read them", deploy, deploy, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := deployRouter(t, tc.lint, tc.test, tc.store)
			res, err := r.Next(context.Background(), "acme/app", "builder-1")
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != Assigned || res.Task == nil || res.Task.Ref != FixMainRef {
				t.Fatalf("next_task: %+v, want the fix-main task", res)
			}
			st, _ := r.Status(context.Background(), "acme/app")
			if st.MainDeployOnly {
				t.Fatal("status says deploy only")
			}
		})
	}
}

func TestOnlyDeploysIgnoresChecks(t *testing.T) {
	t.Parallel()
	r := &Router{PullWorkflows: pullPaths{paths: []string{"ci.yml"}}}
	if r.onlyDeploys(context.Background(), "acme/app", []codehost.Run{{WorkflowPath: "deploy.yml", Kind: codehost.KindCheck}}) {
		t.Fatal("a check run counted as a deploy")
	}
	if !r.onlyDeploys(context.Background(), "acme/app", []codehost.Run{{WorkflowPath: "deploy.yml"}}) {
		t.Fatal("a workflow never run on pull requests didn't count as a deploy")
	}
}
