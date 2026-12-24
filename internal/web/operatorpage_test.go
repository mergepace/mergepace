package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeOperatorDB is the operator's cases in memory, on top of the admin
// page's fake database.
type fakeOperatorDB struct {
	adminDB
	cases []store.OperatorCase
}

func (f *fakeOperatorDB) OperatorCases(context.Context, bool, int64, int) ([]store.OperatorCase, error) {
	return f.cases, nil
}
func (f *fakeOperatorDB) OperatorCaseOf(_ context.Context, id int64) (store.OperatorCase, bool, error) {
	for _, c := range f.cases {
		if c.ID == id {
			return c, true, nil
		}
	}
	return store.OperatorCase{}, false, nil
}
func (f *fakeOperatorDB) CloseOperatorCase(context.Context, int64, string, string, time.Time) (bool, error) {
	return false, nil
}
func (f *fakeOperatorDB) LogOperatorAct(context.Context, store.OperatorAct) (int64, error) {
	return 1, nil
}
func (f *fakeOperatorDB) OperatorLog(context.Context, int64, int) ([]store.OperatorAct, error) {
	return nil, nil
}
func (f *fakeOperatorDB) OperatorRepoOrder(context.Context, string) ([]string, error) {
	return []string{"acme/app"}, nil
}
func (f *fakeOperatorDB) OperatorOpenCount(context.Context, int64) (int, error) {
	return len(f.cases), nil
}
func (f *fakeOperatorDB) OperatorRuns(context.Context, int64) ([]string, error) { return nil, nil }

// #737: the bar's link reads "Operator" with the number of open cases, the
// cases are at /admin, the old list is at /admin/workspaces, and nobody who
// doesn't run the server finds any of it.
func TestOperatorPagesInTheServer(t *testing.T) {
	t.Parallel()
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	db := &fakeOperatorDB{adminDB: app.Launch.Store.(adminDB), cases: []store.OperatorCase{
		{ID: 5, Source: operator.Error, Title: "A page failed", Opened: time.Now()},
		{ID: 6, Owner: "acme", Source: operator.Stuck, Cause: "ci_stuck", Opened: time.Now(), Places: []store.OperatorPlace{{Repo: "acme/app", Ref: "#1", Since: time.Now()}}},
	}}
	app.Launch.Store = db
	_, body := get(t, noFollow(), site.URL+"/admin")
	inOrder(t, body, `href="/admin" aria-current="page">Operator (2)</a>`, "Cases", "Mergepace: A page failed", "Look at it")
	_, body = get(t, noFollow(), site.URL+"/admin/case/6")
	if !strings.Contains(body, "Repository 1, #1") || strings.Contains(body, "acme/app") {
		t.Errorf("a repository is named, not numbered:\n%s", body)
	}
	for _, path := range []string{"/admin/workspaces", "/admin/log"} {
		if code, body := get(t, noFollow(), site.URL+path); code != http.StatusOK || !strings.Contains(body, `href="/admin/workspaces"`) {
			t.Errorf("%s: %d, no tabs\n%s", path, code, body)
		}
	}

	app.Hosted = true // nobody signed in runs the hosted server
	for _, path := range []string{"/admin", "/admin/case/6", "/admin/log", "/admin/workspaces"} {
		if code, _ := get(t, noFollow(), site.URL+path); code != http.StatusNotFound {
			t.Errorf("%s for someone who doesn't run the server: %d, want 404", path, code)
		}
	}
	if _, body := get(t, noFollow(), site.URL+"/"); strings.Contains(body, "Operator (") {
		t.Errorf("the case count shows to someone who doesn't run the server:\n%s", body)
	}
}
