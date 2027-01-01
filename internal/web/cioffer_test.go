package web

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/actions"
	"github.com/mergepace/mergepace/internal/store"
)

// offerLaunchers is a launcher store that keeps CI offers too, in memory,
// as store.DB does.
type offerLaunchers struct {
	*fakeLaunchers
	om     sync.Mutex
	offers map[string]store.CIOffer
	// readErr, takeErr and setErr make those calls fail (the database
	// down).
	readErr, takeErr, setErr error
	// replaced makes SetCIOfferFailed find a newer offer (it saves nothing).
	replaced bool
	// newer, when set, is saved by the next SetCIOfferFailed just before
	// it looks (a newer offer made meanwhile).
	newer *store.CIOffer
}

// workflowPath is where the first launcher file goes.
const workflowPath = ".github/workflows/" + actions.FileName

// offerKey is an offer's key in offerLaunchers: one per repository and file.
func offerKey(repo, workflow string) string { return strings.ToLower(repo) + "|" + workflow }

func (f *offerLaunchers) SaveCIOffer(_ context.Context, o store.CIOffer) error {
	f.om.Lock()
	defer f.om.Unlock()
	o.Created = o.Created.Truncate(time.Microsecond)
	k := offerKey(o.Repo, o.Workflow)
	if had, ok := f.offers[k]; ok && had.Created.After(o.Created) {
		return nil // a newer offer is kept
	}
	f.offers[k] = o
	return nil
}

func (f *offerLaunchers) CIOffersOf(_ context.Context, repo string) ([]store.CIOffer, error) {
	f.om.Lock()
	defer f.om.Unlock()
	if f.readErr != nil {
		return nil, f.readErr
	}
	var out []store.CIOffer
	for _, o := range f.offers {
		if strings.EqualFold(o.Repo, repo) {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b store.CIOffer) int {
		if c := a.Created.Compare(b.Created); c != 0 {
			return c
		}
		return strings.Compare(a.Workflow, b.Workflow)
	})
	return out, nil
}

func (f *offerLaunchers) TakeCIOffer(_ context.Context, repo, workflow string, created time.Time) (bool, error) {
	f.om.Lock()
	defer f.om.Unlock()
	if f.takeErr != nil {
		return false, f.takeErr
	}
	k := offerKey(repo, workflow)
	o, ok := f.offers[k]
	if !ok || !o.Created.Equal(created) {
		return false, nil
	}
	delete(f.offers, k)
	return true, nil
}

func (f *offerLaunchers) SetCIOfferFailed(_ context.Context, repo, workflow string, created time.Time, why string) (bool, error) {
	f.om.Lock()
	defer f.om.Unlock()
	if f.setErr != nil {
		return false, f.setErr
	}
	if f.newer != nil {
		f.offers[offerKey(f.newer.Repo, f.newer.Workflow)] = *f.newer
		f.newer = nil
	}
	k := offerKey(repo, workflow)
	o, ok := f.offers[k]
	if f.replaced || !ok || !o.Created.Equal(created) {
		return false, nil
	}
	o.Failed = why
	f.offers[k] = o
	return true, nil
}

// offer is acme/app's offer for the first file.
func (f *offerLaunchers) offer() (store.CIOffer, bool) {
	return f.offerFor(actions.FileName)
}

// offerFor is acme/app's offer for file.
func (f *offerLaunchers) offerFor(file string) (store.CIOffer, bool) {
	f.om.Lock()
	defer f.om.Unlock()
	o, ok := f.offers[offerKey("acme/app", file)]
	return o, ok
}

// mapFiles is a default branch with these files.
type mapFiles struct {
	mu    sync.Mutex
	head  string
	files map[string]string
}

func (m *mapFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return "main", m.head, nil
}

func (m *mapFiles) ReadFile(_ context.Context, _, _, _, path string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.files[path]
	return []byte(b), ok, nil
}

func (m *mapFiles) set(head string, files map[string]string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.head, m.files = head, files
}

