package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// fakePeopleDB is the operator's accounts in memory.
type fakePeopleDB struct{ fakeOperatorDB }

func (f *fakePeopleDB) OperatorAccounts(context.Context, string, int64, int) ([]store.OperatorPerson, error) {
	return []store.OperatorPerson{{ID: 2, Name: "me@example.com", Created: time.Now()}, {ID: 1, Name: "octo", Created: time.Now()}}, nil
}

func (f *fakePeopleDB) OperatorPersonOf(_ context.Context, id int64) (store.OperatorPersonDetail, bool, error) {
	if id != 2 {
		return store.OperatorPersonDetail{}, false, nil
	}
	return store.OperatorPersonDetail{OperatorPerson: store.OperatorPerson{ID: 2, Name: "me@example.com", Created: time.Now().Add(-48 * time.Hour)}, SignIns: []string{"Code host"}}, true, nil
}

// The People pages in the real template: in the tabs, nothing a person
// shouldn't see in the HTML, and "not found" for anyone who doesn't run the
// server.
func TestOperatorPeoplePagesInTheServer(t *testing.T) {
	t.Parallel()
	app, site := adminApp(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	app.Launch.Store = &fakePeopleDB{fakeOperatorDB{adminDB: app.Launch.Store.(adminDB)}}
	for _, path := range []string{"/admin/people", "/admin/person/2"} {
		code, body := get(t, noFollow(), site.URL+path)
		if code != http.StatusOK || !strings.Contains(body, `href="/admin/people" aria-current="page">People</a>`) {
			t.Errorf("%s: %d, People tab not current\n%s", path, code, body)
		}
		if strings.Contains(body, "example.com") || strings.Contains(body, "@") && strings.Contains(body, "me@") {
			t.Errorf("%s shows an email address:\n%s", path, body)
		}
	}
	_, body := get(t, noFollow(), site.URL+"/admin/people")
	inOrder(t, body, "Account 2", "octo", "Look at them")
	_, body = get(t, noFollow(), site.URL+"/admin/person/2")
	inOrder(t, body, "Account 2", "no workspace yet", "How they sign in", "Code host")
	if code, _ := get(t, noFollow(), site.URL+"/admin/person/9"); code != http.StatusNotFound {
		t.Errorf("unknown account: %d, want 404", code)
	}
	app.Hosted = true
	for _, path := range []string{"/admin/people", "/admin/person/2"} {
		if code, _ := get(t, noFollow(), site.URL+path); code != http.StatusNotFound {
			t.Errorf("%s for someone who doesn't run the server: %d, want 404", path, code)
		}
	}
}
