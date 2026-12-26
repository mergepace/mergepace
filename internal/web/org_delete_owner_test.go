package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/store"
)

// The owner of a personal account (octo, signed in, on octo/app) sees the
// button, with what goes per area and the link to Stop using; pressing it
// asks for the account's data by its ID, the batches run apart from the
// request, and the page shows how far they got, then when it finished.
func TestDeleteOrgDataOwner(t *testing.T) {
	t.Parallel()
	srv, app, h, c, _, fl, _ := stopSite(t)
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 3}
	app.Launch.Store = orgDeleteLaunchers{fl, od}
	// GitHub says octo's account ID is 1, the session's, and Mergepace
	// recorded that ID for an earlier deletion.
	ownerHost(t, app, h, http.StatusOK, 1)
	recordOwner(app, od, "1")
	req := ownerRequest(srv, c)
	v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
	if v == nil || v.Owner != "octo" || v.Deleting || v.Refused != "" {
		t.Fatalf("owner's view: %+v", v)
	}
	if app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "acme/app") != nil {
		t.Fatal("shown for another owner")
	}
	// The fake code host serves only acme/app's page: the part is drawn
	// there.
	render := func(v *orgDeleteView) string {
		rec := httptest.NewRecorder()
		renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "acme/app", &leaveView{Org: v, Left: app.stopLeft("acme/app")}, ""))
		return rec.Body.String()
	}
	page := render(v)
	for _, want := range []string{"Delete this account's data", "Connections and their secrets (first)", "Stats and history", `href="#stop-title"`, `name="delete" value="org"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q\n%s", want, page)
		}
	}
	if page := render(&orgDeleteView{Owner: "octo", Deleting: true, Done: 1, Total: 3, HasTotal: true}); !strings.Contains(page, "Deleting… (1 of 3)") || strings.Contains(page, `name="delete"`) {
		t.Errorf("while deleting:\n%s", page)
	}

	orgDeleterOf := app.orgDeleter()
	rec := httptest.NewRecorder()
	app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "octo/app")
	// Back to the page (Post/Redirect/Get), so reloading it sends nothing.
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/settings?repo=octo/app&open=leave#org-delete-title" {
		t.Fatalf("pressed: %d to %q\n%s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	orgDeleterOf.wg.Wait()
	od.mu.Lock()
	asked := od.asked
	od.mu.Unlock()
	if len(asked) != 1 || asked[0].Org != "octo" || asked[0].OwnerID != "1" || asked[0].By != "octo" {
		t.Fatalf("asked: %+v", asked)
	}
	v = app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
	if v == nil || v.Deleting || v.Finished.IsZero() {
		t.Fatalf("after the batches: %+v", v)
	}
	// Nothing on the code host or of Stop using changed.
	if _, ok := fl.saved["web"]; !ok {
		t.Error("a launcher was removed through Stop using")
	}
}

// A session whose login is the owner's but whose account ID isn't (the
// login was renamed and taken by another account since the session
// started), or whose repository can't be read, or with no code host to
// ask, sees no button and its press is refused, deleting nothing (fail
// closed). Only a read that failed says to try again (503), where the
// button would be and on the press; the others say to sign in as the
// owner (403).
func TestDeleteOrgDataNeedsTheOwnersAccountID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int // GitHub's answer for /repos/octo/app; 0: no code host
		id     int64
		want   int
		login  string // the owner's login in GitHub's answer; "" for octo
	}{
		{"another account", http.StatusOK, 2, http.StatusForbidden, ""},
		{"owner ID 0", http.StatusOK, 0, http.StatusForbidden, ""},
		{"no such repository", http.StatusNotFound, 0, http.StatusForbidden, ""},
		{"unreadable", http.StatusInternalServerError, 0, http.StatusServiceUnavailable, ""},
		{"no code host", 0, 0, http.StatusForbidden, ""},
		// Transferred: GitHub answers for the old name with the new
		// owner's login, even with the session's account ID (#2059).
		{"transferred to another login", http.StatusOK, 1, http.StatusForbidden, "acme"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c, _, fl, _ := stopSite(t)
			od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
			app.Launch.Store = orgDeleteLaunchers{fl, od}
			if tc.status == 0 {
				app.GitHub = nil
			} else {
				login := tc.login
				if login == "" {
					login = "octo"
				}
				ownerHostAs(t, app, h, tc.status, login, tc.id)
				recordOwner(app, od, "1")
			}
			req := ownerRequest(srv, c)
			v := app.orgDeleteFor(context.Background(), req(http.MethodGet, ""), "octo/app")
			if tc.want == http.StatusServiceUnavailable {
				if v == nil || v.Refused != ownerUncheckedText || v.Uninstall {
					t.Errorf("view: %+v", v)
				}
				rec := httptest.NewRecorder()
				renderStopPart(t, app, rec, stopData(context.Background(), app, req(http.MethodGet, ""), "octo/app", &leaveView{Org: v}, ""))
				if page := rec.Body.String(); !strings.Contains(page, "Mergepace couldn&#39;t check this account with GitHub. Try again in a minute.") || strings.Contains(page, `name="delete"`) {
					t.Errorf("page:\n%s", page)
				}
			} else if v != nil {
				t.Errorf("button shown: %+v", v)
			}
			code, page := pressOrgDelete(app, req)
			if code != tc.want {
				t.Errorf("pressed: %d, want %d", code, tc.want)
			}
			switch tc.want {
			case http.StatusServiceUnavailable:
				if !strings.Contains(page, "Mergepace couldn&#39;t check this account with GitHub. Try again in a minute.") {
					t.Errorf("503 page:\n%s", page)
				}
			case http.StatusForbidden:
				if !strings.Contains(page, "Only the account&#39;s owner, or an admin of the workspace, can delete its data here. Sign in as one of them.") {
					t.Errorf("403 page:\n%s", page)
				}
			}
			od.mu.Lock()
			defer od.mu.Unlock()
			if len(od.asked) != 0 {
				t.Errorf("deleting was asked for: %+v", od.asked)
			}
		})
	}
}

// #2052: with the owner's account ID recorded when its repositories were
// taken on, the real owner may delete at once, with nothing recorded by a
// deletion; whoever holds a renamed owner's old login (GitHub names their
// account, 1, but the repositories record the owner's, 2) is refused,
// even when an uninstall of theirs recorded their ID for a deletion. One
// repository taken on without an ID refuses unless a deletion recorded
// the owner's ID too (#2184), and two accounts' IDs refuse; with none
// recorded, #2043's check is unchanged. A deletion on the same code host
// that records another ID refuses, even when the repositories record the
// session's alone (#2184: between day 7, when the rows of repositories the
// app was removed from go, and day 30, whoever took the old login can
// install on their own repository and be the only ID recorded).
func TestDeleteOrgDataOwnerRecordedAtTakeOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		owners  store.RepoOwners
		readErr error
		deleted string // owner ID recorded by an earlier deletion; "" for none
		want    error  // nil: allowed
	}{
		{"owner recorded", store.RepoOwners{IDs: []int64{1}}, nil, "", nil},
		{"old login taken by another account", store.RepoOwners{IDs: []int64{2}}, nil, "1", errOwnerUnrecorded},
		{"a repository without an ID, the deletion's matches", store.RepoOwners{IDs: []int64{1}, Unrecorded: true}, nil, "1", nil},
		{"a repository without an ID, no deletion", store.RepoOwners{IDs: []int64{1}, Unrecorded: true}, nil, "", errOwnerUnrecorded},
		{"a repository without an ID, another's deletion", store.RepoOwners{IDs: []int64{1}, Unrecorded: true}, nil, "2", errOwnerUnrecorded},
		{"old login taken after the rows went, the uninstall's ID differs", store.RepoOwners{IDs: []int64{1}}, nil, "2", errOwnerUnrecorded},
		{"two accounts", store.RepoOwners{IDs: []int64{1, 2}}, nil, "1", errOwnerUnrecorded},
		{"none recorded, an earlier deletion's", store.RepoOwners{Unrecorded: true}, nil, "1", nil},
		{"none recorded", store.RepoOwners{Unrecorded: true}, nil, "", errOwnerUnrecorded},
		{"unread", store.RepoOwners{}, errors.New("database down"), "1", errOwnerUnchecked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, app, h, c, _, fl, _ := stopSite(t)
			od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}, batches: 1}
			app.Launch.Store = ownerLaunchers{orgDeleteLaunchers{fl, od}, &fakeRepoOwners{owners: map[string]store.RepoOwners{"octo": tc.owners}, err: tc.readErr}}
			ownerHost(t, app, h, http.StatusOK, 1)
			if tc.deleted != "" {
				recordOwner(app, od, tc.deleted)
			}
			req := ownerRequest(srv, c)
			id, err := app.mayDeleteOrg(req(http.MethodGet, ""), "octo/app", true)
			if (id == 1) != (tc.want == nil) || !errors.Is(err, tc.want) {
				t.Fatalf("may delete: %v, %v; want %v", id, err, tc.want)
			}
			rec := httptest.NewRecorder()
			app.deleteOrgData(rec, req(http.MethodPost, "delete=org"), "octo/app")
			od.mu.Lock()
			asked := od.asked
			od.mu.Unlock()
			switch tc.want {
			case nil:
				app.orgDeleter().wg.Wait()
				if rec.Code != http.StatusSeeOther || len(asked) != 1 || asked[0].OwnerID != "1" {
					t.Fatalf("pressed: %d, asked %+v", rec.Code, asked)
				}
			case errOwnerUnrecorded:
				_, shown := pressOrgDelete(app, req)
				if rec.Code != http.StatusForbidden || !strings.Contains(shown, "remove the Mergepace app from this account and add it again") || len(asked) != 0 {
					t.Fatalf("pressed: %d, asked %+v\n%s", rec.Code, asked, shown)
				}
			default:
				if rec.Code != http.StatusServiceUnavailable || len(asked) != 0 {
					t.Fatalf("pressed: %d, asked %+v", rec.Code, asked)
				}
			}
		})
	}
}
