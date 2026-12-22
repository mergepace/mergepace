package web

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/store"
)

// "Delete this organization's data" shows only to the owner of a personal
// account: for an organization (octo is an admin of acme/app, not acme)
// it is hidden, and pressing it anyway deletes nothing.
func TestDeleteOrgDataHiddenForOrganizations(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	_, page := get(t, c, srv+"/r/acme/app/stop")
	if !strings.Contains(page, "Stop using Mergepace") || strings.Contains(page, "Delete this organization") {
		t.Fatalf("an admin of a repository sees the button for its organization:\n%s", page)
	}
	req, _ := http.NewRequest(http.MethodPost, srv+"/r/acme/app/stop", strings.NewReader("delete=org"))
	req.Header.Set("Origin", srv)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(b), "Only the account&#39;s owner, or an admin of the organization") {
		t.Errorf("pressed by a repository admin: %d\n%s", resp.StatusCode, b)
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	if len(od.asked) != 0 {
		t.Errorf("deleting was asked for: %+v", od.asked)
	}
	// Nothing else of Stop using ran either.
	if _, ok := fl.saved["web"]; !ok {
		t.Error("a launcher was removed")
	}
}

// The code host naming the session's account as the owner isn't enough:
// whoever takes a renamed owner's old login can make a repository under
// the old name. The owner's account ID recorded for an earlier deletion on
// the same code host must match too. A repository ID in saved settings
// doesn't count: that person can install the app on their own repository
// under the old login and save its settings, which records its ID. Without
// a match the owner is refused and told to remove the app instead (#2043).
func TestDeleteOrgDataNeedsARecordedID(t *testing.T) {
	t.Parallel()
	appKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		repoID  string           // octo/app's recorded ID; "" for none
		deleted *store.OrgDelete // octo's earlier deletion, if any
		allowed bool
	}{
		{"repository recorded by its holder's saved settings", "5", nil, false},
		{"repository recorded on another code host", "5@example.com", nil, false},
		{"another repository recorded", "6", nil, false},
		{"nothing recorded", "", nil, false},
		{"owner recorded", "", &store.OrgDelete{Org: "octo", OwnerID: "1"}, true},
		{"another owner recorded", "", &store.OrgDelete{Org: "octo", OwnerID: "2"}, false},
		{"owner recorded on another host", "", &store.OrgDelete{Org: "octo", Host: "example.com", OwnerID: "1"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c, _, fl, _ := stopSite(t)
			od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
			app.Launch.Store = orgDeleteLaunchers{fl, od}
			app.App = ghapp.New(1, appKey, app.GitHub.BaseURL)
			ownerHost(t, app, h, http.StatusOK, 1)
			if id, host, ok := strings.Cut(tc.repoID, "@"); ok {
				recordRepoOn(t, app, host, id)
			} else if tc.repoID != "" {
				recordRepo(t, app, tc.repoID)
			}
			if d := tc.deleted; d != nil {
				if d.Host == "" {
					d.Host = app.GitHub.Host()
				}
				d.Finished = app.Now()
				od.rows["octo"] = *d
			}
			req := ownerRequest(srv, c)
			id, err := app.mayDeleteOrg(req(http.MethodGet, ""), "octo/app", true)
			ok := id > 0
			if tc.allowed {
				if !ok || err != nil {
					t.Fatalf("may delete: %v, %v", ok, err)
				}
				return
			}
			if ok || !errors.Is(err, errOwnerUnrecorded) {
				t.Fatalf("may delete: %v, %v; want errOwnerUnrecorded", ok, err)
			}
			v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
			if v == nil || v.Refused != ownerUnrecordedText || !v.Uninstall {
				t.Fatalf("view: %+v", v)
			}
			rec := httptest.NewRecorder()
			app.renderStop(rec, req(http.MethodGet, ""), "octo/app", &leaveView{Org: v}, "")
			if page := rec.Body.String(); !strings.Contains(page, "The next push or pull request in this account records it") || !strings.Contains(page, "remove the Mergepace app from this account and add it again") || !strings.Contains(page, `href="/docs/how-to/uninstall"`) || strings.Contains(page, `name="delete"`) {
				t.Errorf("page:\n%s", page)
			}
			rec = httptest.NewRecorder()
			app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "octo/app")
			if page := rec.Body.String(); rec.Code != http.StatusForbidden || !strings.Contains(page, "remove the Mergepace app from this account and add it again") || !strings.Contains(page, `href="/docs/how-to/uninstall"`) {
				t.Errorf("pressed: %d\n%s", rec.Code, rec.Body.String())
			}
			od.mu.Lock()
			defer od.mu.Unlock()
			if len(od.asked) != 0 {
				t.Errorf("deleting was asked for: %+v", od.asked)
			}
		})
	}
}

