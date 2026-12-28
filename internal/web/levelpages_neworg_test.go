package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// makeNew posts New workspace and returns where it goes.
func makeNew(o *levelPageSite, v url.Values) *httptest.ResponseRecorder {
	return postAs(o, newOrgPath, v)
}

// postAs posts the form v to path as octo, and returns the answer.
func postAs(o *levelPageSite, path string, v url.Values) *httptest.ResponseRecorder {
	r := o.signedIn(httptest.NewRequest(http.MethodPost, path, strings.NewReader(v.Encode())))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	return w
}

// New workspace asks its name and where its code is on one page (#681): a
// code account the person owns that is in no workspace, or in the one
// Mergepace made for it and nobody has set up; never one in a workspace
// people use, or one they don't own. None is picked in advance, and one in no
// workspace is connected only after what that changes is shown and a yes.
func TestNewOrganization(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web", "gamma/x", "used/x", "theirs/x"}, map[string]string{"beta": "60", "gamma": "70", "used": "80", "theirs": "90"})
	for login, id := range map[string]string{"acme": "50", "beta": "60", "gamma": "70", "used": "80", "theirs": "90"} {
		role := "admin"
		if login == "theirs" {
			role = "member"
		}
		o.gh("/orgs/"+login+"/memberships/octo", `{"state":"active","role":"`+role+`","user":{"login":"octo","id":1},"organization":{"login":"`+login+`","id":`+id+`}}`)
	}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore {
		return joinLevels{&orgPageLevels{pageLevels: o.fl, orgPageStore: f}}
	})
	f.setUp = map[string]bool{fabrikamID: true}
	const gammaWS = "0192f0a0-0000-7000-8000-0000000000c1"
	f.add(workspaces.Workspace{ID: gammaWS, Name: "gamma", Slug: "gamma"}, workspaces.Account{Host: "github.com", OwnerID: "70", Login: "gamma"})
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000c2", Name: "Used", Slug: "used", MadeBy: workspaces.Person{ID: "2"}}, workspaces.Account{Host: "github.com", OwnerID: "80", Login: "used"})

	page := mustGet(t, o, newOrgPath)
	wantIn(t, "form", page, "New workspace", `action="/organizations/new"`, `name="name"`, "Make workspace", "Where's the code?",
		`value="github.com:60"`, "GitHub organization beta", `value="github.com:70"`, "Now in workspace gamma, which nobody has set up", `value="skip" checked`, "I'll add it later")
	for _, not := range []string{`value="github.com:50"`, `value="github.com:80"`, `value="github.com:90"`} {
		if strings.Contains(page, not) {
			t.Errorf("the form offers %s", not)
		}
	}

	opens := func(name, code, to string) {
		t.Helper()
		if w := makeNew(o, url.Values{"name": {name}, "code": {code}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != to {
			t.Fatalf("%s with %s: %d to %q, want %s", name, code, w.Code, w.Header().Get("Location"), to)
		}
	}
	// With a free account: what connecting it changes shows first, and nothing
	// is made without a yes to those lines.
	for _, v := range []url.Values{{}, {"confirm": {"yes"}}, {"confirm": {"yes"}, "seen": {"0000000000000000"}}} {
		v.Set("name", " Fresh Co ")
		v.Set("code", "github.com:60")
		w := makeNew(o, v)
		if code, _ := o.get("/w/fresh-co"); w.Code != http.StatusOK || code != http.StatusNotFound || f.linkedTo("github.com", "60") != "" {
			t.Fatalf("%v: %d, its page %d, beta in %q", v, w.Code, code, f.linkedTo("github.com", "60"))
		}
		page = w.Body.String()
		wantIn(t, "the question", page, "Make workspace Fresh Co and connect GitHub organization beta?", "to workspace Fresh Co changes 1 repository:",
			"beta/web changes:", "Nothing changes until you connect it.", "Make and connect", "Not now")
	}
	// Yes: made, linked, and its page opens.
	if w := makeNew(o, url.Values{"name": {"Fresh Co"}, "code": {"github.com:60"}, "confirm": {"yes"}, "seen": {seenIn(t, page)}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/fresh-co" {
		t.Fatalf("yes: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if got, ok, _ := f.WorkspaceOfAccount(t.Context(), "github.com", "60"); !ok || got.Name != "Fresh Co" {
		t.Errorf("beta is in %+v", got)
	}
	// With one in the workspace Mergepace made: that one, renamed.
	opens("Second", "github.com:70", "/w/second")
	if got, _, _ := f.WorkspaceOfAccount(t.Context(), "github.com", "70"); got.ID != gammaWS || got.Name != "Second" || got.MadeBy.ID != "1" {
		t.Errorf("gamma is in %+v", got)
	}
	// Ones never offered are refused and nothing is made, whatever is posted.
	for _, code := range []string{"github.com:50", "github.com:70", "github.com:80", "github.com:90", "github.com:12345", "x"} {
		w := makeNew(o, url.Values{"name": {"Sneaky"}, "code": {code}})
		if w.Code != http.StatusConflict {
			t.Errorf("code %s: %d", code, w.Code)
		}
		wantIn(t, "refused "+code, w.Body.String(), "can&#39;t be used for a new workspace", `value="Sneaky"`)
	}
	if code, _ := o.get("/w/sneaky"); code != http.StatusNotFound {
		t.Errorf("/w/sneaky: %d, want 404", code)
	}
	// Skipped: its Linked tab, where code is linked.
	opens("Later", "skip", "/w/later/settings")
	wantIn(t, "none left", mustGet(t, o, newOrgPath), "No GitHub account of yours is free")

	// Empty, or taken (in another case too): the form again, with what to do.
	for name, c := range map[string]struct {
		code int
		want string
	}{"": {http.StatusBadRequest, "needs a name"}, "  ": {http.StatusBadRequest, "needs a name"},
		"fresh co": {http.StatusConflict, "Pick another name"}, "FABRIKAM": {http.StatusConflict, "Pick another name"}} {
		code, page := o.post(newOrgPath, form("name", name))
		if code != c.code {
			t.Errorf("name %q: %d, want %d", name, code, c.code)
		}
		wantIn(t, "refused "+name, page, c.want, `name="name"`)
	}
}

// Over the daily cap, the answer says what to do next and nothing is made.
func TestNewOrganizationOverTheCap(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	f.makeErr = &orglimits.FullError{Kind: orglimits.NewOrgsPerDay}
	code, page := o.post(newOrgPath, form("name", "Late"))
	if code != http.StatusTooManyRequests {
		t.Errorf("over the cap: %d", code)
	}
	wantIn(t, "cap", page, orglimits.NewOrgsFullText, `value="Late"`)
	if code, _ := o.get("/w/late"); code != http.StatusNotFound {
		t.Errorf("/w/late: %d, want 404", code)
	}
}

// Without sign-in on, the page says to sign in; access keys never make
// one; without sign-in off, whoever may edit settings does.
func TestNewOrganizationWhoMay(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "", nil, nil)
	send := func(method string, v url.Values, prep func(*http.Request)) *httptest.ResponseRecorder {
		var body io.Reader
		if v != nil {
			body = strings.NewReader(v.Encode())
		}
		r := httptest.NewRequest(method, newOrgPath, body)
		r.Host = "localhost"
		if v != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		prep(r)
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		return w
	}
	if w := send(http.MethodGet, nil, func(*http.Request) {}); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Errorf("signed out: %d to %q, want the sign-in page", w.Code, w.Header().Get("Location"))
	}
	if w := send(http.MethodPost, form("name", "Keyed"), func(r *http.Request) { r.Header.Set("Authorization", "Bearer mpa_x") }); w.Code < http.StatusBadRequest {
		t.Errorf("an access key made one: %d", w.Code)
	}
	o.app.Auth = nil
	w := send(http.MethodPost, form("name", "Open"), func(*http.Request) {})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/open/settings" {
		t.Errorf("without sign-in: %d to %q", w.Code, w.Header().Get("Location"))
	}
}

