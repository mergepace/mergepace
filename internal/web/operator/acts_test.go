package operator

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

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/admin"
)

// actsRig is a person's page with its actions, recording what they did.
type actsRig struct {
	f        *peopleFake
	mu       sync.Mutex
	signedIn time.Time
	login    string
	failWith string // DeleteAccount's answer
	outErr   error  // SignOut's
	out, del []int64
	url      string
}

func newActsRig(t *testing.T) *actsRig {
	t.Helper()
	g := &actsRig{signedIn: t0.Add(-time.Minute), login: "me", f: &peopleFake{fake: twoCases(), detail: map[int64]store.OperatorPersonDetail{
		5: {OperatorPerson: store.OperatorPerson{ID: 5, Name: "Mona Lisa", Created: t0}, CodeHost: []store.OperatorIdentity{{UserID: 50, Login: "mona"}},
			Workspaces: []store.OperatorPersonWorkspace{{Owner: "acme", Role: "owner", OnlyOwner: true}, {Owner: "other", Role: "owner"}}},
		6: {OperatorPerson: store.OperatorPerson{ID: 6, Name: "Company person", Created: t0}},
		// The operator's own account: me is their code host user ID.
		9: {OperatorPerson: store.OperatorPerson{ID: 9, Name: "Me", Created: t0}, CodeHost: []store.OperatorIdentity{{UserID: me, Login: "me"}}},
	}}}
	s := siteWith(t, g.f.fake, true, "", func(d *Deps) {
		d.Store = func() Store { return g.f }
		d.Login = func(*http.Request) string { g.mu.Lock(); defer g.mu.Unlock(); return g.login }
		d.Render = func(w http.ResponseWriter, _ *http.Request, v *View) { fmt.Fprint(w, actsText(v)) }
		d.SignedInAt = func(*http.Request) time.Time { g.mu.Lock(); defer g.mu.Unlock(); return g.signedIn }
		d.SignInAgain = func(back string) string { return "/sign-in?back=" + url.QueryEscape(back) }
		d.SignOut = func(_ context.Context, p store.OperatorPersonDetail) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.outErr != nil {
				return g.outErr
			}
			g.out = append(g.out, p.ID)
			return nil
		}
		d.DeleteAccount = func(_ context.Context, p store.OperatorPersonDetail) string {
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.failWith != "" {
				return g.failWith
			}
			g.del = append(g.del, p.ID)
			return ""
		}
	})
	g.url = s.URL
	return g
}

func (g *actsRig) set(f func()) { g.mu.Lock(); defer g.mu.Unlock(); f() }

func (g *actsRig) done() (out, del []int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]int64(nil), g.out...), append([]int64(nil), g.del...)
}

func actsText(v *View) string {
	var b strings.Builder
	fmt.Fprintf(&b, "page=%s problem=%q notice=%q reasons=%d\n", v.Page, v.Problem, v.Notice, len(v.ActReasons))
	if v.Person != nil && v.Person.Acts != nil {
		a := v.Person.Acts
		fmt.Fprintf(&b, "acts: signedout=%v self=%v signout=%v delete=%v fresh=%v only=%v\n", a.SignedOut, a.Self, a.SignOut, a.Delete, a.Fresh, a.OnlyOwner)
	}
	return b.String()
}

// The person's page offers both actions, says where they are the only
// Owner, and never offers either for the operator's own account (#832).
func TestPersonPageOffersItsActions(t *testing.T) {
	t.Parallel()
	g := newActsRig(t)
	for path, want := range map[string]string{
		"/admin/person/5": "acts: signedout=false self=false signout=true delete=true fresh=true only=[acme]",
		"/admin/person/6": "acts: signedout=false self=false signout=false delete=true fresh=true only=[]",
		"/admin/person/9": "acts: signedout=false self=true signout=false delete=false fresh=false only=[]",
	} {
		if _, _, body := do(t, "GET", g.url+path, nil); !strings.Contains(body, want) || !strings.Contains(body, "reasons=4") {
			t.Errorf("%s:\n%s\nwant %s", path, body, want)
		}
	}
	g.set(func() { g.signedIn = t0.Add(-admin.FreshFor) })
	if _, _, body := do(t, "GET", g.url+"/admin/person/5", nil); !strings.Contains(body, "fresh=false") {
		t.Errorf("an old sign-in reads fresh:\n%s", body)
	}
	g.set(func() { g.login = "" })
	if _, _, body := do(t, "GET", g.url+"/admin/person/5", nil); !strings.Contains(body, "signedout=true self=false signout=false delete=false") {
		t.Errorf("not signed in:\n%s", body)
	}
}