// On a server without the GitHub App there's no app to remove, so an
// owner with nothing recorded is told to ask whoever runs the server, on
// the page and when pressing the button, with no uninstall link; nothing
// is asked (#2222).
func TestDeleteOrgDataUnrecordedWithoutApp(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	app.App = nil
	ownerHost(t, app, h, http.StatusOK, 1)
	req := ownerRequest(srv, c)
	if id, err := app.mayDeleteOrg(req(http.MethodGet, ""), "octo/app", false); id != 0 || !errors.Is(err, errOwnerUnrecorded) {
		t.Fatalf("may delete: %v, %v; want errOwnerUnrecorded", id, err)
	}
	v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
	if v == nil || v.Refused != ownerUnrecordedNoAppText || v.Uninstall {
		t.Fatalf("view: %+v", v)
	}
	// Someone who doesn't run the server is told to ask, with no server
	// path (#2368).
	const said = "Ask whoever runs this server to remove it."
	rec := httptest.NewRecorder()
	app.renderStop(rec, req(http.MethodGet, ""), "octo/app", &leaveView{Org: v}, "")
	if page := rec.Body.String(); !strings.Contains(page, said) || strings.Contains(page, "Remove the Mergepace app") || strings.Contains(page, `href="/docs/how-to/uninstall"`) || strings.Contains(page, `name="delete"`) ||
		strings.Contains(page, "/admin") {
		t.Errorf("page:\n%s", page)
	}
	rec = httptest.NewRecorder()
	app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "octo/app")
	if page := rec.Body.String(); rec.Code != http.StatusForbidden || !strings.Contains(page, said) || strings.Contains(page, `<p class="hint"><a href="/docs/how-to/uninstall">`) {
		t.Errorf("pressed: %d\n%s", rec.Code, page)
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	if len(od.asked) != 0 {
		t.Errorf("deleting was asked for: %+v", od.asked)
	}
}

// #2368: on a server without the GitHub App, whoever runs it is offered
// Remove for the owner on the page itself (as on /admin, whose list is
// paged), with no server path to type; without a database, there's no
// Remove: a restart forgets it.
func TestDeleteOrgDataUnrecordedWithoutAppServerAdmin(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	app.App = nil
	app.ServerAdmins = []string{"octo"}
	ownerHost(t, app, h, http.StatusOK, 1)
	req := ownerRequest(srv, c)
	v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
	if v == nil || v.Refused != ownerUnrecordedNoAppAdminText {
		t.Fatalf("view: %+v", v)
	}
	rec := httptest.NewRecorder()
	app.renderStop(rec, req(http.MethodGet, ""), "octo/app", &leaveView{Org: v}, "")
	inOrder(t, rec.Body.String(), "you can remove it below", "Remove octo from this server", `action="/admin/remove"`, `name="org" value="octo"`,
		"<li>Settings of its repositories</li>", "Remove octo</button>")
	rec = httptest.NewRecorder()
	app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "octo/app")
	if page := rec.Body.String(); rec.Code != http.StatusForbidden || !strings.Contains(page, "you can remove it below") || !strings.Contains(page, `name="org" value="octo"`) {
		t.Errorf("pressed: %d\n%s", rec.Code, page)
	}

	// Without a database: no Remove, and the refusal says why.
	app.Launch.Store = fl
	if v := app.ownerUnrecordedView(req(http.MethodGet, ""), "octo"); v.Refused != ownerUnrecordedNoAppNoDBText {
		t.Errorf("no database: %+v", v)
	}
	rec = httptest.NewRecorder()
	app.renderStop(rec, req(http.MethodGet, ""), "octo/app", &leaveView{Org: &orgDeleteView{Owner: "octo", Refused: ownerUnrecordedNoAppNoDBText}}, "")
	if page := rec.Body.String(); strings.Contains(page, "/admin/remove") {
		t.Errorf("no database, Remove offered:\n%s", page)
	}
	// A server without a database can still keep claims in a state file
	// (serve -state), so the page doesn't promise a restart clears them.
	if page := rec.Body.String(); !strings.Contains(page, "goes when it restarts, and its agents&#39; claims when they expire.") {
		t.Errorf("no database, claims not named:\n%s", page)
	}
	od.mu.Lock()
	defer od.mu.Unlock()
	if len(od.asked) != 0 {
		t.Errorf("deleting was asked for: %+v", od.asked)
	}
}

