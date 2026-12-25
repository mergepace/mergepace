package web

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// openedIssues opens issues in memory; the rest of the status issue writer
// isn't there.
type openedIssues struct {
	route.StatusIssueWriter
	mu  sync.Mutex
	got []string // "owner/name | title | body | labels"
}

func (o *openedIssues) OpenIssue(_ context.Context, owner, name, title, body string, labels []string) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.got = append(o.got, owner+"/"+name+" | "+title+" | "+body+" | "+strings.Join(labels, ","))
	return 40 + len(o.got), nil
}

func (o *openedIssues) opened() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.got)
}

// taskDB keeps the operator's log lines and the keys claimed, on top of
// the operator's fake database.
type taskDB struct {
	*fakeOperatorDB
	mu   sync.Mutex
	acts []store.OperatorAct
	once map[string]bool
}

func (d *taskDB) LogOperatorAct(_ context.Context, a store.OperatorAct) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.acts = append(d.acts, a)
	return int64(len(d.acts)), nil
}

func (d *taskDB) OperatorCaseAct(_ context.Context, id int64, what string) (store.OperatorAct, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.acts) - 1; i >= 0; i-- {
		if d.acts[i].Case == id && d.acts[i].What == what {
			return d.acts[i], true, nil
		}
	}
	return store.OperatorAct{}, false, nil
}

func (d *taskDB) ClaimEventOnce(_ context.Context, repo, key string, _ time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.once[repo+key] {
		return false, nil
	}
	d.once[repo+key] = true
	return true, nil
}

// The repository for tasks is MERGEPACE_PROBLEMS_REPO's, none when it isn't
// set or isn't one; the issue opens there with the labels of the server's
// own error issues, and it counts as public while that can't be read
// (#866).
func TestOperatorTasksFromTheEnvironment(t *testing.T) {
	t.Parallel()
	app, _ := adminApp(t, nil, nil)
	for _, v := range []string{"", "acme", "a/b/c"} {
		if got := operatorTasks(app, func(string) string { return v }); got != nil {
			t.Errorf("%q: tasks go to %q", v, got.Repo)
		}
	}
	tasks := operatorTasks(app, func(k string) string {
		if k == "MERGEPACE_PROBLEMS_REPO" {
			return " mp/problems "
		}
		return ""
	})
	if tasks == nil || tasks.Repo != "mp/problems" || !strings.HasSuffix(tasks.URL(7), "/mp/problems/issues/7") {
		t.Fatalf("tasks %+v", tasks)
	}
	ctx := context.Background()
	if public, err := tasks.Public(ctx); !public || err != nil {
		t.Errorf("no way to read it: public %v, %v; want public", public, err)
	}
	app.RepoPublic = func(_ context.Context, repo string) (bool, error) { return false, nil }
	if public, _ := tasks.Public(ctx); public {
		t.Error("read as private, yet public")
	}
	if _, err := tasks.Open(ctx, "t", "b"); err == nil {
		t.Error("opened an issue with no GitHub App")
	}
	issues := &openedIssues{}
	app.StatusIssues = issues
	if n, err := tasks.Open(ctx, "A title", "A body"); err != nil || n != 41 {
		t.Fatalf("open: %d %v", n, err)
	}
	if want := "mp/problems | A title | A body | " + strings.Join(operator.TaskLabels(app.Config.Tasks.Label), ","); issues.opened()[0] != want {
		t.Errorf("opened %q, want %q", issues.opened()[0], want)
	}
	if err := tasks.Approve(ctx, 41, "A body", "octo"); err != nil {
		t.Errorf("approve with no task texts kept: %v", err)
	}
}

// A report's case in the real server: the button says where the issue
// goes, before it, with empty boxes; pressing it opens one issue with only
// the operator's words, and the case then links to it.
func TestOperatorMakesAReportATaskInTheServer(t *testing.T) {
	t.Setenv("MERGEPACE_PROBLEMS_REPO", "mp/problems") // read when the routes are made
	app, site, c := removeSite(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	issues := &openedIssues{}
	app.StatusIssues = issues
	reports := &fakeReports{byID: map[int64]*store.SavedReport{9: {
		ReportFacts: operator.ReportFacts{PersonID: 77, Login: "mona", Owner: "acme", Route: "/today"},
		Case:        9, Happened: "The Today page shows nothing at all after I sign in.", Expected: "A list", Sent: time.Now(),
	}}}
	db := &taskDB{once: map[string]bool{}, fakeOperatorDB: &fakeOperatorDB{adminDB: app.Launch.Store.(adminDB), reports: reports,
		cases: []store.OperatorCase{{ID: 9, Owner: "acme", Source: operator.Report, Cause: "report:9", Opened: time.Now()}}}}
	app.Launch.Store = db

	_, page := get(t, c, site.URL+"/admin/case/9")
	inOrder(t, page, "Make it a Mergepace task", "The issue goes to mp/problems, which is public: anyone can read it.", `action="/admin/case/9/task"`,
		`name="title" maxlength="200" required value=""`, `required></textarea>`, "Open the issue")

	resp, body := hxPost(t, c, site.URL, "/admin/case/9/task", url.Values{"title": {"Mona sees nothing"}, "body": {"x"}, "shown": {"public"}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Take these out: they come from the report.") || !strings.Contains(body, "<li>mona</li>") || len(issues.opened()) != 0 {
		t.Fatalf("their login: %d\n%s", resp.StatusCode, body)
	}
	form := url.Values{"title": {"Today is empty after sign-in"}, "body": {"Check what Today reads first."}, "shown": {"public"}}
	resp, body = hxPost(t, c, site.URL, "/admin/case/9/task", form)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "Opened. It is a Mergepace task now") || !strings.Contains(body, `/mp/problems/issues/41">Mergepace task #41</a>`) {
		t.Fatalf("press: %d\n%s", resp.StatusCode, body)
	}
	hxPost(t, c, site.URL, "/admin/case/9/task", form)
	got := issues.opened()
	if len(got) != 1 || !strings.HasPrefix(got[0], "mp/problems | Today is empty after sign-in | Check what Today reads first. | ") {
		t.Errorf("opened %q, want one issue with only the operator's words", got)
	}
	if len(db.acts) != 1 || db.acts[0].What != operator.TaskAct || db.acts[0].By != "octo" || db.acts[0].Case != 9 {
		t.Errorf("log %+v", db.acts)
	}
}
