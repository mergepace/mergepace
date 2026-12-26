package web

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/store"
)

// page sends one request from login's browser and returns the status and
// the HTML (or text) answer.
func (ps *peopleSite) page(login, method, path string, form url.Values) (int, string) {
	ps.t.Helper()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	r, err := http.NewRequest(method, ps.site.URL+path, body)
	if err != nil {
		ps.t.Fatal(err)
	}
	r.Header.Set("Origin", ps.site.URL)
	if form != nil {
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	c := noFollowT(ps.t)
	if login != "" {
		c = ps.browsers[login]
	}
	resp, err := c.Do(r)
	if err != nil {
		ps.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func mustHave(t *testing.T, name, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("%s: missing %q in\n%s", name, w, body)
		}
	}
}

func mustNot(t *testing.T, name, body string, not ...string) {
	t.Helper()
	for _, w := range not {
		if strings.Contains(body, w) {
			t.Errorf("%s: has %q", name, w)
		}
	}
}

// The People tab is on an organization's page; a project has none.
// Owners and Admins get the forms; a Member sees the list and who to ask.
func TestPeopleTabShowsAndGives(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	code, body := ps.page("owner", "GET", "/w/acme/people", nil)
	if code != 200 {
		t.Fatalf("tab: %d %s", code, body)
	}
	mustHave(t, "owner's tab", body, `href="/w/acme/people" aria-current="page"`, "Change on GitHub ↗", "Owner of acme, from GitHub", "Give the role", "Make an invite link", "Nobody has a role given here yet.")
	// A project has no People tab: its old address leads to the project's
	// page, and roles are given on the workspace only (#808, #656).
	if code, moved := ps.page("owner", "GET", projectPage+"/people", nil); code != http.StatusMovedPermanently || !strings.Contains(moved, `href="`+projectPage+`"`) {
		t.Fatalf("project's People: %d %s", code, moved)
	}
	_, project := ps.page("owner", "GET", projectPage, nil)
	mustHave(t, "project page", project, projectNoSettingsText)
	mustNot(t, "project page", project, "Give the role", "Make an invite link")

	// Give ana Admin, bob Member; the answer is the tab with both.
	for login, role := range map[string]string{"ana": "admin", "bob": "member"} {
		code, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {login}, "role": {role}})
		if code != 200 {
			t.Fatalf("grant %s: %d %s", login, code, body)
		}
		mustHave(t, "grant "+login, body, login+" now has the "+roleName(role)+" role here.", "granted by owner")
	}
	if ps.person(peopleOrg, "ana")["role"] != "admin" || ps.person(peopleOrg, "bob")["role"] != "member" {
		t.Fatal("the grants are not in the People API's list")
	}

	// An Admin sees the forms, but Member and Viewer only; a Member sees
	// the list read-only and who to ask.
	_, body = ps.page("ana", "GET", "/w/acme/people", nil)
	mustHave(t, "admin's tab", body, "Give the role", `value="viewer"`)
	mustNot(t, "admin's tab", body, `name="role" value="owner"`, `name="role" value="admin"`)
	_, body = ps.page("bob", "GET", "/w/acme/people", nil)
	mustHave(t, "member's tab", body, "Only an Admin or Owner of workspace acme can give or remove roles.", "ana")
	mustNot(t, "member's tab", body, "Give the role", "Remove", "Make an invite link")

	// Every tab has Invite people for whoever may invite, leading to the
	// form, and not for a Member (#654).
	const invite = `<a class="button" href="/w/acme/people#invite">Invite people</a>`
	for _, login := range []string{"owner", "ana"} {
		for _, tab := range []string{"rules", "projects", "people"} {
			_, body = ps.page(login, "GET", "/w/acme/"+tab, nil)
			mustHave(t, login+" on "+tab, body, invite)
		}
	}
	_, body = ps.page("bob", "GET", "/w/acme/people", nil)
	mustNot(t, "member's Invite people", body, "Invite people")

	// A Member's post is refused with the API's words, nothing changes.
	code, body = ps.page("bob", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"cat"}, "role": {"viewer"}})
	if code != 403 {
		t.Fatalf("member's grant: %d", code)
	}
	mustHave(t, "member's grant", body, "Only an Admin or Owner of acme can give or remove")
	if ps.person(peopleOrg, "cat") != nil {
		t.Fatal("a Member gave a role")
	}

	// Remove goes through the API too.
	var account string
	if m := ps.person(peopleOrg, "bob"); m != nil {
		account, _ = m["account"].(string)
	}
	code, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"remove"}, "account": {account}})
	if code != 200 || ps.person(peopleOrg, "bob") != nil {
		t.Fatalf("remove: %d %s", code, body)
	}
	mustHave(t, "remove", body, "Removed.")

	// With htmx the answer is the People card alone, to swap in place.
	{
		r, _ := http.NewRequest("POST", ps.site.URL+"/w/acme/people", strings.NewReader(url.Values{"act": {"grant"}, "login": {"cat"}, "role": {"viewer"}}.Encode()))
		r.Header.Set("Origin", ps.site.URL)
		r.Header.Set("HX-Request", "true")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := ps.browsers["owner"].Do(r)
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		mustHave(t, "htmx", string(raw), `<section class="card" id="people"`, "cat now has the Viewer role here.")
		mustNot(t, "htmx", string(raw), "<html", `id="answer"`)
	}

	// A login nobody has says so.
	code, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ghost"}, "role": {"member"}})
	if code != 422 {
		t.Fatalf("ghost: %d", code)
	}
	mustHave(t, "ghost", body, "GitHub has no account ghost.")
}

