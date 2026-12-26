package web

import (
	"context"
	"fmt"
	"html"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// orgPageStore is workspaces for the organization's
// page (#5094), kept in memory as store.DB keeps them.
type orgPageStore struct {
	mu      sync.Mutex
	orgs    map[string]workspaces.Workspace
	links   map[workspaces.Account]string // code account (host, ID) → organization ID
	logins  map[workspaces.Account]string
	old     map[string]string // old slug → organization ID
	counts  map[string]int
	deleted []string
	// unlinked is the audit list WorkspaceUnlinked answers, by organization ID.
	unlinked map[string][]workspaces.Unlinked
	// makeErr is what MakeWorkspace answers when set (the daily cap).
	makeErr error
	// repoNames are HostOrgRepoNames' answers, by owner ID.
	repoNames map[string][]string
	// setUp are the workspaces somebody has set up, by ID.
	setUp map[string]bool
}

func (f *orgPageStore) WorkspaceUnlinked(_ context.Context, id string, since time.Time) ([]workspaces.Unlinked, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []workspaces.Unlinked
	for _, u := range f.unlinked[id] {
		if !u.At.Before(since) {
			out = append(out, u)
		}
	}
	return out, nil
}

func newOrgPageStore() *orgPageStore {
	return &orgPageStore{orgs: map[string]workspaces.Workspace{}, links: map[workspaces.Account]string{}, logins: map[workspaces.Account]string{}, old: map[string]string{}, counts: map[string]int{}}
}

// add makes the organization with these code accounts linked.
func (f *orgPageStore) add(o workspaces.Workspace, accounts ...workspaces.Account) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.orgs[o.ID] = o
	for _, a := range accounts {
		f.links[accountKey(a)] = o.ID
		f.logins[accountKey(a)] = a.Login
	}
}

func (f *orgPageStore) linkedTo(host, ownerID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.links[workspaces.Account{Host: host, OwnerID: ownerID}]
}

func (f *orgPageStore) MakeWorkspace(_ context.Context, name, slug string, by workspaces.Person) (workspaces.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.makeErr != nil {
		return workspaces.Workspace{}, f.makeErr
	}
	for _, x := range f.orgs {
		if strings.EqualFold(x.Name, name) {
			return workspaces.Workspace{}, workspaces.ErrNameTaken
		}
		if x.Slug == slug {
			return workspaces.Workspace{}, workspaces.ErrSlugTaken
		}
	}
	o := workspaces.Workspace{ID: fmt.Sprintf("0192f0a0-0000-7000-8000-%012d", 900+len(f.orgs)), Name: name, Slug: slug, MadeBy: by}
	f.orgs[o.ID] = o
	return o, nil
}

// WorkspaceNotSetUp: nobody made it, and setUp doesn't hold it.
func (f *orgPageStore) WorkspaceNotSetUp(_ context.Context, id string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.orgs[id].MadeBy == (workspaces.Person{}) && !f.setUp[id], nil
}

func (f *orgPageStore) TakeNewWorkspace(ctx context.Context, a workspaces.Account, name, slug string, by workspaces.Person, now time.Time) (workspaces.Workspace, error) {
	id := f.linkedTo(a.Host, a.OwnerID)
	if free, _ := f.WorkspaceNotSetUp(ctx, id); !free {
		return workspaces.Workspace{}, workspaces.ErrLinkedElsewhere
	}
	o, err := f.RenameWorkspace(ctx, id, name, slug, by, now)
	if err != nil {
		return o, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	o.MadeBy = by
	f.orgs[id] = o
	return o, nil
}

func (f *orgPageStore) RenameWorkspace(_ context.Context, id, name, slug string, _ workspaces.Person, _ time.Time) (workspaces.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.orgs[id]
	if !ok {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	for _, x := range f.orgs {
		if x.ID != id && strings.EqualFold(x.Name, name) {
			return workspaces.Workspace{}, workspaces.ErrNameTaken
		}
		if x.ID != id && x.Slug == slug {
			return workspaces.Workspace{}, workspaces.ErrSlugTaken
		}
	}
	if slug != o.Slug {
		f.old[o.Slug] = id
	}
	o.Name, o.Slug = name, slug
	f.orgs[id] = o
	return o, nil
}

func (f *orgPageStore) LinkWorkspaceSource(_ context.Context, id string, a workspaces.Account, _ workspaces.Person) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if held, ok := f.links[accountKey(a)]; ok {
		if held == id {
			return nil
		}
		return workspaces.ErrLinkedElsewhere
	}
	f.links[accountKey(a)] = id
	f.logins[accountKey(a)] = a.Login
	return nil
}

func (f *orgPageStore) UnlinkWorkspaceSource(_ context.Context, id string, a workspaces.Account, _ workspaces.Person) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.links[accountKey(a)] != id {
		return workspaces.ErrNotLinked
	}
	delete(f.links, accountKey(a))
	return nil
}

// MoveWorkspaceSource is store.DB.MoveWorkspaceSource on the fake.
func (f *orgPageStore) MoveWorkspaceSource(_ context.Context, from, to string, a workspaces.Account, _ workspaces.Person) (workspaces.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.links[accountKey(a)] != from {
		return workspaces.Workspace{}, workspaces.ErrNotLinked
	}
	o, ok := f.orgs[to]
	if !ok {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	f.links[accountKey(a)] = to
	return o, nil
}

// HostOrgRepoNames is the account's repositories Mergepace knows (repoNames).
func (f *orgPageStore) HostOrgRepoNames(_ context.Context, _, ownerID string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.repoNames[ownerID]), nil
}

func (f *orgPageStore) DeleteWorkspace(context.Context, string, workspaces.Person) error {
	return errNotInFake
}

func (f *orgPageStore) WorkspaceByID(_ context.Context, id string) (workspaces.Workspace, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.orgs[id]
	if !ok {
		return workspaces.Workspace{}, workspaces.ErrNotFound
	}
	return o, nil
}

func (f *orgPageStore) WorkspaceBySlug(_ context.Context, slug string, _ time.Time) (workspaces.Workspace, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, o := range f.orgs {
		if o.Slug == slug {
			return o, false, nil
		}
	}
	if o, ok := f.orgs[f.old[slug]]; ok {
		return o, true, nil
	}
	return workspaces.Workspace{}, false, workspaces.ErrNotFound
}

func (f *orgPageStore) WorkspaceOfAccount(_ context.Context, host, ownerID string) (workspaces.Workspace, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	o, ok := f.orgs[f.links[workspaces.Account{Host: host, OwnerID: ownerID}]]
	return o, ok, nil
}

func (f *orgPageStore) WorkspaceAccounts(_ context.Context, id string) ([]workspaces.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []workspaces.Account
	for a, held := range f.links {
		if held == id {
			out = append(out, workspaces.Account{Host: a.Host, OwnerID: a.OwnerID, Login: f.logins[a]})
		}
	}
	slices.SortFunc(out, func(x, y workspaces.Account) int { return strings.Compare(x.Host+x.OwnerID, y.Host+y.OwnerID) })
	return out, nil
}

func (f *orgPageStore) WorkspaceProjectRepoCounts(_ context.Context, _ string) (map[string]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.counts), nil
}