// #2184: an admin of an organization (octo, admin of acme/app, whom GitHub
// names an admin of acme) sees "Delete this organization's data" and
// pressing it asks for acme's data by acme's own account ID. A member, a
// repository admin who isn't the organization's admin, someone who isn't a
// repository admin, or an answer that fails is refused as before.
func TestDeleteOrgDataOrgAdmin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		perm    string // octo's access to acme/app
		role    int    // 0: GitHub fails; else the status of /orgs/acme/memberships/octo
		body    string
		allowed bool
	}{
		{"organization admin", "admin", http.StatusOK, `{"state":"active","role":"admin","user":{"login":"octo","id":1}}`, true},
		{"repository admin, organization member", "admin", http.StatusOK, `{"state":"active","role":"member","user":{"login":"octo","id":1}}`, false},
		{"repository admin, not a member", "admin", http.StatusNotFound, `{"message":"Not Found"}`, false},
		{"repository admin, invitation pending", "admin", http.StatusOK, `{"state":"pending","role":"admin","user":{"login":"octo","id":1}}`, false},
		{"organization role unread", "admin", 0, "", false},
		{"organization admin, not a repository admin", "write", http.StatusOK, `{"state":"active","role":"admin","user":{"login":"octo","id":1}}`, false},
		// #2247: octo's old login, now held by another account (ID 2),
		// is the organization's admin: not the session's account.
		{"renamed login held by another account", "admin", http.StatusOK, `{"state":"active","role":"admin","user":{"login":"octo","id":2}}`, false},
		{"organization admin, no account ID", "admin", http.StatusOK, `{"state":"active","role":"admin"}`, false},
		// #2247: "Members: read" not accepted: refused, and the page
		// says how to accept it.
		{"members read not accepted", "admin", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c, _, fl, _ := stopSite(t)
			od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
			app.Launch.Store = ownerLaunchers{orgDeleteLaunchers{fl, od}, &fakeRepoOwners{owners: map[string]store.RepoOwners{"acme": {IDs: []int64{50}}}}}
			var roleAsked atomic.Int32
			gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/repos/acme/app":
					io.WriteString(w, `{"id":9,"full_name":"acme/app","owner":{"login":"acme","id":50}}`)
				case "/repos/acme/app/collaborators/octo/permission":
					fmt.Fprintf(w, `{"permission":%q,"user":{"login":"octo","id":1}}`, tc.perm)
				case "/orgs/acme/memberships/octo":
					roleAsked.Add(1)
					if tc.role == 0 {
						w.WriteHeader(http.StatusBadRequest)
						io.WriteString(w, `{"message":"bad"}`)
						return
					}
					w.WriteHeader(tc.role)
					io.WriteString(w, tc.body)
				default:
					h.serve(w, r)
				}
			}))
			t.Cleanup(gh.Close)
			app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
			req := ownerRequest(srv, c)
			noMembers := tc.role == http.StatusForbidden
			id, err := app.mayDeleteOrg(req(http.MethodGet, ""), "acme/app", true)
			if tc.allowed != (id == 50) || noMembers != errors.Is(err, errNoMembersRead) || !noMembers && err != nil {
				t.Fatalf("may delete: %d, %v", id, err)
			}
			if tc.perm != "admin" && roleAsked.Load() != 0 {
				t.Error("the organization was asked about someone who isn't a repository admin")
			}
			v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "acme/app")
			switch {
			case noMembers:
				if v == nil || v.Owner != "acme" || v.Refused != noMembersReadText("acme") || !strings.HasSuffix(v.MembersURL, "/organizations/acme/settings/installations") {
					t.Fatalf("view: %+v", v)
				}
				rec := httptest.NewRecorder()
				app.renderStop(rec, req(http.MethodGet, ""), "acme/app", &leaveView{Org: v, Left: app.stopLeft("acme/app")}, "")
				if p := rec.Body.String(); !strings.Contains(p, "administers organization acme yet. An owner of acme gives the Mergepace app") || !strings.Contains(p, `/organizations/acme/settings/installations" rel="noopener noreferrer">How ↗</a>`) || strings.Contains(p, `delete" value="org"`) {
					t.Fatalf("page:\n%s", p)
				}
			case tc.allowed != (v != nil) || v != nil && (v.Owner != "acme" || v.Refused != ""):
				t.Fatalf("view: %+v", v)
			}
			rec := httptest.NewRecorder()
			app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "acme/app")
			app.orgDeleter().wg.Wait()
			od.mu.Lock()
			asked := od.asked
			od.mu.Unlock()
			if tc.allowed {
				if rec.Code != http.StatusSeeOther || len(asked) != 1 || asked[0].Org != "acme" || asked[0].OwnerID != "50" || asked[0].By != "octo" {
					t.Fatalf("pressed: %d, asked %+v", rec.Code, asked)
				}
				return
			}
			if rec.Code != http.StatusForbidden || len(asked) != 0 {
				t.Fatalf("pressed: %d, asked %+v", rec.Code, asked)
			}
		})
	}
}