// An invite link is made (shown once), listed without its token,
// withdrawn, and accepted with the People API; the invite page is the same
// for every link and holds no token.
func TestPeopleTabInvites(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"invite"}, "role": {"viewer"}})
	if code != 200 {
		t.Fatalf("invite: %d %s", code, body)
	}
	mustHave(t, "made", body, `id="invite-link"`, "/invite#mpi_", "Copy", "shown only this once")
	i := strings.Index(body, "/invite#")
	token := body[i+len("/invite#") : i+strings.IndexAny(body[i:], `"`)]
	token = strings.TrimSpace(token)

	_, body = ps.page("owner", "GET", "/w/acme/people", nil)
	mustHave(t, "listed", body, "Open invites", "Invite link for Viewer", "Withdraw")
	mustNot(t, "listed", body, token)

	// Withdraw it; then it can't be accepted.
	_, list := ps.call("owner", "GET", "/api/v1/levels/people?"+peopleOrg, "")
	invites, _ := list["invites"].([]any)
	if len(invites) != 1 {
		t.Fatalf("invites: %v", list["invites"])
	}
	id := invites[0].(map[string]any)["id"].(float64)
	code, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"withdraw"}, "invite": {strconvF(id)}})
	if code != 200 {
		t.Fatalf("withdraw: %d %s", code, body)
	}
	mustHave(t, "withdrawn", body, "The invite link no longer works.")
	mustNot(t, "withdrawn", body, "Invite link for Viewer")
	if code, _ := ps.call("cat", "POST", "/api/v1/invites/accept", `{"token":"`+token+`"}`); code != http.StatusGone {
		t.Fatalf("accept a withdrawn link: %d", code)
	}

	// A new one is accepted by cat, who then shows in the list.
	_, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"invite"}, "role": {"member"}})
	i = strings.Index(body, "/invite#")
	token = body[i+len("/invite#") : i+strings.IndexAny(body[i:], `"`)]
	if code, out := ps.call("cat", "POST", "/api/v1/invites/accept", `{"token":"`+token+`"}`); code != 200 {
		t.Fatalf("accept: %d %v", code, out)
	}
	if m := ps.person(peopleOrg, "cat"); m == nil || m["role"] != "member" {
		t.Fatalf("cat: %v", m)
	}

	// The invite page: the same for everyone, nothing of the link in it;
	// signed out it asks to sign in, signed in it offers Join.
	code, body = ps.page("", "GET", "/invite", nil)
	if code != 200 {
		t.Fatalf("invite page: %d", code)
	}
	mustHave(t, "signed out", body, "Sign in with GitHub to join", "/login?next=%2Finvite")
	mustNot(t, "signed out", body, `id="invite-join"`, token)
	_, body = ps.page("ana", "GET", "/invite", nil)
	// Signed in, the page has the place where the script names what the
	// link gives (the preview) before Join (#4615).
	mustHave(t, "signed in", body, `id="invite-join"`, `id="invite-what"`, `id="invite-sees"`)
	mustNot(t, "signed out", func() string { _, b := ps.page("", "GET", "/invite", nil); return b }(), `id="invite-sees"`)
	if js, err := staticFS.ReadFile("static/app.js"); err != nil || !strings.Contains(string(js), `post("/api/v1/invites/preview")`) {
		t.Error("the invite page's script doesn't ask for the preview before Join")
	}
}

