package operator

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// peopleFake is the accounts and roles in memory, on top of the cases.
type peopleFake struct {
	*fake
	accounts []store.OperatorPerson // newest first
	detail   map[int64]store.OperatorPersonDetail
	roles    []store.OperatorRole
	rolesErr bool
}

func (p *peopleFake) OperatorAccounts(_ context.Context, q string, before int64, limit int) ([]store.OperatorPerson, error) {
	var out []store.OperatorPerson
	for _, a := range p.accounts {
		if (before == 0 || a.ID < before) && strings.Contains(strings.ToLower(a.Name), strings.ToLower(q)) && len(out) < limit {
			out = append(out, a)
		}
	}
	return out, nil
}

func (p *peopleFake) OperatorPersonOf(_ context.Context, id int64) (store.OperatorPersonDetail, bool, error) {
	d, ok := p.detail[id]
	return d, ok, nil
}

func (p *peopleFake) OperatorWorkspacePeople(context.Context, string, int) ([]store.OperatorRole, error) {
	if p.rolesErr {
		return nil, errDown
	}
	return p.roles, nil
}

func peopleText(v *View) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s | %s | empty=%q unread=%v\n", v.Head.Title, v.Head.Line, v.Empty, v.Unread)
	if p := v.People; p != nil {
		for _, r := range p.Rows {
			fmt.Fprintf(&b, "row: %s | %s | %s\n", r.Title, r.Line, r.Action.Href)
		}
		fmt.Fprintf(&b, "older: %s q=%s\n", p.Older, p.Q)
	}
	if p := v.Person; p != nil {
		fmt.Fprintf(&b, "signin: %s\nnote: %s\n", p.SignIns, p.Note)
		if p.Workspaces != nil {
			for _, r := range p.Workspaces.Rows {
				fmt.Fprintf(&b, "role: %v\n", r)
			}
			for _, r := range p.Steps.Rows {
				fmt.Fprintf(&b, "steps: %v\n", r)
			}
		}
	}
	if w := v.Workspace; w != nil && w.People != nil {
		fmt.Fprintf(&b, "people unread=%v note=%q\n", w.People.Unread, w.People.Note)
		for _, r := range w.People.Rows {
			fmt.Fprintf(&b, "role: %s | %s | %s\n", r.Title, r.Line, r.Action.Href)
		}
	}
	return b.String()
}

func peopleSite(t *testing.T, f *peopleFake, admin bool) string {
	t.Helper()
	s := siteWith(t, f.fake, admin, "me", func(d *Deps) {
		d.Store = func() Store { return f }
		d.Render = func(w http.ResponseWriter, _ *http.Request, v *View) { fmt.Fprint(w, peopleText(v)) }
	})
	return s.URL
}

func TestPeoplePagesAreNotFoundForAnyoneWhoDoesNotRunTheServer(t *testing.T) {
	t.Parallel()
	f := &peopleFake{fake: twoCases(), accounts: []store.OperatorPerson{{ID: 3, Name: "octo", Created: t0}}, detail: map[int64]store.OperatorPersonDetail{3: {}}}
	u := peopleSite(t, f, false)
	for _, path := range []string{"/admin/people", "/admin/person/3", "/admin/person/99"} {
		if code, _, _ := do(t, "GET", u+path, nil); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", path, code)
		}
	}
	// A store with no people reads the same.
	plain := site(t, twoCases(), true, "me")
	if code, _, _ := do(t, "GET", plain.URL+"/admin/people", nil); code != http.StatusNotFound {
		t.Errorf("no people store: %d, want 404", code)
	}
	admin := peopleSite(t, f, true)
	if code, _, _ := do(t, "GET", admin+"/admin/person/99", nil); code != http.StatusNotFound {
		t.Errorf("unknown account: %d, want 404", code)
	}
	if code, _, _ := do(t, "GET", admin+"/admin/person/x", nil); code != http.StatusNotFound {
		t.Errorf("bad id: %d, want 404", code)
	}
}