func (f *orgPageStore) DeleteWorkspaceWithData(_ context.Context, id string, _ workspaces.Person, _ time.Time) ([]store.WorkspaceAccountDelete, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var asked []store.WorkspaceAccountDelete
	for a, held := range f.links {
		if held == id {
			asked = append(asked, store.WorkspaceAccountDelete{Account: a, Org: f.logins[a]})
			delete(f.links, a)
		}
	}
	delete(f.orgs, id)
	f.deleted = append(f.deleted, id)
	return asked, nil
}

// orgPageLevels is pageLevels with workspaces.
type orgPageLevels struct {
	*pageLevels
	*orgPageStore
}

// fabrikamID is organization FABRIKAM's ID in the page's tests.
const fabrikamID = "0192f0a0-0000-7000-8000-0000000000a1"

// newOrgPageSite is the organization's page with acme (github.com, 50,
// which octo owns) linked to organization FABRIKAM at /w/fabrikam, made by maker
// (an account ID; "" for none), and the person's repositories repos
// (acme/app and those given; each other owner's code account is
// github.com with the ID from ids).
func newOrgPageSite(t *testing.T, maker string, repos []string, ids map[string]string) (*levelPageSite, *orgPageStore) {
	t.Helper()
	o := newLevelPageSite(t)
	f := newOrgPageStore()
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "FABRIKAM", Slug: "fabrikam", MadeBy: workspaces.Person{ID: maker}}, workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"})
	ol := &orgPageLevels{pageLevels: o.fl, orgPageStore: f}
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return ol })
	all := append([]string{"acme/app"}, repos...)
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return all, nil }
	o.app.levelsRepoOf = func(_ context.Context, repo string, _ repoIDRead) (store.Repository, error) {
		owner, _, _ := strings.Cut(repo, "/")
		if strings.EqualFold(owner, "acme") {
			return store.Repository{Host: "github.com", OwnerID: "50", RepoID: "9", OwnerLogin: "acme", Name: repo}, nil
		}
		if id, ok := ids[owner]; ok && slices.Contains(all, repo) {
			return store.Repository{Host: "github.com", OwnerID: id, RepoID: "r-" + repo, OwnerLogin: owner, Name: repo}, nil
		}
		return store.Repository{}, store.ErrProjectNotFound
	}
	return o, f
}

// /w/{slug} shows the workspace: its name, the tabs
// in the design's order (its settings are no tab: Settings › Workspace,
// #235), and its links at its slug; its
// code account's login still opens it; an old slug redirects, with the
// tab, for a page, and a slug nobody has is not found.
func TestOrgPageBySlug(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	code, page := o.get("/w/fabrikam/rules")
	if code != http.StatusOK {
		t.Fatalf("/w/fabrikam/rules: %d %s", code, page)
	}
	wantIn(t, "by slug", page, "Workspace: FABRIKAM", `href="/w/fabrikam/projects"`, `href="/w/fabrikam/people"`, `href="/w/fabrikam/team"`, `action="/w/fabrikam/rules"`)
	tabs := regexp.MustCompile(`<a href="/w/fabrikam/([a-z-]+)"[^>]*>(Projects|Linked|People|Rules|Team)</a>`).FindAllStringSubmatch(page, -1)
	var order []string
	for _, m := range tabs {
		order = append(order, m[2])
	}
	if strings.Join(order, " · ") != "Projects · People · Rules · Team" {
		t.Errorf("tabs: %v", order)
	}
	if code, page := o.get("/w/acme/rules"); code != http.StatusOK || !strings.Contains(page, "Workspace: FABRIKAM") || !strings.Contains(page, `href="/w/fabrikam/people"`) {
		t.Errorf("/w/acme/rules: %d, want the organization's page with its slug's links", code)
	}
	if _, err := f.RenameWorkspace(context.Background(), fabrikamID, "Fabrikam Inc", "fabrikam-inc", workspaces.Person{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r := o.signedIn(httptest.NewRequest(http.MethodGet, "/w/fabrikam/team?x=1", nil))
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/w/fabrikam-inc/team?x=1" {
		t.Errorf("the old slug: %d to %q, want a redirect to /w/fabrikam-inc/team?x=1", w.Code, w.Header().Get("Location"))
	}
	if code, page := o.get("/w/fabrikam-inc/team"); code != http.StatusOK || !strings.Contains(page, "Workspace: Fabrikam Inc") {
		t.Errorf("the new slug: %d", code)
	}
	if code, _ := o.get("/w/nobody"); code != http.StatusNotFound {
		t.Errorf("/w/nobody: %d, want 404", code)
	}
	// Someone who can see none of its repositories isn't told where the
	// old address went.
	o.app.mu.Lock()
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"other/x"}, nil }
	o.app.mu.Unlock()
	if code, _ := o.get("/w/fabrikam/team"); code != http.StatusNotFound {
		t.Errorf("the old slug, for someone who can't see it: %d, want 404", code)
	}
}

// With two code accounts linked, the page lists the repositories of both
// (Try it offers each), and the person's role through either.
func TestOrgPageSeveralAccounts(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web"}, map[string]string{"beta": "60"})
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "FABRIKAM", Slug: "fabrikam"}, workspaces.Account{Host: "github.com", OwnerID: "60", Login: "beta"})
	code, page := o.get("/w/fabrikam/rules")
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, page)
	}
	wantIn(t, "two code accounts", page, "acme/app", "beta/web")
	code, page = o.get("/w/fabrikam/settings")
	if code != http.StatusOK {
		t.Fatalf("linked: %d %s", code, page)
	}
	wantIn(t, "linked", page, "Workspace settings: FABRIKAM", "FABRIKAM holds the repositories of 2 connected accounts.", "Connected", "GitHub organization acme", "GitHub organization beta", `aria-label="Disconnect GitHub organization beta from FABRIKAM"`, "1 repository.")
}

// Settings › Workspace lists the accounts disconnected in the last 30 days: one
// the app was removed from, one a person unlinked; an older one and an
// empty list show nothing.
func TestOrgPageUnlinkedList(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	_, page := o.get("/w/fabrikam/settings")
	if strings.Contains(page, "Disconnected in the last 30 days") {
		t.Errorf("an empty list shows a section")
	}
	now := o.app.Now() // the server's clock, not the wall clock: they drift apart
	f.mu.Lock()
	f.unlinked = map[string][]workspaces.Unlinked{fabrikamID: {
		{At: now.Add(-24 * time.Hour), Text: "GitHub organization gone was unlinked on 30 Nov 2026: the app was removed.", ByCodeHost: true},
		{At: now.Add(-48 * time.Hour), Text: "Disconnected beta from workspace FABRIKAM."},
		{At: now.Add(-31 * 24 * time.Hour), Text: "GitHub organization ancient was unlinked on 1 Oct 2026: the app was removed.", ByCodeHost: true},
	}}
	f.mu.Unlock()
	_, page = o.get("/w/fabrikam/settings")
	wantIn(t, "unlinked", page, "Disconnected in the last 30 days", "GitHub organization gone was unlinked on 30 Nov 2026: the app was removed.", "Disconnected beta from workspace FABRIKAM.", "an owner of that account and an admin here connect it under Connect another account")
	if strings.Contains(page, "ancient") {
		t.Errorf("a code account unlinked over 30 days ago is listed")
	}
}