// Sign out everywhere needs a signed-in operator and a reason, ends the
// person's sign-ins and writes a line in the log naming the account by
// its number.
func TestSignOutEverywhereNeedsAReasonAndLogsIt(t *testing.T) {
	t.Parallel()
	g := newActsRig(t)
	post := func(id string, why string) (int, string, string) {
		return do(t, "POST", g.url+"/admin/person/"+id+"/sign-out", url.Values{"why": {why}})
	}
	if code, _, body := post("5", ""); code != http.StatusBadRequest || !strings.Contains(body, "Pick why") {
		t.Fatalf("no reason: %d %s", code, body)
	}
	if code, _, body := post("9", "they_asked"); code != http.StatusConflict || !strings.Contains(body, "Settings › How you sign in") {
		t.Fatalf("own account: %d %s", code, body)
	}
	if code, _, body := post("6", "they_asked"); code != http.StatusConflict || !strings.Contains(body, "only through a company") {
		t.Fatalf("company only: %d %s", code, body)
	}
	g.set(func() { g.outErr = ErrNoSignOut })
	if code, _, _ := post("5", "they_asked"); code != http.StatusConflict {
		t.Fatalf("server can't: %d", code)
	}
	g.set(func() { g.outErr = errors.New("down") })
	if code, _, body := post("5", "they_asked"); code != http.StatusServiceUnavailable || !strings.Contains(body, "Press Sign out everywhere again") {
		t.Fatalf("store down: %d %s", code, body)
	}
	g.set(func() { g.outErr, g.login = nil, "" })
	if code, _, _ := post("5", "they_asked"); code != http.StatusForbidden {
		t.Fatalf("not signed in: %d", code)
	}
	if out, _ := g.done(); len(out) != 0 || len(g.f.logged()) != 0 {
		t.Fatalf("a refused press did something: %v %v", out, g.f.logged())
	}
	g.set(func() { g.login = "me" })
	code, to, _ := post("5", "not_safe")
	if out, _ := g.done(); code != http.StatusSeeOther || to != "/admin/person/5?done=signed-out" || len(out) != 1 || out[0] != 5 {
		t.Fatalf("signed out: %d %q %v", code, to, out)
	}
	if got := g.f.logged(); len(got) != 1 || got[0] != (store.OperatorAct{At: t0, By: "me", What: "Signed account 5 out everywhere", Why: "Their sign-in may not be safe"}) {
		t.Fatalf("log: %+v", got)
	}
	if _, _, body := do(t, "GET", g.url+to, nil); !strings.Contains(body, msgSignedOut) {
		t.Errorf("no line after:\n%s", body)
	}
	if code, _, _ := post("99", "they_asked"); code != http.StatusNotFound {
		t.Errorf("unknown account: %d", code)
	}
}

// Delete account needs a sign-in from the last 15 minutes (else a new
// sign-in that comes back to the person's page, with nothing done), a
// reason, never the operator's own account, and its log line has
// neither the person's name nor their login.
func TestDeleteAccountNeedsAFreshSignInAndAReason(t *testing.T) {
	t.Parallel()
	g := newActsRig(t)
	post := func(id, why string, hx bool) (int, string, string) {
		t.Helper()
		if hx {
			c := newClient()
			req, _ := http.NewRequest("POST", g.url+"/admin/person/"+id+"/delete", strings.NewReader(url.Values{"why": {why}}.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("HX-Request", "true")
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			return resp.StatusCode, resp.Header.Get("HX-Redirect"), ""
		}
		return do(t, "POST", g.url+"/admin/person/"+id+"/delete", url.Values{"why": {why}})
	}
	g.set(func() { g.signedIn = t0.Add(-admin.FreshFor) })
	if code, to, _ := post("5", "they_asked", false); code != http.StatusSeeOther || to != "/sign-in?back=%2Fadmin%2Fperson%2F5" {
		t.Fatalf("old sign-in: %d %q", code, to)
	}
	if code, to, _ := post("5", "they_asked", true); code != http.StatusOK || to != "/sign-in?back=%2Fadmin%2Fperson%2F5" {
		t.Fatalf("old sign-in, htmx: %d %q", code, to)
	}
	g.set(func() { g.signedIn = t0 })
	if code, _, body := post("5", "", false); code != http.StatusBadRequest || !strings.Contains(body, "Pick why") {
		t.Fatalf("no reason: %d %s", code, body)
	}
	if code, _, body := post("9", "they_asked", false); code != http.StatusConflict || !strings.Contains(body, "Settings › How you sign in") {
		t.Fatalf("own account: %d %s", code, body)
	}
	g.set(func() { g.failWith = "Mergepace couldn't remove their connections just now." })
	if code, _, body := post("5", "they_asked", false); code != http.StatusServiceUnavailable || !strings.Contains(body, "couldn't remove their connections") {
		t.Fatalf("a step failed: %d %s", code, body)
	}
	g.set(func() { g.failWith, g.login = "", "" })
	if code, _, _ := post("5", "they_asked", false); code != http.StatusForbidden {
		t.Fatalf("not signed in: %d", code)
	}
	if _, del := g.done(); len(del) != 0 || len(g.f.logged()) != 0 {
		t.Fatalf("a refused press did something: %v %v", del, g.f.logged())
	}

	g.set(func() { g.login = "me" })
	code, to, _ := post("5", "they_asked", false)
	if _, del := g.done(); code != http.StatusSeeOther || to != "/admin/people?done=deleted" || len(del) != 1 || del[0] != 5 {
		t.Fatalf("deleted: %d %q %v", code, to, del)
	}
	got := g.f.logged()
	if len(got) != 1 || got[0].What != "Deleted account 5" || got[0].Why != "They asked for it" {
		t.Fatalf("log: %+v", got)
	}
	if line := fmt.Sprintf("%+v", got[0]); strings.Contains(strings.ToLower(line), "mona") {
		t.Errorf("the log names them: %s", line)
	}
}