func TestPeopleListIsOneBoundedPageAndHidesAnAddress(t *testing.T) {
	t.Parallel()
	f := &peopleFake{fake: twoCases()}
	for id := int64(40); id > 0; id-- {
		name := fmt.Sprintf("user%d", id)
		if id == 40 {
			name = "someone@example.com"
		}
		f.accounts = append(f.accounts, store.OperatorPerson{ID: id, Name: name, Created: t0.Add(-time.Hour)})
	}
	u := peopleSite(t, f, true)
	_, _, body := do(t, "GET", u+"/admin/people", nil)
	if n := strings.Count(body, "row: "); n != peoplePage {
		t.Errorf("%d rows, want %d:\n%s", n, peoplePage, body)
	}
	if strings.Contains(body, "example.com") || !strings.Contains(body, "row: Account 40 | Joined 1 hours ago") {
		t.Errorf("an address is on the page:\n%s", body)
	}
	if !strings.Contains(body, "older: /admin/people?before=16 q=") {
		t.Errorf("no link to the next page:\n%s", body)
	}
	_, _, body = do(t, "GET", u+"/admin/people?before=16&q=user", nil)
	if !strings.Contains(body, "older:  q=user") || strings.Count(body, "row: ") != 15 {
		t.Errorf("last page:\n%s", body)
	}
	_, _, body = do(t, "GET", u+"/admin/people?"+url.Values{"q": {"zzz"}}.Encode(), nil)
	if !strings.Contains(body, "Nobody's name or login holds that") {
		t.Errorf("empty search:\n%s", body)
	}
}

func TestPersonShowsWhereTheyStoppedAndForHowLong(t *testing.T) {
	t.Parallel()
	f := &peopleFake{fake: twoCases(), detail: map[int64]store.OperatorPersonDetail{
		5: {OperatorPerson: store.OperatorPerson{ID: 5, Name: "idle", Created: t0.Add(-72 * time.Hour)}, SignIns: []string{"Code host"}},
		6: {OperatorPerson: store.OperatorPerson{ID: 6, Name: "octo", Created: t0.Add(-100 * time.Hour)}, SignIns: []string{"Code host", "Company sign-in"}, LastSeen: t0.Add(-time.Hour),
			Workspaces: []store.OperatorPersonWorkspace{
				{Owner: "acme", Role: "admin", Keys: 2, Agents: 1, Code: t0.Add(-90 * time.Hour), Agent: t0.Add(-5 * time.Hour)},
				{Owner: "other", Role: "member", Code: t0.Add(-50 * time.Hour)},
			}},
		7: {OperatorPerson: store.OperatorPerson{ID: 7, Name: "done", Created: t0.Add(-100 * time.Hour)},
			Workspaces: []store.OperatorPersonWorkspace{{Owner: "acme", Role: "owner", Code: t0, Agent: t0, Taken: t0, Merged: t0}}},
	}}
	u := peopleSite(t, f, true)
	_, _, body := do(t, "GET", u+"/admin/person/5", nil)
	if !strings.Contains(body, "Signed in and stopped there: no workspace yet, for 3 days.") || strings.Contains(body, "role:") {
		t.Errorf("signed in and did nothing:\n%s", body)
	}
	_, _, body = do(t, "GET", u+"/admin/person/6", nil)
	for _, want := range []string{"Stopped before a first task, for 5 hours.", "signin: Code host, Company sign-in", "role: [", "Roles that come from the code host aren't saved"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}
	_, _, body = do(t, "GET", u+"/admin/person/7", nil)
	if !strings.Contains(body, "Got as far as a first merge.") {
		t.Errorf("done:\n%s", body)
	}
}

func TestWorkspacePageListsItsPeople(t *testing.T) {
	t.Parallel()
	f := &peopleFake{fake: twoCases(), roles: []store.OperatorRole{{Account: 6, Name: "octo", Role: "admin"}, {Account: 8, Name: "a@b.co", Role: "viewer"}}}
	f.workspaces = map[string]store.OrgRow{"acme": {Org: "acme", Repos: 2, Added: t0.Add(-24 * time.Hour)}}
	u := peopleSite(t, f, true)
	_, _, body := do(t, "GET", u+"/admin/workspace/acme", nil)
	for _, want := range []string{"role: octo | Admin | /admin/person/6", "role: Account 8 | Viewer | /admin/person/8", "aren't saved"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "a@b.co") {
		t.Errorf("an address:\n%s", body)
	}
	f.rolesErr = true
	_, _, body = do(t, "GET", u+"/admin/workspace/acme", nil)
	if !strings.Contains(body, "people unread=true") {
		t.Errorf("a failed read is said:\n%s", body)
	}
}
