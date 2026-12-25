package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/operator"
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

// actsPeopleDB is a person (2, GitHub user 50 "mona", the only Owner of
// acme) and the operator (3, GitHub user 1 "octo"), recording what the
// operator's actions did.
type actsPeopleDB struct {
	fakeOperatorDB
	mu      sync.Mutex
	logged  []store.OperatorAct
	deleted []store.Account
}

func (f *actsPeopleDB) OperatorAccounts(context.Context, string, int64, int) ([]store.OperatorPerson, error) {
	return nil, nil
}

func (f *actsPeopleDB) OperatorPersonOf(_ context.Context, id int64) (store.OperatorPersonDetail, bool, error) {
	switch id {
	case 2:
		return store.OperatorPersonDetail{OperatorPerson: store.OperatorPerson{ID: 2, Name: "Mona", Created: time.Now()}, SignIns: []string{"Code host"},
			CodeHost: []store.OperatorIdentity{{UserID: 50, Login: "mona"}}, Workspaces: []store.OperatorPersonWorkspace{{Owner: "acme", Role: "owner", OnlyOwner: true}}}, true, nil
	case 3:
		return store.OperatorPersonDetail{OperatorPerson: store.OperatorPerson{ID: 3, Name: "Octo", Created: time.Now()}, CodeHost: []store.OperatorIdentity{{UserID: 1, Login: "octo"}}}, true, nil
	}
	return store.OperatorPersonDetail{}, false, nil
}

// keep runs change under the lock.
func (f *actsPeopleDB) keep(change func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	change()
}

func (f *actsPeopleDB) LogOperatorAct(_ context.Context, a store.OperatorAct) (int64, error) {
	f.keep(func() { f.logged = append(f.logged, a) })
	return 1, nil
}

func (f *actsPeopleDB) OldAccountLaunchers(context.Context, store.Account) ([]launcher.Launcher, int, error) {
	return nil, 0, nil
}

func (f *actsPeopleDB) AccountRepoLaunchers(context.Context, store.Account, bool) ([]launcher.Launcher, bool, error) {
	return nil, false, nil
}

func (f *actsPeopleDB) DeleteAccountLaunchers(context.Context, store.Account, bool) ([]launcher.Launcher, error) {
	return nil, nil
}

func (f *actsPeopleDB) DeleteAccount(_ context.Context, a store.Account) (store.AccountDeleted, error) {
	f.keep(func() { f.deleted = append(f.deleted, a) })
	return store.AccountDeleted{}, nil
}

func (f *actsPeopleDB) did() ([]store.OperatorAct, []store.Account) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]store.OperatorAct(nil), f.logged...), append([]store.Account(nil), f.deleted...)
}