func TestCILauncherAddedOnMerge(t *testing.T) {
	t.Parallel()

	srv, app, h, c, db, files := ciOfferSite(t)
	setPerm := func(p string) {
		h.mu.Lock()
		h.perm, h.octo = p, p
		h.mu.Unlock()
		forgetPerms(app)
	}
	ctx := context.Background()

	// The step says Mergepace adds the launcher, and the button posts.
	_, b := getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci&ci_agent=claude")
	for _, w := range []string{`action="/r/acme/app/agents/ci-file"`, `name="ci_role" value="builder"`, `name="ci_role" value="reviewer"`,
		"Mergepace adds the connection for you (builder and reviewer)", "Open the file on GitHub ↗"} {
		if !strings.Contains(b, w) {
			t.Errorf("agents page lacks %q", w)
		}
	}
	press := func(path string, form url.Values) (*http.Response, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 32<<10)
		for {
			n, err := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return resp, sb.String()
	}
	form := url.Values{"ci_agent": {"claude"}, "ci_role": {"reviewer", "builder", "boss"}, "ci_tier": {"strong", "huge"}}
	open := func() string {
		t.Helper()
		resp, body := press("/r/acme/app/agents/ci-file", form)
		if resp.StatusCode != http.StatusSeeOther {
			t.Fatalf("open: %d %s", resp.StatusCode, body)
		}
		u, _ := url.Parse(resp.Header.Get("Location"))
		if !strings.HasSuffix(u.Path, "/acme/app/new/main") || u.Query().Get("filename") != ".github/workflows/mergepace-launcher.yml" {
			t.Fatalf("goes to %s", u)
		}
		return u.Query().Get("value")
	}
	file := open()
	o, ok := db.offer()
	if !ok || o.Login == "" || o.Workflow != "mergepace-launcher.yml" || o.FileSHA != fileSHA([]byte(file)) ||
		!slices.Equal(o.Roles, []string{"builder", "reviewer"}) || !slices.Equal(o.Tiers, []string{"strong"}) || o.Failed != "" {
		t.Fatalf("offer %+v", o)
	}
	if _, b = getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci"); !strings.Contains(b, "Mergepace adds the connection for you") {
		t.Error("waiting offer not shown")
	}

	// Only the file landed: it waits.
	files.set("h2", map[string]string{".github/workflows/mergepace-launcher.yml": file})
	app.checkCIOffer(ctx, "acme/app")
	if db.count() != 0 {
		t.Fatal("added before the start event is on")
	}
	// Both landed: one launcher per role, by the admin who asked.
	on := map[string]string{".mergepace.yml": "launch:\n  start_event: true\n", ".github/workflows/mergepace-launcher.yml": file}
	files.set("h3", on)
	keepHold(app, "acme/app", map[string]dispatch.CantApprove{"old": dispatch.CantApproveSameAccount})
	app.checkCIOffer(ctx, "acme/app")
	// The kept reviewer-hold answer is forgotten, as by the launcher API's
	// add, so Setup reads the new launchers at once (#2220).
	if holdKept(app, "acme/app") {
		t.Error("adding the launchers kept the reviewer-hold answer")
	}
	var roles []string
	for _, l := range db.snapshot() {
		if l.Kind != launcher.KindStartEvent || l.URL != "mergepace-launcher.yml" || l.Tier != "strong" || l.CreatedBy != o.Login || l.CreatedByID != o.AccountID || l.CreatedByID == 0 || len(l.Sealed) == 0 {
			t.Errorf("launcher %+v", l)
		}
		roles = append(roles, string(l.Role))
	}
	slices.Sort(roles)
	if !slices.Equal(roles, []string{"builder", "reviewer"}) {
		t.Fatalf("roles %v", roles)
	}
	if _, ok := db.offer(); ok {
		t.Fatal("offer kept after adding")
	}
	added := 0
	for _, e := range app.Events.Recent("acme/app", 100) {
		if e.Kind == events.LauncherAdded && e.Agent == o.Login {
			added++
			if !db.has(e.Launcher) { // #2182
				t.Errorf("launcher_added names launcher %q, not one saved", e.Launcher)
			}
		}
	}
	if added != 2 {
		t.Errorf("%d launcher_added events by %s", added, o.Login)
	}
	app.checkCIOffer(ctx, "acme/app") // nothing left to add
	if db.count() != 2 {
		t.Fatalf("%d launchers", db.count())
	}

	// The merged file isn't the one offered: Setup asks an admin.
	db.clear()
	file = open()
	files.set("h4", map[string]string{".mergepace.yml": on[".mergepace.yml"], ".github/workflows/mergepace-launcher.yml": file + "# changed\n"})
	app.checkCIOffer(ctx, "acme/app")
	if o, _ := db.offer(); !strings.Contains(o.Failed, "isn't the file Mergepace made") || db.count() != 0 {
		t.Fatalf("changed file: %+v, %d launchers", o, db.count())
	}
	_, b = get(t, c, srv.URL+"/r/acme/app/setup?open=setup")
	for _, w := range []string{"Add the connection", "isn&#39;t the file Mergepace made", "/r/acme/app/setup/add-launcher", "Don&#39;t add it"} {
		if !strings.Contains(b, w) {
			t.Errorf("setup lacks %q", w)
		}
	}
	if _, b = getTeam(t, c, srv.URL+"/r/acme/app/agents?where=ci"); !strings.Contains(b, "couldn't add the connection by itself") {
		t.Error("failed offer not shown on Agents")
	}
	// The admin checked it: Add the launcher adds it, by them.
	if resp, body := press("/r/acme/app/setup/add-launcher", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("add: %d %s", resp.StatusCode, body)
	}
	if db.count() != 2 {
		t.Fatalf("%d launchers after Add the connection", db.count())
	}
	if _, ok := db.offer(); ok {
		t.Fatal("offer kept")
	}

	// No longer an admin when it lands: nothing is added.
	db.clear()
	file = open()
	setPerm("write")
	files.set("h5", map[string]string{".mergepace.yml": on[".mergepace.yml"], ".github/workflows/mergepace-launcher.yml": file})
	app.checkCIOffer(ctx, "acme/app")
	if o, _ := db.offer(); !strings.Contains(o.Failed, "is no longer an admin") || db.count() != 0 {
		t.Fatalf("not admin: %+v, %d launchers", o, db.count())
	}
	// Only an admin may press the Setup buttons.
	if resp, _ := press("/r/acme/app/setup/drop-launcher", nil); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("drop by a non-admin: %d", resp.StatusCode)
	}
	if resp, _ := press("/r/acme/app/agents/ci-file", form); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("open by a non-admin: %d", resp.StatusCode)
	}
	setPerm("admin")
	if resp, body := press("/r/acme/app/setup/drop-launcher", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("drop: %d %s", resp.StatusCode, body)
	}
	if _, ok := db.offer(); ok || db.count() != 0 {
		t.Fatal("dropped offer kept, or a launcher added")
	}

	// A push touching a workflow file checks the offer by itself.
	file = open()
	files.set("h6", map[string]string{".mergepace.yml": on[".mergepace.yml"], ".github/workflows/mergepace-launcher.yml": file})
	app.ciOfferAfterPush("acme/app", []webhookCommit{{Modified: []string{"README.md"}}})
	app.ciOfferAfterPush("acme/app", []webhookCommit{{Added: []string{".github/workflows/mergepace-launcher.yml"}}})
	waitUntil(t, "both launchers to be saved after the push", func() bool {
		db.mu.Lock()
		defer db.mu.Unlock()
		return len(db.saved) == 2
	})

	// The repository was replaced by another of the same name before the
	// changes landed: nothing is added, and Setup says why.
	repoID := func(id string) *github.RepoIDs {
		return &github.RepoIDs{Fetch: func(context.Context, string, string) (string, error) { return id, nil }}
	}
	db.clear()
	app.RepoIDs = repoID("7")
	file = open()
	if o, _ := db.offer(); o.RepoID != "7" || o.RepoHost == "" {
		t.Fatalf("offer without the repository's ID: %+v", o)
	}
	app.RepoIDs = repoID("8")
	files.set("h7", map[string]string{".mergepace.yml": on[".mergepace.yml"], ".github/workflows/mergepace-launcher.yml": file})
	app.checkCIOffer(ctx, "acme/app")
	if o, _ := db.offer(); !strings.Contains(o.Failed, "was replaced by another") || db.count() != 0 {
		t.Fatalf("replaced repository: %+v, %d launchers", o, db.count())
	}
	_, b = get(t, c, srv.URL+"/r/acme/app/setup?open=setup")
	for _, w := range []string{"Add the connection", "was replaced by another"} {
		if !strings.Contains(b, w) {
			t.Errorf("setup lacks %q", w)
		}
	}
	if resp, body := press("/r/acme/app/setup/drop-launcher", nil); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("drop: %d %s", resp.StatusCode, body)
	}
	app.RepoIDs = nil

	// Stop using Mergepace drops a waiting offer with the launchers.
	open()
	if st := app.stopLaunchers(ctx, "acme/app", "octo", 0); !st.OK {
		t.Fatalf("stop: %+v", st)
	}
	if _, ok := db.offer(); ok {
		t.Fatal("offer kept after Stop using")
	}
}

