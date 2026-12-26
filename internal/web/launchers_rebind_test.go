package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// rebindDB is startsDB that also moves a launcher of a replaced repository
// (LauncherRebinder), only while it still records from's host and ID, as
// store.DB.RebindLauncher does.
type rebindDB struct{ *startsDB }

func (d rebindDB) RebindLauncher(_ context.Context, repo, id string, from launcher.Launcher, to store.LauncherRebind) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	l, ok := d.saved[id]
	if !ok || !strings.EqualFold(l.Repo, repo) || l.Host != from.Host || l.RepoID != from.RepoID {
		return false, nil
	}
	l.Host, l.RepoID = to.Host, to.RepoID
	if to.Sealed != nil {
		l.Sealed = to.Sealed
	}
	d.saved[id] = l
	return true, nil
}

// fixedRepoID reads every repository's current ID as id.
func fixedRepoID(id string) *github.RepoIDs {
	return &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return id, nil }}
}

// #56: a launcher saved for an earlier repository of the same name shows
// "From the replaced repository" on the Agents page, with one fix for
// admins: "Use for this repository", which opens a confirm step (with a
// new token's field) and only then moves it, recorded in What happened
// without the token. A person without admin access, a Save without the
// confirm step, a launcher of this repository and a key on the page
// address are refused, and nothing moves.
func TestLauncherRebind(t *testing.T) {
	t.Parallel()
	site, app, db, browser, set := connSite(t)
	app.Launch.Store = rebindDB{db}
	app.RepoIDs = fixedRepoID("42")
	host := app.GitHub.Host()
	db.mu.Lock()
	old := db.saved["l-b"]
	old.Host, old.RepoID = host, "41"
	db.saved["l-b"] = old
	cur := db.saved["l-r"]
	cur.Host, cur.RepoID = host, "42"
	db.saved["l-r"] = cur
	db.mu.Unlock()
	if h, id := app.CurrentRepoID(context.Background(), "acme/app"); h != host || id != "42" {
		t.Fatalf("current ID %s %s", h, id)
	}
	const path = "/r/acme/app/agents/launcher-rebind"
	unmoved := func(what string) {
		t.Helper()
		if l := connOf(t, db, "l-b"); l.RepoID != "41" || string(l.Sealed) != string(old.Sealed) {
			t.Fatalf("%s: the launcher moved: %+v", what, l)
		}
	}

	_, body := getTeam(t, browser, site+"/r/acme/app/agents")
	body = html.UnescapeString(body)
	if strings.Count(body, statusReplaced) != 1 || !strings.Contains(body, replacedDetail) ||
		!strings.Contains(body, `hx-get="`+path+`?launcher=l-b"`) || strings.Contains(body, `hx-get="`+path+`?launcher=l-r"`) {
		t.Fatalf("the Agents page doesn't mark the replaced repository's launcher alone, with its fix:\n%s", body)
	}

	// The confirm step: what it does, a token field, the button.
	code, form := getHX(t, browser, site+path+"?launcher=l-b")
	form = html.UnescapeString(form)
	if code != http.StatusOK || !strings.Contains(form, `action="`+path+`"`) || !strings.Contains(form, `name="token"`) ||
		!strings.Contains(form, `name="confirm" value="`+rebindConfirm+`"`) || !strings.Contains(form, "starts agents here again") {
		t.Fatalf("confirm step: %d\n%s", code, form)
	}

	// No confirm step: nothing moves.
	if code, _ := postPage(t, browser, site, path, url.Values{"launcher": {"l-b"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("without the confirm step: %d", code)
	}
	unmoved("without the confirm step")
	// Not from the replaced repository: refused.
	if code, _ := postPage(t, browser, site, path, url.Values{"launcher": {"l-r"}, "confirm": {rebindConfirm}}); code != http.StatusConflict {
		t.Fatalf("this repository's own launcher: %d", code)
	}
	if code, _ := postPage(t, browser, site, path, url.Values{"launcher": {"l-9"}, "confirm": {rebindConfirm}}); code != http.StatusNotFound {
		t.Fatalf("unknown launcher: %d", code)
	}
	// Write access only: refused, no button, no form.
	set("write")
	if code, _ := postPage(t, browser, site, path, url.Values{"launcher": {"l-b"}, "confirm": {rebindConfirm}}); code != http.StatusForbidden {
		t.Fatalf("write access: %d", code)
	}
	unmoved("write access")
	_, body = getTeam(t, browser, site+"/r/acme/app/agents")
	if strings.Contains(body, path) || !strings.Contains(html.UnescapeString(body), "Ask an admin of acme/app to press Use for this repository.") {
		t.Error("a person without admin access sees Use for this repository, or no one to ask")
	}
	if _, form := getHX(t, browser, site+path+"?launcher=l-b"); strings.Contains(form, `action="`+path+`"`) || !strings.Contains(form, "Only the admins") {
		t.Errorf("a person without admin access gets the form:\n%s", form)
	}
	set("admin")
	// A key on the page address.
	req, _ := http.NewRequest(http.MethodPost, site+path, strings.NewReader("launcher=l-b&confirm="+rebindConfirm))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Bearer x")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("a key: %d", resp.StatusCode)
	}
	unmoved("a key")

	// The admin confirms, with a new token: it moves, sealed under its ID.
	code, hd, body := postHX(t, browser, site, path, url.Values{"launcher": {"l-b"}, "confirm": {rebindConfirm}, "token": {" tok-new-secret "}})
	onlyRow(t, code, hd, body, rebindDone+rebindDoneToken)
	if strings.Contains(body, "tok-") || strings.Contains(body, statusReplaced) {
		t.Fatalf("the answer shows a token, or the row is still from the replaced repository:\n%s", body)
	}
	l := connOf(t, db, "l-b")
	if l.Host != host || l.RepoID != "42" || l.UsableFor("acme/app", host, "42") != nil {
		t.Fatalf("after the move: %+v", l)
	}
	if plain, err := app.Launch.Sealer.Open("l-b", l.Sealed); err != nil || plain != "tok-new-secret" {
		t.Fatalf("the saved token opens as %q, %v", plain, err)
	}
	var moved int
	for _, e := range launcherEvents(app) {
		if e.Kind == events.LauncherRebound {
			moved++
			if e.Launcher != "l-b" || !strings.HasSuffix(e.Detail, ", with a new token") || strings.Contains(e.Detail, "tok-") {
				t.Errorf("moved event %+v", e)
			}
			if got := eventText(e); !strings.Contains(got, "from the replaced repository to this one, with a new token") {
				t.Errorf("What happened says %q", got)
			}
		}
	}
	if moved != 1 {
		t.Errorf("%d moved events, want 1", moved)
	}
	// Again: it is this repository's now.
	if code, _ := postPage(t, browser, site, path, url.Values{"launcher": {"l-b"}, "confirm": {rebindConfirm}}); code != http.StatusConflict {
		t.Fatalf("a second move: %d", code)
	}
}

// #56: while the repository's current ID can't be read, nothing moves
// (fail closed), and without a store that can move launchers neither.
func TestLauncherRebindRefusedUnknown(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := connSite(t)
	app.RepoIDs = fixedRepoID("42")
	db.mu.Lock()
	old := db.saved["l-b"]
	old.Host, old.RepoID = app.GitHub.Host(), "41"
	db.saved["l-b"] = old
	db.mu.Unlock()
	const path = "/r/acme/app/agents/launcher-rebind"
	v := url.Values{"launcher": {"l-b"}, "confirm": {rebindConfirm}}
	if code, _ := postPage(t, browser, site, path, v); code != http.StatusServiceUnavailable {
		t.Fatalf("a store that can't move launchers: %d", code)
	}
	app.Launch.Store = rebindDB{db}
	app.RepoIDs = &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return "", github.ErrIDUnknown }}
	if code, body := postPage(t, browser, site, path, v); code != http.StatusServiceUnavailable || !strings.Contains(html.UnescapeString(body), errRepoIDNow) {
		t.Fatalf("the ID unknown: %d %s", code, body)
	}
	if l := connOf(t, db, "l-b"); l.RepoID != "41" {
		t.Fatalf("moved: %+v", l)
	}
}