// readsEvery has o's levels read for every account's repositories, not only
// acme's.
func readsEvery(o *levelPageSite, f *orgPageStore) {
	o.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore {
		return joinLevels{&orgPageLevels{pageLevels: o.fl, orgPageStore: f}}
	})
}

// seenIn is the mark a question's yes carries: which lines were shown.
func seenIn(t *testing.T, page string) string {
	t.Helper()
	m := regexp.MustCompile(`name="seen" value="([0-9a-f]+)"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no mark of the lines shown in\n%s", page)
	}
	return m[1]
}

// Connect to FABRIKAM: offered for a code account of the person's repositories
// they own, and linking needs both roles, read fresh; one they don't own
// says whom to ask; one linked to another organization says so (naming
// it to its owners); a code account not among the person's is refused.
func TestOrgPageLink(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web", "gamma/api", "delta/x"}, map[string]string{"beta": "60", "gamma": "70", "delta": "80"})
	readsEvery(o, f)
	o.gh("/orgs/beta/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"beta","id":60}}`)
	o.gh("/orgs/delta/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"delta","id":80}}`)
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b2", Name: "Other", Slug: "other"}, workspaces.Account{Host: "github.com", OwnerID: "80", Login: "delta"})
	_, page := o.get("/w/fabrikam/settings")
	wantIn(t, "candidates", page, "Connect another account", "Connect to FABRIKAM", "Connecting puts an account's repositories in FABRIKAM", "You see what changes first.", "Not in a workspace yet.", "Ask an owner of GitHub organization gamma to connect it.", "This account is in workspace Other. An admin of both can move it here from that workspace's settings.")

	// One they don't own: refused, nothing linked.
	code, page := o.post("/w/fabrikam/settings", form("act", "link", "host", "github.com", "owner_id", "70"))
	if code != http.StatusForbidden || f.linkedTo("github.com", "70") != "" {
		t.Fatalf("linking gamma: %d, linked to %q", code, f.linkedTo("github.com", "70"))
	}
	wantIn(t, "refused", page, "Only an owner of GitHub organization gamma can connect it.")
	// Not among the person's code accounts: refused.
	if code, _ := o.post("/w/fabrikam/settings", form("act", "link", "host", "github.com", "owner_id", "999")); code != http.StatusBadRequest || f.linkedTo("github.com", "999") != "" {
		t.Fatalf("linking someone else's: %d", code)
	}
	// Linked elsewhere: refused, naming it to its owner.
	code, page = o.post("/w/fabrikam/settings", form("act", "link", "host", "github.com", "owner_id", "80"))
	if code != http.StatusConflict || f.linkedTo("github.com", "80") == fabrikamID {
		t.Fatalf("linking delta: %d", code)
	}
	wantIn(t, "elsewhere", page, "is in workspace Other")
	// Owner of beta and of acme (so Owner of FABRIKAM): linked.
	// It asks first, with what changes and who will see it: nothing is
	// connected by one press, nor by a yes to other lines.
	o.fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 1000})
	beta := form("act", "link", "host", "github.com", "owner_id", "60")
	code, page = o.post("/w/fabrikam/settings", beta)
	wantIn(t, "the question", page, "Connect GitHub organization beta to FABRIKAM?", "Connecting GitHub organization beta to workspace FABRIKAM changes 1 repository:",
		"beta/web changes:", "Looser: ", "Sees them from now on: ", "Nothing changes until you connect it.", "Not now")
	seen := seenIn(t, page)
	if code != http.StatusOK {
		t.Fatalf("no question: %d", code)
	}
	for _, more := range [][]string{{"confirm", "yes"}, {"confirm", "yes", "seen", "0000000000000000"}, {"seen", seen}} {
		if code, _ := o.post("/w/fabrikam/settings", form(append([]string{"act", "link", "host", "github.com", "owner_id", "60"}, more...)...)); code != http.StatusOK || f.linkedTo("github.com", "60") != "" {
			t.Fatalf("%v: %d, linked to %q", more, code, f.linkedTo("github.com", "60"))
		}
	}
	code, page = o.post("/w/fabrikam/settings", form("act", "link", "host", "github.com", "owner_id", "60", "confirm", "yes", "seen", seen))
	if code != http.StatusOK || f.linkedTo("github.com", "60") != fabrikamID {
		t.Fatalf("linking beta: %d %s", code, page)
	}
	wantIn(t, "linked", page, "Connected GitHub organization beta to FABRIKAM.")
	// Not an admin of FABRIKAM: no longer owner of acme, the only way in.
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	f.mu.Lock()
	delete(f.links, workspaces.Account{Host: "github.com", OwnerID: "60"})
	f.mu.Unlock()
	code, page = o.post("/w/fabrikam/settings", form("act", "link", "host", "github.com", "owner_id", "60"))
	if code != http.StatusForbidden || f.linkedTo("github.com", "60") != "" {
		t.Fatalf("linking as a member of FABRIKAM: %d", code)
	}
	wantIn(t, "needs admin", page, workspaces.ErrLinkNeedsAdmin.Error())
}

// Disconnect asks first, with what it does ("Looser:"), then disconnects; the
// last code account's unlink leaves the page; someone who is neither an
// admin of the organization nor an owner of the code account can't.
func TestOrgPageUnlink(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web"}, map[string]string{"beta": "60"})
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "FABRIKAM", Slug: "fabrikam"}, workspaces.Account{Host: "github.com", OwnerID: "60", Login: "beta"})
	code, page := o.post("/w/fabrikam/settings", form("act", "unlink", "host", "github.com", "owner_id", "60"))
	if code != http.StatusOK || f.linkedTo("github.com", "60") != fabrikamID {
		t.Fatalf("unlink, not confirmed: %d, linked to %q", code, f.linkedTo("github.com", "60"))
	}
	wantIn(t, "asked", page, "Disconnect GitHub organization beta from FABRIKAM?", "Looser: its repositories stop taking the rules and limits of FABRIKAM and its projects", `name="confirm" value="yes"`, "Keep it connected")
	code, page = o.post("/w/fabrikam/settings", form("act", "unlink", "host", "github.com", "owner_id", "60", "confirm", "yes"))
	if code != http.StatusOK || f.linkedTo("github.com", "60") != "" {
		t.Fatalf("unlink: %d, linked to %q", code, f.linkedTo("github.com", "60"))
	}
	wantIn(t, "unlinked", page, "Disconnected GitHub organization beta from FABRIKAM.")
	if code, _ := o.post("/w/fabrikam/settings", form("act", "unlink", "host", "github.com", "owner_id", "60", "confirm", "yes")); code != http.StatusConflict {
		t.Errorf("unlinking again: %d, want 409", code)
	}
	// Neither role: refused.
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	if code, _ := o.post("/w/fabrikam/settings", form("act", "unlink", "host", "github.com", "owner_id", "50", "confirm", "yes")); code != http.StatusForbidden || f.linkedTo("github.com", "50") != fabrikamID {
		t.Fatalf("unlink by a member: %d", code)
	}
	// Its owner unlinks the last one: back to the home page.
	o.role(acmeAdmin, http.StatusOK)
	code, _ = o.post("/w/fabrikam/settings", form("act", "unlink", "host", "github.com", "owner_id", "50", "confirm", "yes"))
	if code != http.StatusSeeOther || f.linkedTo("github.com", "50") != "" {
		t.Fatalf("unlinking the last: %d", code)
	}
}