// A person's actions in the real server (#832): the page offers them with
// their reasons and says where the person is the only Owner; a press from
// another site is refused with nothing done; Delete account runs the
// person's own deletion and logs it without their name or login; the
// operator's own account points to Settings.
func TestOperatorPersonActionsInTheServer(t *testing.T) {
	t.Parallel()
	app, site, c := removeSite(t, &fakeOrgList{}, &fakeOrgDeletes{rows: map[string]store.OrgDelete{}})
	db := &actsPeopleDB{fakeOperatorDB: fakeOperatorDB{adminDB: app.Launch.Store.(adminDB)}}
	app.Launch.Store = db

	_, page := get(t, c, site.URL+"/admin/person/2")
	inOrder(t, page, "Their account", "Sign out everywhere", `action="/admin/person/2/sign-out"`, `name="why" value="they_asked" required`,
		"Delete account", `action="/admin/person/2/delete"`, "They are the only Owner Mergepace gave in acme.", "It can't be undone.")
	if strings.Contains(page, "more than 15 minutes ago") {
		t.Errorf("a fresh sign-in is said to be old:\n%s", page)
	}
	if _, own := get(t, c, site.URL+"/admin/person/3"); !strings.Contains(own, `href="/account?open=delete"`) || strings.Contains(own, `action="/admin/person/3/delete"`) {
		t.Errorf("own account:\n%s", own)
	}

	for _, path := range []string{"/admin/person/2/sign-out", "/admin/person/2/delete"} {
		req, _ := http.NewRequest(http.MethodPost, site.URL+path, strings.NewReader("why=they_asked"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://elsewhere.example")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("%s from another site: %d, want 403", path, resp.StatusCode)
		}
	}
	if logged, deleted := db.did(); len(logged) != 0 || len(deleted) != 0 {
		t.Fatalf("a press from another site did something: %+v %+v", logged, deleted)
	}

	// This server keeps sign-ins in memory only: nothing can end them
	// everywhere, and the page says so.
	resp, b := hxPost(t, c, site.URL, "/admin/person/2/sign-out", url.Values{"why": {"they_asked"}})
	if resp.StatusCode != http.StatusOK || !strings.Contains(b, "can&#39;t sign this account out everywhere") {
		t.Errorf("sign out without a database: %d\n%s", resp.StatusCode, b)
	}

	resp, _ = hxPost(t, c, site.URL, "/admin/person/2/delete", url.Values{"why": {"misuse"}})
	if to := resp.Header.Get("HX-Redirect"); resp.StatusCode != http.StatusOK || to != "/admin/people?done=deleted" {
		t.Fatalf("delete: %d %q", resp.StatusCode, to)
	}
	if _, after := get(t, c, site.URL+"/admin/people?done=deleted"); !strings.Contains(after, "Deleted the account.") {
		t.Errorf("no line after:\n%s", after)
	}
	logged, deleted := db.did()
	if len(deleted) != 1 || deleted[0] != (store.Account{ID: 50, Login: "mona"}) {
		t.Errorf("deleted: %+v", deleted)
	}
	if len(logged) != 1 || logged[0].What != "Deleted account 2" || logged[0].Why != "Misuse of this server" || logged[0].By != "octo" {
		t.Errorf("log: %+v", logged)
	}
	if line := strings.ToLower(fmt.Sprintf("%+v", logged)); strings.Contains(line, "mona") {
		t.Errorf("the log names them: %s", line)
	}
}

// An operator's Sign out everywhere and Delete account on a real
// database (#832): the first ends every sign-in of the person, as their
// own Sign out everywhere does; the second deletes the account, as their
// own Delete my account does.
func TestOperatorActionsOnTheDatabase(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	_, app := sharedCopy(t, db, time.Now)
	ctx, now := context.Background(), time.Now().UTC()
	id, err := db.SaveSignIn(ctx, auth.SavedSession{ID: strings.Repeat("a", 64), User: auth.User{ID: 50, Login: "mona"}, Token: []byte{1},
		Created: now, Expires: now.Add(8 * time.Hour), IdleUntil: now.Add(2 * time.Hour), Device: "Firefox on Linux",
		Identity: auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: "50", Display: "mona"}}, 20)
	if err != nil {
		t.Fatal(err)
	}
	p, found, err := db.OperatorPersonOf(ctx, id)
	if err != nil || !found || len(p.CodeHost) != 1 {
		t.Fatalf("person: %+v %v %v", p, found, err)
	}
	if list, err := db.AccountSignIns(ctx, id, 50, now); err != nil || len(list) != 1 {
		t.Fatalf("signed in: %+v %v", list, err)
	}
	if err := operatorSignOut(ctx, app, p); err != nil {
		t.Fatal(err)
	}
	if list, err := db.AccountSignIns(ctx, id, 50, now); err != nil || len(list) != 0 {
		t.Fatalf("still signed in: %+v %v", list, err)
	}
	if problem := operatorDeleteAccount(ctx, app, p); problem != "" {
		t.Fatal(problem)
	}
	if _, found, err := db.OperatorPersonOf(ctx, id); err != nil || found {
		t.Fatalf("still there: %v %v", found, err)
	}
	// Without a GitHub sign-in there is nothing to end.
	if err := operatorSignOut(ctx, app, store.OperatorPersonDetail{OperatorPerson: store.OperatorPerson{ID: id}}); !errors.Is(err, operator.ErrNoSignOut) {
		t.Errorf("company only: %v", err)
	}
}