// noBranchFiles can't read the default branch.
type noBranchFiles struct{}

func (noBranchFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	return "", "", errors.New("down")
}

func (noBranchFiles) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	return nil, false, errors.New("down")
}

// ciOfferSite is a site where an admin is signed in and "In my CI" keeps
// and checks offers: an https address, repository files (none yet), Setup
// checks and the start event kind.
func ciOfferSite(t *testing.T) (*httptest.Server, *Server, *prHost, *http.Client, *offerLaunchers, *mapFiles) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.perm, h.octo = "admin", "admin"
	h.mu.Unlock()
	forgetPerms(app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	app.PublicURL = "https://mp.example.com"
	files := &mapFiles{head: "h1", files: map[string]string{}}
	app.RepoFiles = files
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	db := &offerLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, offers: map[string]store.CIOffer{}}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	kinds := new(launcher.Registry)
	kinds.Register(&hostKind{Fake: launcher.Fake{KindName: launcher.KindStartEvent},
		files: map[string]bool{"mergepace-launcher.yml": true, "mergepace-launcher-2.yml": true, "mergepace-launcher-3.yml": true}})
	app.Launch.Store, app.Launch.Sealer, app.Launch.Kinds = db, sealer, kinds
	return srv, app, h, c, db, files
}

// offerApp is a server that keeps and checks offers (an admin signed in,
// repository files, Setup checks, the start event kind), with the start
// event on and the offered file on the default branch.
func offerApp(t *testing.T) (*Server, *offerLaunchers, *mapFiles, *hostKind, store.CIOffer) {
	t.Helper()
	_, app, h, _ := signedInMergeSite(t)
	h.mu.Lock()
	h.perm, h.octo = "admin", "admin"
	h.mu.Unlock()
	forgetPerms(app)
	file := "the file Mergepace made\n"
	files := &mapFiles{head: "h1", files: map[string]string{".mergepace.yml": "launch:\n  start_event: true\n", workflowPath: file}}
	app.RepoFiles = files
	app.Setup = &fakeSetup{ok: true, checked: setupChecked}
	db := &offerLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, offers: map[string]store.CIOffer{}}
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	kinds := new(launcher.Registry)
	k := &hostKind{Fake: launcher.Fake{KindName: launcher.KindStartEvent}, files: map[string]bool{"mergepace-launcher.yml": true}}
	kinds.Register(k)
	app.Launch.Store, app.Launch.Sealer, app.Launch.Kinds = db, sealer, kinds
	o := store.CIOffer{Repo: "acme/app", Login: "octo", AccountID: 1, Workflow: "mergepace-launcher.yml", FileSHA: fileSHA([]byte(file)),
		Roles: []string{"builder"}, Tiers: []string{"standard"}, Created: app.Now().UTC().Truncate(time.Microsecond)}
	return app, db, files, k, o
}