// Rename: its Owner changes the name and address on Settings ›
// Workspace (#235), and the answer goes to the new address; a taken name
// or a bad address is refused with what was typed, on Settings ›
// Workspace; another tab has no form; someone who isn't its Owner reads
// them as text and can't.
func TestOrgPageRename(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b2", Name: "Other", Slug: "other"})
	_, page := o.get("/w/fabrikam/settings")
	wantIn(t, "owner", page, "Name and address", `action="/w/fabrikam/name"`, `value="FABRIKAM"`, `name="tab" value="linked"`)
	wantNotIn(t, "owner", mustGet(t, o, "/w/fabrikam/people"), `action="/w/fabrikam/name"`)

	code, page := o.post("/w/fabrikam/name", form("name", "other", "slug", "x", "tab", "people"))
	if code != http.StatusConflict || !strings.Contains(page, workspaces.ErrNameTaken.Error()) || !strings.Contains(page, `value="other"`) || !strings.Contains(page, "Workspace settings: FABRIKAM") {
		t.Fatalf("a taken name: %d", code)
	}
	if code, _ := o.post("/w/fabrikam/name", form("name", "FABRIKAM", "slug", "Not a slug!")); code != http.StatusBadRequest {
		t.Fatalf("a bad address: %d", code)
	}
	rename := func(path, name, tab string) *httptest.ResponseRecorder {
		r := o.signedIn(httptest.NewRequest(http.MethodPost, path, strings.NewReader(form("name", name, "slug", "", "tab", tab).Encode())))
		r.Host = "localhost"
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		return w
	}
	w := rename("/w/fabrikam/name", "Fabrikam Inc", "people")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/fabrikam-inc/people" {
		t.Fatalf("rename: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if got, _ := f.WorkspaceByID(context.Background(), fabrikamID); got.Name != "Fabrikam Inc" || got.Slug != "fabrikam-inc" {
		t.Fatalf("renamed to %+v", got)
	}
	// From Home, back to Home: the workspace's own address.
	if w := rename("/w/fabrikam-inc/name", "Fabrikam", "home"); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/fabrikam" {
		t.Errorf("rename from Home: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if w := rename("/w/fabrikam/name", "Fabrikam Inc", "home"); w.Header().Get("Location") != "/w/fabrikam-inc" {
		t.Errorf("rename back from Home: %d to %q", w.Code, w.Header().Get("Location"))
	}
	// The old address still leads there.
	if code, page := o.get("/w/fabrikam-inc"); code != http.StatusOK || !strings.Contains(page, "Workspace: Fabrikam Inc") {
		t.Errorf("new address: %d", code)
	}

	// Not its Owner: no Rename, and the form is refused.
	m, mf := newOrgPageSite(t, "", nil, nil)
	m.role(acmeMember, http.StatusOK)
	m.perm("write")
	_, page = m.get("/w/fabrikam/settings")
	wantNotIn(t, "member", page, `action="/w/fabrikam/name"`, "Delete workspace")
	wantIn(t, "member", page, "FABRIKAM · address /w/fabrikam. "+orgOwnerOnlyText)
	if code, _ := m.post("/w/fabrikam/name", form("name", "Mine", "slug", "mine")); code != http.StatusForbidden {
		t.Errorf("rename by a member: %d", code)
	}
	if got, _ := mf.WorkspaceByID(context.Background(), fabrikamID); got.Name != "FABRIKAM" {
		t.Errorf("renamed by a member to %q", got.Name)
	}
}

// Delete this workspace: at the bottom of Settings › Workspace for its
// Owner (no longer on Rules, #235); refused
// without its name typed exactly, or for someone who doesn't own every
// code account linked to it (each one's data is deleted); otherwise the
// organization is deleted and the answer is the home page.
func TestOrgPageDelete(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "1", []string{"beta/web"}, map[string]string{"beta": "60"})
	_, page := o.get("/w/fabrikam/settings")
	wantIn(t, "owner", page, "Delete this workspace", "Delete workspace", `action="/w/fabrikam/delete"`, "Type <strong>FABRIKAM</strong> to confirm")
	wantNotIn(t, "rules", mustGet(t, o, "/w/fabrikam/rules"), `action="/w/fabrikam/delete"`)

	if code, page := o.post("/w/fabrikam/delete", form("name", "fabrikam")); code != http.StatusBadRequest || !strings.Contains(page, orgDeleteTypeText) || !strings.Contains(page, `<details class="card" id="org-delete" open>`) || len(f.deleted) != 0 {
		t.Fatalf("the name not typed exactly: %d", code)
	}
	// A code account octo doesn't own linked too: refused.
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "FABRIKAM", Slug: "fabrikam", MadeBy: workspaces.Person{ID: "1"}}, workspaces.Account{Host: "github.com", OwnerID: "60", Login: "beta"})
	if code, page := o.post("/w/fabrikam/delete", form("name", "FABRIKAM")); code != http.StatusForbidden || !strings.Contains(page, orgDeleteOwnsAllText) || len(f.deleted) != 0 {
		t.Fatalf("not owning every code account: %d", code)
	}
	o.gh("/orgs/beta/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"beta","id":60}}`)
	// Not its Owner (a member of acme, not its maker): refused.
	o2, f2 := newOrgPageSite(t, "", nil, nil)
	o2.role(acmeMember, http.StatusOK)
	o2.perm("write")
	if code, _ := o2.post("/w/fabrikam/delete", form("name", "FABRIKAM")); code != http.StatusForbidden || len(f2.deleted) != 0 {
		t.Fatalf("delete by a member: %d", code)
	}
	code, _ := o.post("/w/fabrikam/delete", form("name", "FABRIKAM"))
	if code != http.StatusSeeOther || len(f.deleted) != 1 || f.deleted[0] != fabrikamID {
		t.Fatalf("delete: %d, deleted %v", code, f.deleted)
	}
	if code, _ := o.get("/w/fabrikam"); code != http.StatusNotFound {
		t.Errorf("after the deletion /w/fabrikam: %d, want 404", code)
	}
}