// #3105: an htmx press of "Delete this organization's data" swaps the
// block as the form does and brings the card into view, as the redirect
// to #org-delete-title does without script; a refusal in the card too.
func TestDeleteOrgDataHXShowsItsCard(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	ownerHost(t, app, h, http.StatusOK, 1)
	recordOwner(app, od, "1")
	req := ownerRequest(srv, c)
	const show = "outerHTML show:#org-delete-title:top"

	press := func() *httptest.ResponseRecorder {
		r := req(http.MethodPost, "delete=org")
		r.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		app.deleteOrgData(rec, r, "octo/app")
		return rec
	}
	orgDeleterOf := app.orgDeleter()
	rec := press()
	orgDeleterOf.wg.Wait()
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("HX-Reswap") != show || strings.Contains(body, "<html") || !strings.Contains(body, `id="org-delete-title"`) {
		t.Fatalf("pressed: %d %q\n%s", rec.Code, rec.Header().Get("HX-Reswap"), body)
	}

	// Without script: the redirect, no swap header.
	rec = httptest.NewRecorder()
	app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "octo/app")
	orgDeleterOf.wg.Wait()
	if rec.Header().Get("HX-Reswap") != "" {
		t.Errorf("without script: %q", rec.Header().Get("HX-Reswap"))
	}

	// A refusal is said in the card: it comes into view too.
	app.Launch.Store = fl // no store to delete with
	rec = press()
	if rec.Header().Get("HX-Reswap") != show || !strings.Contains(rec.Body.String(), `id="org-delete-title"`) {
		t.Errorf("refused: %d %q\n%s", rec.Code, rec.Header().Get("HX-Reswap"), rec.Body.String())
	}
}