func strconvF(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// The People tab says in one line what each person owns here, folded open
// to the list with links to where each is managed; a person who owns
// nothing here gets no line; no secret shows.
func TestPeopleTabShowsWhatEachOwns(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	if code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"bob"}, "role": {"member"}}); code != 200 {
		t.Fatalf("grant: %d %s", code, body)
	}
	if code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ana"}, "role": {"viewer"}}); code != 200 {
		t.Fatalf("grant: %d %s", code, body)
	}
	id, _ := strconv.ParseInt(ps.person(peopleOrg, "bob")["account"].(string), 10, 64)
	ps.owned.Store(id, store.Owned{
		Launchers: []launcher.Launcher{
			{ID: "l1", Level: launcher.LevelRepo, Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Sealed: []byte("sealed-secret")},
			{ID: "l2", Level: launcher.LevelOrg, LevelKey: "github.com:50", Repo: "acme", Kind: "claudecode", Role: launcher.RoleReviewer},
		},
		LaunchersTotal:   2,
		Keys:             []store.OwnedKey{{ID: "n-1", Repo: "acme/app", Name: "ci"}, {ID: "n-2", Repo: "acme/app", Name: "ops"}, {ID: "n-3", Repo: "acme/app"}},
		KeysTotal:        205,
		Connections:      []store.OwnedConnection{{ID: "c1", Level: "org", LevelID: "github.com:50", Integration: "linear"}},
		ConnectionsTotal: 1,
	})
	_, body := ps.page("owner", "GET", "/w/acme/people", nil)
	mustHave(t, "owns", body, "Added 2 launchers, made 205 access keys, 1 connection",
		`href="/r/acme/app/agents?open=connections"`, `href="/w/acme/rules"`, `href="/r/acme/app/agents?open=keys"`,
		"webhook for builder in acme/app", "claudecode for reviewer in the workspace", "linear in the workspace", "and 202 more")
	mustNot(t, "owns", body, "sealed-secret")
	if n := strings.Count(body, `class="owns"`); n != 1 {
		t.Errorf("%d owns lines, want 1 (ana owns nothing here)", n)
	}
	// A Viewer sees it too.
	_, body = ps.page("ana", "GET", "/w/acme/people", nil)
	mustHave(t, "viewer's tab", body, "Added 2 launchers")
}

// The People tab has one form, "Invite someone": pick a role, then send
// emails or make a link; a login and the company sign-in are folds. What
// was typed stays when nothing was sent (#655).
func TestPeopleTabInviteForm(t *testing.T) {
	t.Parallel()
	o := &inviteOutbox{sent: map[string]notifier.Message{}}
	ps := newPeopleSite(t, withOutbox(o, io.Discard))
	_, body := ps.page("owner", "GET", "/w/acme/people", nil)
	mustHave(t, "tab", body, `id="invite"`, `name="emails"`, `value="invite-email">Send<`, `value="invite">Make an invite link<`,
		`<details class="more" id="grant-fold"><summary>Or add them by login`, `value="member" checked`)
	if form, list := strings.Index(body, `id="invite"`), strings.Index(body, `id="given-title"`); form > list {
		t.Error("Invite someone is below the lists")
	}
	if n := strings.Count(body[strings.Index(body, `id="people"`):strings.Index(body, `id="given-title"`)], `class="primary"`); n != 1 {
		t.Errorf("%d filled buttons, want 1", n)
	}

	send := func(role, emails string) (int, string) {
		return ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"invite-email"}, "role": {role}, "emails": {emails}})
	}
	code, body := send("viewer", "cat@example.com nope")
	if code != http.StatusUnprocessableEntity {
		t.Errorf("a bad address: %d", code)
	}
	mustHave(t, "a bad address", body, "isn&#39;t an email address", ">cat@example.com nope</textarea>", `value="viewer" checked`)
	if code, body = send("member", strings.Repeat("x@example.com ", 3)+strings.Join(func() (out []string) {
		for i := range 21 {
			out = append(out, fmt.Sprintf("p%d@example.com", i))
		}
		return out
	}(), ",")); code != http.StatusUnprocessableEntity || !strings.Contains(body, "at most 20 invites at a time") {
		t.Errorf("too many: %d", code)
	}
	code, body = send("viewer", "cat@example.com, dan@example.com")
	if code != 200 {
		t.Fatalf("send: %d %s", code, body)
	}
	mustHave(t, "sent", body, "Invited cat@example.com, dan@example.com.", "Viewer, emailed by owner", "Withdraw the invite for dan@example.com")
	mustNot(t, "sent", body, "mpi_", "</textarea>cat")
	// A failed login opens its fold again.
	_, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ghost"}, "role": {"member"}})
	mustHave(t, "a login nobody has", body, `id="grant-fold" open`)
}