// One organization, one address: another spelling of the login goes to the
// login's own spelling (query kept), an organization the person can't see
// answers not found for every spelling, and a form is never redirected.
func TestOrgPageOneSpelling(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	send := func(method, target string) *httptest.ResponseRecorder {
		r := o.signedIn(httptest.NewRequest(method, target, nil))
		r.Host = "localhost"
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		return w
	}
	t.Run("redirects to the login's spelling", func(t *testing.T) {
		for _, tc := range []struct{ from, to string }{
			{"/w/ACME", "/w/acme"},
			{"/w/Acme/rules?change=mode", "/w/acme/rules?change=mode"},
			{"/w/aCME/projects", "/w/acme/projects"},
			{"/w/ACME/team", "/w/acme/team"},
			{"/w/ACME/settings", "/w/acme/settings"},
			{"/w/ACME/p/abc/rules?x=1", "/w/acme/p/abc/rules?x=1"},
		} {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := send(method, tc.from)
				if w.Code != http.StatusSeeOther || w.Header().Get("Location") != tc.to {
					t.Errorf("%s %s: %d to %q, want 303 to %q", method, tc.from, w.Code, w.Header().Get("Location"), tc.to)
				}
			}
		}
		if code, _ := o.get("/w/acme"); code != http.StatusOK {
			t.Errorf("the login's own spelling: %d, want 200", code)
		}
	})
	t.Run("not one of theirs", func(t *testing.T) {
		for _, target := range []string{"/w/other", "/w/OTHER", "/w/Other/rules", "/w/OTHER/projects?x=1"} {
			if w := send(http.MethodGet, target); w.Code != http.StatusNotFound || w.Header().Get("Location") != "" {
				t.Errorf("GET %s: %d to %q, want 404 and no redirect", target, w.Code, w.Header().Get("Location"))
			}
		}
	})
	t.Run("a form is not redirected", func(t *testing.T) {
		w := send(http.MethodPost, "/w/ACME/rules")
		if w.Header().Get("Location") != "" || w.Code == http.StatusSeeOther {
			t.Errorf("POST /w/ACME/rules: %d to %q, want no redirect", w.Code, w.Header().Get("Location"))
		}
	})
}

// freshID is organization Fresh's ID: made in Mergepace, no code account
// linked yet (#5507).
const freshID = "0192f0a0-0000-7000-8000-0000000000c3"