// JoinWorkspace is store.DB.JoinWorkspace on the fake: the account leaves
// the workspace nobody set up for to, and that one goes.
func (f *orgPageStore) JoinWorkspace(ctx context.Context, a workspaces.Account, to string, _ workspaces.Person) (workspaces.Workspace, error) {
	from := f.linkedTo(a.Host, a.OwnerID)
	if from == "" {
		return workspaces.Workspace{}, workspaces.ErrNotLinked
	}
	if free, _ := f.WorkspaceNotSetUp(ctx, from); !free || from == to {
		return workspaces.Workspace{}, workspaces.ErrLinkedElsewhere
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.orgs[to]
	if !ok {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	f.links[accountKey(a)] = to
	delete(f.orgs, from)
	return o, nil
}

// joinLevels is the workspaces' page levels with fabrikam's repositories
// read too (the fake reads acme's only): theirs has no settings of its own.
type joinLevels struct{ *orgPageLevels }

func (j joinLevels) ReadChain(ctx context.Context, r store.Repository) (store.StoredChain, error) {
	if r.OwnerID != "50" {
		empty := func(ref levels.Ref) *store.StoredLevel {
			return &store.StoredLevel{Level: levels.Level{Ref: ref, Settings: map[levels.Setting]levels.Entry{}}, Versions: map[levels.Setting]int64{}}
		}
		return store.StoredChain{Org: empty(levels.Ref{Kind: levels.Org, ID: store.OrgKey(r.Host, r.OwnerID), Name: r.OwnerLogin}),
			Repo: empty(levels.Ref{Kind: levels.Repo, ID: r.RepoID, Name: r.Name})}, nil
	}
	return j.orgPageLevels.ReadChain(ctx, r)
}

// ReadOrgChain is the workspace of fabrikam's own page: nothing set.
func (j joinLevels) ReadOrgChain(ctx context.Context, host, ownerID, login string) (store.StoredChain, error) {
	if ownerID == "70" {
		return store.StoredChain{Org: &store.StoredLevel{Level: levels.Level{Ref: levels.Ref{Kind: levels.Org, ID: "github.com:70", Name: "fabrikam"}, Settings: map[levels.Setting]levels.Entry{}}, Versions: map[levels.Setting]int64{}}}, nil
	}
	return j.orgPageLevels.ReadOrgChain(ctx, host, ownerID, login)
}

// fabrikamAutoID is the workspace Mergepace made by itself for fabrikam.
const fabrikamAutoID = "0192f0a0-0000-7000-8000-0000000000d1"

// joinSite is octo with workspace FABRIKAM (acme, which octo owns), set up,
// who just installed Mergepace on fabrikam (which octo owns too), in the
// workspace Mergepace made for it.
func joinSite(t *testing.T) (*levelPageSite, *orgPageStore) {
	t.Helper()
	o, f := newOrgPageSite(t, "", []string{"fabrikam/ios"}, map[string]string{"fabrikam": "70"})
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore {
		return joinLevels{&orgPageLevels{pageLevels: o.fl, orgPageStore: f}}
	})
	o.gh("/orgs/fabrikam/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"fabrikam","id":70}}`)
	f.setUp = map[string]bool{fabrikamID: true}
	f.add(workspaces.Workspace{ID: fabrikamAutoID, Name: "fabrikam (2)", Slug: "fabrikam-2"}, workspaces.Account{Host: "github.com", OwnerID: "70", Login: "fabrikam"})
	return o, f
}

// joinAsked is the question after fabrikam/ios was installed, and its title.
func joinAsked(o *levelPageSite) (*joinAsk, string) {
	r := o.signedIn(httptest.NewRequest(http.MethodGet, "/installed", nil))
	return joinQuestion(r.Context(), o.app, r, "fabrikam/ios")
}

// joinPost answers the question.
func joinPost(o *levelPageSite, v url.Values) *httptest.ResponseRecorder {
	return postAs(o, joinPath, v)
}

// After installing on an account, someone who is Admin of a workspace
// people set up is asked once which workspace it joins, with that one
// picked (#756); nobody else is asked.
func TestInstalledAsksWhichWorkspace(t *testing.T) {
	t.Parallel()
	o, f := joinSite(t)
	q, title := joinAsked(o)
	if q == nil {
		t.Fatal("not asked")
	}
	if title != "Add GitHub organization fabrikam to workspace FABRIKAM, or make a new workspace?" {
		t.Errorf("title %q", title)
	}
	if len(q.Choices.Items) != 2 || q.Choices.Items[0].Value != fabrikamID || !q.Choices.Items[0].On ||
		q.Choices.Items[1].Value != joinNew || q.Choices.Items[1].On {
		t.Errorf("choices %+v", q.Choices.Items)
	}

	// Not asked: FABRIKAM is one nobody set up either.
	f.mu.Lock()
	f.setUp = nil
	f.mu.Unlock()
	if q, _ := joinAsked(o); q != nil {
		t.Error("asked with no workspace people set up")
	}
	f.mu.Lock()
	f.setUp = map[string]bool{fabrikamID: true}
	f.mu.Unlock()
	// Not asked: octo is no Admin of FABRIKAM (a member of acme, no
	// admin of acme/app).
	member, _ := joinSite(t)
	member.role(acmeMember, http.StatusOK)
	member.perm("write")
	if q, _ := joinAsked(member); q != nil {
		t.Error("asked someone who is no Admin of the workspace")
	}
	// Not asked: fabrikam's own workspace was set up (someone else made
	// it theirs).
	f.mu.Lock()
	f.setUp[fabrikamAutoID] = true
	f.mu.Unlock()
	if q, _ := joinAsked(o); q != nil {
		t.Error("asked with the account's workspace set up")
	}
}

// Adding it moves the account into the workspace picked, at once when
// nothing gets looser, and the first run goes on; making a new workspace
// keeps the one just made, now theirs, so it isn't asked again.
func TestInstalledJoinsOrKeeps(t *testing.T) {
	t.Parallel()
	o, f := joinSite(t)
	w := joinPost(o, url.Values{"repo": {"fabrikam/ios"}, "to": {fabrikamID}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/start?repo=fabrikam%2Fios&step=") {
		t.Fatalf("join: %d to %q\n%s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	if got := f.linkedTo("github.com", "70"); got != fabrikamID {
		t.Errorf("fabrikam is in %q, want FABRIKAM", got)
	}
	if _, err := f.WorkspaceByID(t.Context(), fabrikamAutoID); err == nil {
		t.Error("the workspace it left is still there")
	}
	if q, _ := joinAsked(o); q != nil {
		t.Error("asked again once it joined")
	}

	o, f = joinSite(t)
	w = joinPost(o, url.Values{"repo": {"fabrikam/ios"}, "to": {joinNew}})
	if w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), "/start?repo=fabrikam%2Fios&step=") {
		t.Fatalf("new: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if got, _ := f.WorkspaceByID(t.Context(), fabrikamAutoID); got.MadeBy.ID != "1" || got.Name != "fabrikam (2)" || f.linkedTo("github.com", "70") != fabrikamAutoID {
		t.Errorf("kept: %+v", got)
	}
	if q, _ := joinAsked(o); q != nil {
		t.Error("asked again once kept")
	}
}

// Nothing gets looser without the "Looser:" list and a yes for exactly
// those lines; and only an owner of the account, who is Admin of the
// workspace, both read again, can add it (fail closed).
func TestInstalledJoinLooserAsksFirst(t *testing.T) {
	t.Parallel()
	o, f := joinSite(t)
	o.fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 1000})
	v := url.Values{"repo": {"fabrikam/ios"}, "to": {fabrikamID}}
	w := joinPost(o, v)
	page := html.UnescapeString(w.Body.String())
	if w.Code != http.StatusOK {
		t.Fatalf("looser: %d\n%s", w.Code, page)
	}
	wantIn(t, "the question", page, "Add GitHub organization fabrikam to FABRIKAM?", "Adding GitHub organization fabrikam to workspace FABRIKAM changes 1 repository:",
		"fabrikam/ios changes:", "Looser: ", "Add it", "Make a new workspace instead", "Nothing changes until you add it.")
	if f.linkedTo("github.com", "70") != fabrikamAutoID {
		t.Fatal("moved before the yes")
	}
	seen := regexp.MustCompile(`name="seen" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if seen == nil {
		t.Fatalf("no mark of the lines shown: %s", page)
	}
	// A yes for other lines (the rules changed meanwhile) asks again.
	stale := url.Values{"repo": v["repo"], "to": v["to"], "confirm": {"yes"}, "seen": {"0000000000000000"}}
	if w := joinPost(o, stale); w.Code != http.StatusOK || f.linkedTo("github.com", "70") != fabrikamAutoID {
		t.Fatalf("a stale yes: %d, moved: %v", w.Code, f.linkedTo("github.com", "70") != fabrikamAutoID)
	}

	// No longer an owner of fabrikam: refused, nothing moves.
	o.gh("/orgs/fabrikam/memberships/octo", `{"state":"active","role":"member","user":{"login":"octo","id":1},"organization":{"login":"fabrikam","id":70}}`)
	yes := url.Values{"repo": v["repo"], "to": v["to"], "confirm": {"yes"}, "seen": {seen[1]}}
	if w := joinPost(o, yes); w.Code != http.StatusForbidden || !strings.Contains(html.UnescapeString(w.Body.String()), joinNotOwnerText) {
		t.Errorf("not an owner: %d", w.Code)
	}
	o.gh("/orgs/fabrikam/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"fabrikam","id":70}}`)
	// No longer Admin of FABRIKAM: refused, nothing moves.
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	if w := joinPost(o, yes); w.Code != http.StatusConflict || !strings.Contains(html.UnescapeString(w.Body.String()), joinGoneText) {
		t.Errorf("not an admin: %d", w.Code)
	}
	o.role(acmeAdmin, http.StatusOK)
	o.perm("admin")
	if f.linkedTo("github.com", "70") != fabrikamAutoID {
		t.Fatal("moved on a refusal")
	}
	// The yes for the lines shown: added.
	if w := joinPost(o, yes); w.Code != http.StatusSeeOther || f.linkedTo("github.com", "70") != fabrikamID {
		t.Errorf("the yes: %d, in %q", w.Code, f.linkedTo("github.com", "70"))
	}
}

// WorkspacesMadeWithNoAccount is store.DB's on the fake: those madeBy made
// that hold no code account, by name.
func (f *orgPageStore) WorkspacesMadeWithNoAccount(_ context.Context, madeBy string, limit int) ([]workspaces.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := map[string]bool{}
	for _, id := range f.links {
		held[id] = true
	}
	var out []workspaces.Workspace
	for _, o := range f.orgs {
		if o.MadeBy.ID == madeBy && !held[o.ID] {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(x, y workspaces.Workspace) int { return strings.Compare(x.Name, y.Name) })
	return out[:min(len(out), limit)], nil
}

// The page Mergepace opens after installing asks the question first, for
// someone who made a workspace with no code yet (the design's "One person,
// a big organization"), in place of the first step; the steps' checks,
// which would take it away, are off.
func TestInstalledPageAsks(t *testing.T) {
	t.Parallel()
	f := newOrgPageStore()
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "Fabrikam", Slug: "fabrikam", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	f.add(workspaces.Workspace{ID: fabrikamAutoID, Name: "acme", Slug: "acme"}, workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"})
	site, _, h, _, _ := firstAppWith(t, func(s *Server) {
		pl := &pageLevels{apiLevels: newAPILevels(), ownerID: "50"}
		s.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return &orgPageLevels{pageLevels: pl, orgPageStore: f} })
		s.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
			return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: repo}, nil
		}
	})
	browser, _ := signIn(t, site, "good")
	pageOK(t, browser, site.URL+"/")
	h.installed.Store(true)
	body := html.UnescapeString(pageOK(t, browser, site.URL+"/installed?setup_action=install&installation_id=7"))
	wantIn(t, "the question", body, "Mergepace is installed on acme/app.", "to workspace Fabrikam, or make a new workspace?",
		`action="/installed/workspace"`, `name="repo" value="acme/app"`, `value="`+fabrikamID+`" checked`, "Add it to Fabrikam", `value="new"`, "Make a new workspace", "Continue")
	if strings.Contains(body, "hx-trigger=\"every") {
		t.Error("the screen checks again, which would take the question away")
	}
}