// #56: a reviewer run of a launcher from the replaced repository gets no
// approval key (one bound to the old repository would be refused on
// every approval), and says why; once an admin moves the launcher, the
// next reviewer start's key is accepted by approve_pr.
func TestReboundReviewerKeyCounts(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	db := withReviewerKey(t, app, "octo", 1)
	rb := rebindDB{db}
	app.Launch.Store = rb
	app.RepoIDs = fixedRepoID("4242")
	app.Issued.CurrentID = app.CurrentRepoID
	host := app.GitHub.Host()
	db.mu.Lock()
	l := db.saved["l-1"]
	l.Host, l.RepoID = host, "41"
	db.saved["l-1"] = l
	db.mu.Unlock()

	ans := startInfoAs(t, app, "s-00000000a1")
	if ans.ApprovalKey != "" || ans.ApprovalKeyMissing != keyMissingReplaced {
		t.Fatalf("a replaced repository's reviewer start: key given %v, missing %q", ans.ApprovalKey != "", ans.ApprovalKeyMissing)
	}
	if ok, err := rb.RebindLauncher(context.Background(), "acme/app", "l-1", l, store.LauncherRebind{Host: host, RepoID: "4242"}); err != nil || !ok {
		t.Fatalf("rebind: %v %v", ok, err)
	}
	key := startInfoAs(t, app, "s-00000000a1").ApprovalKey
	if key == "" {
		t.Fatal("no approval key after the launcher was moved")
	}
	if _, err := app.approveWithKey(connectorCtx("octo", 1), "octo/rev-s-00000000a1", key); err != nil {
		t.Fatalf("approval with the moved launcher's key: %v", err)
	}
}

// "Use for this repository" names a connection by every role it starts.
func TestRebindFormNamesEveryRole(t *testing.T) {
	t.Parallel()
	s := &Server{}
	l := launcher.Launcher{ID: "l1", Kind: "x", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}}
	if got := s.rebindFormOf("acme/app", l, "").Name; !strings.Contains(got, "Builder, reviewer") {
		t.Errorf("name = %q", got)
	}
}