// An organization with no code account linked yet (#5507) opens at
// /w/{slug} for its maker on Settings › Workspace, with Connect another
// account filled for an account they own; its other tabs say to connect an
// account first with that one button; nothing else under it answers. Its maker renames it,
// links its first code account (the page then reads through it), and an
// organization with a code account opens on Home.
func TestOrgPageNoCodeAccount(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web"}, map[string]string{"beta": "60"})
	readsEvery(o, f)
	o.gh("/orgs/beta/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"beta","id":60}}`)
	f.add(workspaces.Workspace{ID: freshID, Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})

	code, page := o.get("/w/fresh")
	if code != http.StatusOK {
		t.Fatalf("/w/fresh: %d %s", code, page)
	}
	wantIn(t, "settings", page, "Workspace settings: Fresh", "Fresh has no connected account yet.", "No account is connected yet.",
		`<a href="/settings#workspace">Settings</a>`, "Connect to Fresh", "This account is in workspace FABRIKAM.", "Name and address", `action="/w/fresh/name"`, "Delete workspace", `action="/w/fresh/delete"`)
	if !regexp.MustCompile(`<button[^>]*class="[^"]*primary[^"]*"[^>]*aria-label="Connect GitHub organization beta to Fresh"|aria-label="Connect GitHub organization beta to Fresh"[^>]*class="[^"]*primary`).MatchString(page) {
		t.Errorf("Connect to Fresh isn't the filled button:\n%s", page)
	}
	for _, tab := range []string{"rules", "projects", "people", "team"} {
		code, page := o.get("/w/fresh/" + tab)
		if code != http.StatusOK {
			t.Fatalf("/w/fresh/%s: %d", tab, code)
		}
		wantIn(t, tab, page, "Connect an account first", noCodeOrgText, `href="/w/fresh/settings"`, "Connect an account")
		wantNotIn(t, tab, page, "Rules for every repository", "Try it", `action="/w/fresh/delete"`)
	}
	// Nothing that reads or changes settings answers without a code account.
	for _, p := range []string{"/w/fresh/p/0192f0a0-0000-7000-8000-0000000000d4"} {
		if code, _ := o.get(p); code != http.StatusNotFound {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
	for _, p := range []string{"/w/fresh/rules", "/w/fresh/people", "/w/fresh/projects"} {
		if code, _ := o.post(p, form("setting", "mode", "value", "x")); code != http.StatusNotFound {
			t.Errorf("POST %s: %d, want 404", p, code)
		}
	}

	// Linking a code account they don't own is refused; one they own is
	// its first, and the page then reads through it.
	if code, _ := o.post("/w/fresh/settings", form("act", "link", "host", "github.com", "owner_id", "999")); code != http.StatusBadRequest {
		t.Errorf("linking someone else's: %d", code)
	}
	code, page = o.post("/w/fresh/settings", form("act", "link", "host", "github.com", "owner_id", "60"))
	wantIn(t, "the question", page, "Connect GitHub organization beta to Fresh?", "Sees them from now on: you, and anyone you invite to Fresh.")
	if code != http.StatusOK || f.linkedTo("github.com", "60") != "" {
		t.Fatalf("asked: %d, linked to %q", code, f.linkedTo("github.com", "60"))
	}
	r := o.signedIn(httptest.NewRequest(http.MethodPost, "/w/fresh/settings", strings.NewReader(form("act", "link", "host", "github.com", "owner_id", "60", "confirm", "yes", "seen", seenIn(t, page)).Encode())))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	wantLinkedTo(t, w, f, "/w/fresh/settings", "60", freshID)
	o.fl.ownerID = "60" // the fake reads beta's level now
	code, page = o.get("/w/fresh/settings")
	if code != http.StatusOK {
		t.Fatalf("after linking: %d", code)
	}
	wantIn(t, "after linking", page, "GitHub organization beta", `aria-label="Disconnect GitHub organization beta from Fresh"`)
	wantNotIn(t, "after linking", page, "Connect an account first")

	// One code account: the page opens on Home.
	o.fl.ownerID = "50"
	code, page = o.get("/w/fabrikam")
	if code != http.StatusOK {
		t.Fatalf("/w/fabrikam: %d", code)
	}
	wantIn(t, "one code account", page, "1 repository.", `<a href="/w/fabrikam" aria-current="page">Home</a>`)
	wantNotIn(t, "one code account", page, "Connect an account first")
}

// Its maker renames an organization with no code account, and deletes it;
// the old address redirects to the new one.
func TestOrgPageNoCodeAccountRenameDelete(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	f.add(workspaces.Workspace{ID: freshID, Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	r := o.signedIn(httptest.NewRequest(http.MethodPost, "/w/fresh/name", strings.NewReader(form("name", "Fresh Co", "slug", "", "tab", "linked").Encode())))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/fresh-co/settings" {
		t.Fatalf("rename: %d to %q", w.Code, w.Header().Get("Location"))
	}
	r = o.signedIn(httptest.NewRequest(http.MethodGet, "/w/fresh/people", nil))
	w = httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "/w/fresh-co/people" {
		t.Errorf("the old slug: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if code, page := o.post("/w/fresh-co/name", form("name", "FABRIKAM", "slug", "")); code != http.StatusConflict || !strings.Contains(page, workspaces.ErrNameTaken.Error()) {
		t.Errorf("a taken name: %d", code)
	}
	if code, page := o.post("/w/fresh-co/delete", form("name", "fresh")); code != http.StatusBadRequest || !strings.Contains(page, orgDeleteTypeText) {
		t.Errorf("the name not typed exactly: %d", code)
	}
	code, _ := o.post("/w/fresh-co/delete", form("name", "Fresh Co"))
	if code != http.StatusSeeOther || !slices.Contains(f.deleted, freshID) {
		t.Fatalf("delete: %d, deleted %v", code, f.deleted)
	}
}

// Nobody but its members sees an organization with no code account: a
// signed-in person who didn't make it, and a signed-out visitor, get the
// same answer as at an address no organization has, and nothing it posts
// changes it (#5507).
func TestOrgPageNoCodeAccountStrangers(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web"}, map[string]string{"beta": "60"})
	o.gh("/orgs/beta/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"beta","id":60}}`)
	// Made by someone else (account 2); octo owns acme, linked to FABRIKAM.
	f.add(workspaces.Workspace{ID: freshID, Name: "Theirs", Slug: "theirs", MadeBy: workspaces.Person{ID: "2", Login: "ana"}})
	for _, p := range []string{"/w/theirs", "/w/theirs/settings", "/w/theirs/rules"} {
		code, page := o.get(p)
		nc, _ := o.get(strings.Replace(p, "theirs", "nobody", 1))
		if code != http.StatusNotFound || nc != code || strings.Contains(page, "Theirs") {
			t.Errorf("%s for someone else: %d (an address nobody has: %d)", p, code, nc)
		}
	}
	for _, p := range []string{"/w/theirs/settings", "/w/theirs/name", "/w/theirs/delete"} {
		code, _ := o.post(p, form("act", "link", "host", "github.com", "owner_id", "60", "name", "Theirs", "slug", "mine"))
		if code != http.StatusNotFound {
			t.Errorf("POST %s by someone else: %d, want 404", p, code)
		}
	}
	if f.linkedTo("github.com", "60") != "" || len(f.deleted) != 0 {
		t.Errorf("a stranger changed it: linked to %q, deleted %v", f.linkedTo("github.com", "60"), f.deleted)
	}
	if got, _ := f.WorkspaceByID(context.Background(), freshID); got.Name != "Theirs" {
		t.Errorf("renamed by a stranger to %q", got.Name)
	}
	// Signed out: asked to sign in, exactly as at an address nobody has.
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000e5", Name: "Mine", Slug: "mine", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	out := func(p string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, p, nil)
		r.Host = "localhost"
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		return w
	}
	for _, p := range []string{"/w/mine", "/w/mine/settings"} {
		w, n := out(p), out(strings.Replace(p, "mine", "nobody", 1))
		if w.Code != n.Code || strings.Replace(w.Header().Get("Location"), "mine", "nobody", 1) != n.Header().Get("Location") || strings.Contains(w.Body.String(), "Mine") {
			t.Errorf("%s signed out: %d %q; an address nobody has: %d %q", p, w.Code, w.Header().Get("Location"), n.Code, n.Header().Get("Location"))
		}
	}
}

// #5782: without sign-in nobody is an organization's maker, so whoever
// may edit repository settings (canEdit) opens one with no code account
// (docs/design/orgs, "Server file"): its pages as for its maker, but
// Delete organization, which needs owners of its code accounts; it is
// renamed and links its first code account. A call with an access key
// still gets not found, and changes nothing.
func TestOrgPageNoCodeAccountWithoutSignIn(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web"}, map[string]string{"beta": "60"})
	readsEvery(o, f)
	o.app.Auth = nil
	f.add(workspaces.Workspace{ID: freshID, Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "2", Login: "ana"}})
	send := func(method, target string, v url.Values, key bool) *httptest.ResponseRecorder {
		var body io.Reader
		if v != nil {
			body = strings.NewReader(v.Encode())
		}
		r := httptest.NewRequest(method, target, body)
		r.Host = "localhost"
		if v != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		if key {
			r.Header.Set("Authorization", "Bearer mpa_x")
		}
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		return w
	}

	t.Run("an access key", func(t *testing.T) {
		for _, p := range []string{"/w/fresh", "/w/fresh/settings", "/w/fresh/rules"} {
			w, n := send(http.MethodGet, p, nil, true), send(http.MethodGet, strings.Replace(p, "fresh", "nobody", 1), nil, true)
			if w.Code != http.StatusNotFound || n.Code != w.Code || strings.Contains(w.Body.String(), "Fresh") {
				t.Errorf("GET %s with a key: %d (an address nobody has: %d)", p, w.Code, n.Code)
			}
		}
		for _, p := range []string{"/w/fresh/settings", "/w/fresh/name"} {
			v := form("act", "link", "host", "github.com", "owner_id", "60", "name", "Keyed", "slug", "")
			w, n := send(http.MethodPost, p, v, true), send(http.MethodPost, strings.Replace(p, "fresh", "nobody", 1), v, true)
			if w.Code < http.StatusBadRequest || n.Code != w.Code {
				t.Errorf("POST %s with a key: %d (an address nobody has: %d), want refused the same", p, w.Code, n.Code)
			}
		}
		if f.linkedTo("github.com", "60") != "" {
			t.Errorf("a key linked beta to %q", f.linkedTo("github.com", "60"))
		}
		if got, _ := f.WorkspaceByID(context.Background(), freshID); got.Name != "Fresh" {
			t.Errorf("renamed with a key to %q", got.Name)
		}
	})

	w := send(http.MethodGet, "/w/fresh", nil, false)
	page := html.UnescapeString(w.Body.String())
	if w.Code != http.StatusOK {
		t.Fatalf("/w/fresh without sign-in: %d %s", w.Code, page)
	}
	wantIn(t, "settings", page, "Workspace settings: Fresh", "Fresh has no connected account yet.",
		"Connect to Fresh", `aria-label="Connect GitHub organization beta to Fresh"`, "Name and address", `action="/w/fresh/name"`)
	wantNotIn(t, "settings", page, "Ask an owner of", "Delete workspace")
	for _, tab := range []string{"rules", "projects", "people", "team"} {
		w := send(http.MethodGet, "/w/fresh/"+tab, nil, false)
		page := html.UnescapeString(w.Body.String())
		if w.Code != http.StatusOK {
			t.Fatalf("/w/fresh/%s: %d", tab, w.Code)
		}
		wantIn(t, tab, page, "Connect an account first", noCodeOrgText)
		wantNotIn(t, tab, page, "Rules for every repository", "Delete workspace")
	}
	// Settings stay read-only: nothing that reads or changes them answers.
	for _, p := range []string{"/w/fresh/rules", "/w/fresh/people", "/w/fresh/projects"} {
		if w := send(http.MethodPost, p, form("setting", "mode", "value", "x"), false); w.Code != http.StatusNotFound {
			t.Errorf("POST %s: %d, want 404", p, w.Code)
		}
	}
	if w := send(http.MethodPost, "/w/fresh/delete", form("name", "Fresh"), false); w.Code != http.StatusForbidden || len(f.deleted) != 0 {
		t.Errorf("delete without sign-in: %d, deleted %v", w.Code, f.deleted)
	}

	if w := send(http.MethodPost, "/w/fresh/name", form("name", "Fresh Co", "slug", "", "tab", "linked"), false); w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/fresh-co/settings" {
		t.Fatalf("rename: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if w := send(http.MethodGet, "/w/fresh/people", nil, false); w.Code != http.StatusFound || w.Header().Get("Location") != "/w/fresh-co/people" {
		t.Errorf("the old slug: %d to %q", w.Code, w.Header().Get("Location"))
	}
	if w := send(http.MethodPost, "/w/fresh-co/settings", form("act", "link", "host", "github.com", "owner_id", "999"), false); w.Code != http.StatusBadRequest {
		t.Errorf("linking a code account not listed: %d", w.Code)
	}
	w = send(http.MethodPost, "/w/fresh-co/settings", form("act", "link", "host", "github.com", "owner_id", "60"), false)
	w = send(http.MethodPost, "/w/fresh-co/settings", form("act", "link", "host", "github.com", "owner_id", "60", "confirm", "yes", "seen", seenIn(t, w.Body.String())), false)
	wantLinkedTo(t, w, f, "/w/fresh-co/settings", "60", freshID)
}

// #5635: the merge rules row says a repository that saves its own rules
// uses those instead, and, while the rules here are the server's built-in
// ones, that where nobody else can approve risky files and open security
// alerts get 1 reviewer agent instead of 1 person (as a repository's Rules
// page says). Rules set at the level drop that second sentence.
func TestOrgPageMergeRowSaysWhichRules(t *testing.T) {
	t.Parallel()
	o := newLevelPageSite(t)
	_, page := o.get("/w/acme/rules")
	row := html.UnescapeString(rowOf(t, page, "row-merge"))
	wantIn(t, "built-in", row, levelMergeOwnHint, levelMergeSoloHint, "Risky files: 1 person approves")
	p, _ := mergerule.Preset("people_approve")
	o.fl.put(apiOrg, levels.Merge, levels.Entry{Value: p})
	_, page = o.get("/w/acme/rules")
	row = html.UnescapeString(rowOf(t, page, "row-merge"))
	wantIn(t, "set here", row, levelMergeOwnHint)
	wantNotIn(t, "set here", row, levelMergeSoloHint)
}

// Settings › Workspace (#235): /settings lists each of the person's
// workspaces, each leading to its own settings page (name, connected
// accounts, plan, delete); a code account in no workspace (beta, gamma)
// has no such page and isn't listed; New workspace ends the list. The
// workspace's tabs no longer hold them.
func TestSettingsWorkspaceSection(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "1", []string{"beta/web", "gamma/api"}, map[string]string{"beta": "60", "gamma": "70"})
	r := o.signedIn(httptest.NewRequest(http.MethodGet, "/settings", nil))
	r.Host = "localhost"
	w := httptest.NewRecorder()
	o.app.settingsPage(w, r)
	page := html.UnescapeString(w.Body.String())
	i := strings.Index(page, `id="workspace-title"`)
	if w.Code != http.StatusOK || i < 0 {
		t.Fatalf("/settings: %d, no Workspace section:\n%s", w.Code, page)
	}
	wantIn(t, "nav", page, `href="#workspace"`)
	section := page[i:]
	section = section[:strings.Index(section, "</section>")]
	inOrder(t, section, "FABRIKAM", `href="/w/fabrikam/settings"`, "New workspace", `href="`+newOrgPath+`"`)
	wantIn(t, "accounts in no workspace", section, "beta", "gamma", "Not in a workspace yet.")
	wantNotIn(t, "workspace section", section, "/w/beta", "/w/gamma")
	inOrder(t, page, `id="account-title"`, `id="workspace-title"`, `id="repository-title"`)
	// No tab of the workspace leads to its settings or holds them.
	for _, tab := range []string{"", "/rules", "/people", "/projects", "/team"} {
		wantNotIn(t, "tab "+tab, mustGet(t, o, "/w/fabrikam"+tab), ">Linked<", `action="/w/fabrikam/name"`, `action="/w/fabrikam/delete"`)
	}
}

// The Workspace rows: the workspace of the page the person came from
// first, then the others as the switcher orders them; an account in no
// workspace and anything not a workspace's page left out; at most
// settingsWorkspacesMax, then one line saying where the rest are; none
// says so; New workspace only for someone signed in.
func TestSettingsWorkspaceRows(t *testing.T) {
	t.Parallel()
	s := &Server{}
	r := httptest.NewRequest(http.MethodGet, "/settings", nil)
	titles := func(rows []uiRow) (out []string) {
		for _, row := range rows {
			out = append(out, row.Title)
		}
		return out
	}
	var d pageData
	d.Head.Owners = []crumb{{"Alpha", "/w/alpha"}, {"Beta", "/w/beta"}, {"Gamma", "/w/gamma"}, {"Old", "/o/old"}}
	d.Head.Path = []crumb{{"Gamma", "/w/gamma"}}
	d.Head.NewOrg = newOrgPath
	rows := s.settingsWorkspaces(r, d)
	if got := strings.Join(titles(rows), ", "); got != "Gamma, Alpha, Beta, New workspace" {
		t.Errorf("rows: %s", got)
	}
	if rows[0].Action == nil || rows[0].Action.Href != "/w/gamma/settings" {
		t.Errorf("Gamma's row leads to %+v", rows[0].Action)
	}
	d.Head.Path, d.Head.NewOrg = nil, ""
	d.Head.Owners = nil
	for i := range settingsWorkspacesMax + 3 {
		d.Head.Owners = append(d.Head.Owners, crumb{fmt.Sprintf("W%02d", i), fmt.Sprintf("/w/w%02d", i)})
	}
	rows = s.settingsWorkspaces(r, d)
	if len(rows) != settingsWorkspacesMax+1 || rows[settingsWorkspacesMax].Title != "More workspaces" || rows[settingsWorkspacesMax].Action != nil {
		t.Errorf("past the most: %v", titles(rows))
	}
	d.Head.Owners = nil
	if got := strings.Join(titles(s.settingsWorkspaces(r, d)), ", "); got != "No workspace yet" {
		t.Errorf("none: %s", got)
	}
}

// moveSite is octo, Admin of FABRIKAM (acme) and of the workspace of fabrikam
// (both accounts are octo's), on the settings of the second one.
func moveSite(t *testing.T) (*levelPageSite, *orgPageStore) {
	t.Helper()
	o, f := joinSite(t)
	f.setUp[fabrikamAutoID] = true
	return o, f
}

const moveSettings = "/w/fabrikam-2/settings"

// moveForm is what Move to another workspace posts for fabrikam.
func moveForm(more ...string) url.Values {
	return form(append([]string{"act", "move", "host", "github.com", "owner_id", "70"}, more...)...)
}

// Move to another workspace (#1199) is on a connected account for someone who
// is Admin of both workspaces: one press shows what changes and who gains
// access, and only a yes to exactly those lines moves it.
func TestMoveAccount(t *testing.T) {
	t.Parallel()
	o, f := moveSite(t)
	_, page := o.get(moveSettings)
	wantIn(t, "the row", mainOf(page), "Move to another workspace", `name="act" value="move"`)
	code, page := o.post(moveSettings, moveForm())
	if code != http.StatusOK || f.linkedTo("github.com", "70") != fabrikamAutoID {
		t.Fatalf("asked: %d, in %q", code, f.linkedTo("github.com", "70"))
	}
	wantIn(t, "the question", page, "Move GitHub organization fabrikam to FABRIKAM?", "Moving GitHub organization fabrikam to workspace FABRIKAM changes 1 repository:", "Nothing gets looser.",
		"Gains access:", "Loses access: everyone whose role is in fabrikam (2) only.", "Its repositories leave the projects of fabrikam (2) and keep their own changes.", "Nothing changes until you move it.", "Move it", "Keep it here")
	seen := seenIn(t, page)
	// A yes with no mark, or to other lines, asks again.
	for _, v := range []url.Values{moveForm("to", fabrikamID, "confirm", "yes"), moveForm("to", fabrikamID, "confirm", "yes", "seen", "0000000000000000"), moveForm("to", fabrikamID, "seen", seen)} {
		if code, _ := o.post(moveSettings, v); code != http.StatusOK || f.linkedTo("github.com", "70") != fabrikamAutoID {
			t.Fatalf("%v: %d, in %q", v, code, f.linkedTo("github.com", "70"))
		}
	}
	w := postAs(o, moveSettings, moveForm("to", fabrikamID, "confirm", "yes", "seen", seen))
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/fabrikam/settings" || f.linkedTo("github.com", "70") != fabrikamID {
		t.Fatalf("moved: %d to %q, in %q", w.Code, w.Header().Get("Location"), f.linkedTo("github.com", "70"))
	}
}

// What gets looser is listed first, and then only an owner of the account on
// its code host may move it: a role in Mergepace isn't enough (#1199).
func TestMoveAccountLooser(t *testing.T) {
	t.Parallel()
	o, f := moveSite(t)
	o.fl.put(apiOrg, levels.RunMinutes, levels.Entry{Value: 1000})
	code, page := o.post(moveSettings, moveForm())
	if code != http.StatusOK {
		t.Fatalf("asked: %d", code)
	}
	wantIn(t, "looser", page, "fabrikam/ios changes:", "Looser: ")
	// A repository of it the person can't see counts as looser, unnamed.
	o, f = moveSite(t)
	f.repoNames = map[string][]string{"70": {"fabrikam/ios", "fabrikam/hidden"}}
	_, page = o.post(moveSettings, moveForm())
	wantIn(t, "hidden", page, "Looser, maybe: it has repositories you can't see here")
	wantNotIn(t, "hidden", page, "fabrikam/hidden")
}

// Someone who isn't Admin of both, read fresh, is offered nothing and
// refused, and nothing moves (#1199).
func TestMoveAccountNeedsBoth(t *testing.T) {
	t.Parallel()
	member := `{"state":"active","role":"member","user":{"login":"octo","id":1},"organization":{"login":"fabrikam","id":70}}`
	for name, set := range map[string]func(o *levelPageSite, f *orgPageStore){
		"not of the other": func(o *levelPageSite, _ *orgPageStore) { o.role(acmeMember, http.StatusOK); o.perm("write") },
		"not of this one":  func(o *levelPageSite, _ *orgPageStore) { o.gh("/orgs/fabrikam/memberships/octo", member) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o, f := moveSite(t)
			set(o, f)
			if _, page := o.get(moveSettings); strings.Contains(page, "Move to another workspace") {
				t.Error("offered")
			}
			for _, v := range []url.Values{moveForm(), moveForm("to", fabrikamID), moveForm("to", fabrikamID, "confirm", "yes", "seen", "0000000000000000")} {
				if code, _ := o.post(moveSettings, v); code < http.StatusBadRequest || f.linkedTo("github.com", "70") != fabrikamAutoID {
					t.Errorf("%v: %d, in %q", v, code, f.linkedTo("github.com", "70"))
				}
			}
		})
	}
	o, f := moveSite(t)
	for _, to := range []string{"0192f0a0-0000-7000-8000-000000000999", fabrikamAutoID, "x"} {
		if code, page := o.post(moveSettings, moveForm("to", to)); code != http.StatusForbidden || !strings.Contains(page, workspaces.ErrMoveNeedsAdmin.Error()) {
			t.Errorf("to %s: %d", to, code)
		}
	}
	if code, _ := o.post(moveSettings, form("act", "move", "host", "github.com", "owner_id", "50", "to", fabrikamID)); code != http.StatusConflict || f.linkedTo("github.com", "50") != fabrikamID {
		t.Errorf("an account of another workspace: %d", code)
	}
}

// With several workspaces to move to, it asks which one first.
func TestMoveAccountPicksWorkspace(t *testing.T) {
	t.Parallel()
	o, f := moveSite(t)
	const third = "0192f0a0-0000-7000-8000-0000000000e1"
	f.add(workspaces.Workspace{ID: third, Name: "Third", Slug: "third", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	code, page := o.post(moveSettings, moveForm())
	if code != http.StatusOK {
		t.Fatalf("asked: %d", code)
	}
	wantIn(t, "which", page, "Move GitHub organization fabrikam to which workspace?", `value="`+third+`"`, `value="`+fabrikamID+`"`, "Show what changes")
	wantNotIn(t, "which", page, "Move it")
	_, page = o.post(moveSettings, moveForm("to", third))
	wantIn(t, "picked", page, "Move GitHub organization fabrikam to Third?", "Move it")
}

// Disconnecting an account makes its repositories looser, so a role given in
// Mergepace isn't enough, as for every other change that does: an invited
// Admin or Owner isn't offered it and is refused, and an owner of the account
// on its code host still may.
func TestOrgPageUnlinkNotByAGivenRole(t *testing.T) {
	t.Parallel()
	f := newOrgPageStore()
	acme := workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"}
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "FABRIKAM", Slug: "fabrikam"}, acme)
	ps := newPeopleSite(t, func(s *Server) {
		db := &orgPageLevels{pageLevels: unkept(s.levelsStore()).(*projectPageLevels).pageLevels, orgPageStore: f}
		s.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return db })
	})
	const page = "/w/fabrikam/settings"
	unlink := form("act", "unlink", "host", acme.Host, "owner_id", acme.OwnerID, "confirm", "yes")
	for _, role := range []string{store.GrantAdmin, store.GrantOwner} {
		if code, out := ps.call("owner", http.MethodPost, "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"`+role+`"}`); code != http.StatusOK {
			t.Fatalf("give %s: %d %v", role, code, out)
		}
		code, body := ps.page("ana", http.MethodGet, page, nil)
		if code != http.StatusOK || strings.Contains(body, `value="unlink"`) {
			t.Errorf("given %s: %d, offered Disconnect: %v", role, code, strings.Contains(body, `value="unlink"`))
		}
		code, body = ps.page("ana", http.MethodPost, page, unlink)
		if code != http.StatusForbidden || f.linkedTo(acme.Host, acme.OwnerID) != fabrikamID {
			t.Errorf("given %s: %d, linked to %q", role, code, f.linkedTo(acme.Host, acme.OwnerID))
		}
		mustHave(t, "given "+role, body, html.EscapeString(workspaces.ErrUnlinkNeedsRole.Error()))
	}
	if _, body := ps.page("owner", http.MethodGet, page, nil); !strings.Contains(body, `value="unlink"`) {
		t.Error("the account's owner isn't offered Disconnect")
	}
	if code, _ := ps.page("owner", http.MethodPost, page, unlink); code != http.StatusSeeOther || f.linkedTo(acme.Host, acme.OwnerID) != "" {
		t.Errorf("the account's owner: %d, linked to %q", code, f.linkedTo(acme.Host, acme.OwnerID))
	}
}