func (f *offerLaunchers) put(o store.CIOffer) {
	f.om.Lock()
	defer f.om.Unlock()
	f.offers[offerKey(o.Repo, o.Workflow)] = o
}

// snapshot, has and clear touch the saved launchers under the lock: a
// background page read lists them at the same time.
func (f *offerLaunchers) snapshot() []launcher.Launcher {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]launcher.Launcher, 0, len(f.saved))
	for _, l := range f.saved {
		out = append(out, l)
	}
	return out
}

func (f *offerLaunchers) has(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.saved[id]
	return ok
}

func (f *offerLaunchers) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	clear(f.saved)
}

func (f *offerLaunchers) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saved)
}

// addingLaunchers is a launcher store where a background check adds the
// offer's launcher while Stop using removes the others.
type addingLaunchers struct {
	*offerLaunchers
	once sync.Once
	// file is the late launcher's file; "" is the first file's.
	file string
}

func (a *addingLaunchers) DeleteLauncher(ctx context.Context, repo, id string) (bool, error) {
	ok, err := a.offerLaunchers.DeleteLauncher(ctx, repo, id)
	a.once.Do(func() {
		file := cmp.Or(a.file, actions.FileName)
		a.mu.Lock()
		a.saved["l-late"] = launcher.Launcher{ID: "l-late", Repo: "acme/app", Kind: launcher.KindStartEvent, URL: file}
		a.mu.Unlock()
	})
	return ok, err
}

// releasing lets a running check end once Stop using deleted the first
// launcher.
type releasing struct {
	*offerLaunchers
	release chan struct{}
	once    sync.Once
}

func (r *releasing) DeleteLauncher(ctx context.Context, repo, id string) (bool, error) {
	ok, err := r.offerLaunchers.DeleteLauncher(ctx, repo, id)
	r.once.Do(func() { close(r.release) })
	return ok, err
}

// deletingLaunchers refuses every add as the store does while the
// organization's data is being deleted.
type deletingLaunchers struct{ *offerLaunchers }

func (deletingLaunchers) AddLauncher(context.Context, launcher.Launcher) error {
	return secret.ErrOrgDeleting
}
