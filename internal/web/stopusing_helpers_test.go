package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

type fakeStatusWriter struct {
	mu     sync.Mutex
	num    int
	open   bool
	body   string
	edits  []string
	failed error
}

func (f *fakeStatusWriter) FindIssue(_ context.Context, _, _, _ string) (int, bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.num, f.open, f.body, f.failed
}

func (f *fakeStatusWriter) CreateIssue(_ context.Context, _, _, _, body string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.num, f.open, f.body = 9, true, body
	f.edits = append(f.edits, "create")
	return f.num, nil
}

func (f *fakeStatusWriter) EditIssue(_ context.Context, _, _ string, _ int, body string, open bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.open, f.body = open, body
	f.edits = append(f.edits, map[bool]string{true: "reopen", false: "close"}[open])
	return nil
}

// noFiles is route.RepoFiles with nothing in it.
type noFiles struct{}

func (noFiles) DefaultHead(context.Context, string, string) (string, string, error) {
	return "main", "h1", nil
}

func (noFiles) ReadFile(context.Context, string, string, string, string) ([]byte, bool, error) {
	return nil, false, nil
}

// stopSite is a signed-in admin of acme/app with Mergepace's check
// required by its own ruleset, an open status issue, two launchers (one of
// another repository) and an access key.
func stopSite(t *testing.T) (srv string, app *Server, h *setupHost, c *http.Client, issue *fakeStatusWriter, fl *fakeLaunchers, key string) {
	t.Helper()
	s, app, h, c := setupSite(t, &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked}})
	// Mergepace's ruleset requires its check; changing that ruleset (as
	// Mergepace does to stop requiring it) leaves nothing required.
	h.prHost.mu.Lock()
	h.sets = `[{"id":5,"name":"` + CheckName + `","source_type":"Repository"}]`
	h.rules = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"` + CheckName + `","integration_id":99}]}}]`
	h.unrequire = true
	h.prHost.mu.Unlock()
	gh := githubtest.NewServer(t, http.HandlerFunc(h.serve))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	issue = &fakeStatusWriter{num: 4, open: true, body: "waiting"}
	app.StatusIssues, app.RepoFiles = issue, noFiles{}
	fl = &fakeLaunchers{saved: map[string]launcher.Launcher{
		"web":   {ID: "web", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder},
		"other": {ID: "other", Repo: "acme/other", Kind: "webhook", Role: launcher.RoleBuilder},
	}}
	app.Launch.Store = fl
	if app.Tokens == nil {
		b := make([]byte, 32)
		rand.Read(b)
		signer, err := agenttoken.NewSigner(hex.EncodeToString(b))
		if err != nil {
			t.Fatal(err)
		}
		app.Tokens = signer
	}
	if app.Issued == nil {
		app.Issued = &agenttoken.Registry{}
	}
	_, cl, err := app.Tokens.Make("acme/app", "", app.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(cl, app.Now()); err != nil {
		t.Fatal(err)
	}
	// octo/app (a personal account's repository) is readable too, so its
	// page draws "Delete this organization's data" and its refusals.
	app.Router.Src = octoReadable{app.Router.Src}
	mountApp(t, s, app)
	return s.URL, app, h, c, issue, fl, cl.Nonce
}

// octoReadable is a code host that also answers octo/app as a readable
// repository, for the page's "can Mergepace read it" check.
type octoReadable struct{ route.Source }

func (o octoReadable) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	if owner == "octo" && name == "app" {
		return "main", nil
	}
	return o.Source.DefaultBranch(ctx, owner, name)
}

func postStop(t *testing.T, c *http.Client, srv string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv+"/r/acme/app/stop", nil)
	req.Header.Set("Origin", srv)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// labelFake is the code host's task label "agent-ready" in front of the
// stop site's fake host: its description (found false: no label), whether
// an open item carries it, how a delete answers, and the deletes it got.
type labelFake struct {
	mu        sync.Mutex
	found     bool
	desc      string
	inUse     bool
	readErr   int
	deleteErr int
	deletes   int
}

func (f *labelFake) deleted() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.deletes
}

// withLabel puts f in front of app's code host.
func withLabel(t *testing.T, app *Server, f *labelFake) {
	t.Helper()
	target, err := url.Parse(app.GitHub.BaseURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = app.GitHub.HTTP.Transport
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/repos/acme/app/labels/agent-ready" && r.Method == http.MethodGet:
			switch {
			case f.readErr != 0:
				http.Error(w, `{"message":"Server Error"}`, f.readErr)
			case !f.found:
				http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			default:
				io.WriteString(w, `{"name":"agent-ready","description":"`+f.desc+`"}`)
			}
		case r.URL.Path == "/repos/acme/app/labels/agent-ready" && r.Method == http.MethodDelete:
			f.deletes++
			if f.deleteErr != 0 {
				http.Error(w, `{"message":"Resource not accessible by integration"}`, f.deleteErr)
				return
			}
			f.found = false
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/repos/acme/app/issues" && r.URL.Query().Get("labels") == "agent-ready":
			if r.URL.Query().Get("state") != "open" {
				t.Errorf("label use read %s", r.URL.RawQuery)
			}
			if f.inUse {
				io.WriteString(w, `[{"number":12}]`)
				return
			}
			io.WriteString(w, `[]`)
		default:
			f.mu.Unlock()
			proxy.ServeHTTP(w, r)
			f.mu.Lock()
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
}

const keptLabelLine = "Its task label, if Mergepace kept it"

// fakeOrgDeletes is OrgDeleteStore in memory: a deletion finishes after
// batches batches.
type fakeOrgDeletes struct {
	mu          sync.Mutex
	rows        map[string]store.OrgDelete
	batches     int
	asked       []store.OrgDelete
	uninstalled []string
	installed   []string
	checked     map[string]time.Time
	// reads counts OrgDeletesOf calls.
	reads int
	// failing: the batches of this organization fail, and it then
	// waits (as the store's does); failed counts them.
	failing string
	failed  int
	// waiting: the batches of these organizations end waiting for their
	// code host (WaitsForHost), once each, as the store's do; waited
	// counts them.
	waiting []string
	waited  int
	// askErr is AskOrgDelete's error.
	askErr error
	// readErr is OrgDeleteOf's error; listErr OrgDeletesOf's.
	readErr error
	listErr error
}

func (f *fakeOrgDeletes) AskOrgDelete(_ context.Context, d store.OrgDelete, now time.Time) (store.OrgDelete, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.askErr != nil {
		return store.OrgDelete{}, f.askErr
	}
	d.Org, d.Reason, d.Asked, d.Due, d.Total = strings.ToLower(d.Org), store.OrgDeleteAsked, now, now, int64(f.batches)
	f.asked = append(f.asked, d)
	f.rows[d.Org] = d
	return d, nil
}

func (f *fakeOrgDeletes) OrgDeleteOf(_ context.Context, org string) (store.OrgDelete, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.readErr != nil {
		return store.OrgDelete{}, false, f.readErr
	}
	d, ok := f.rows[strings.ToLower(org)]
	if at, checked := f.checked[strings.ToLower(org)]; ok && checked {
		d.Checked = at
	}
	return d, ok, nil
}

func (f *fakeOrgDeletes) OrgDeletesOf(_ context.Context, orgs []string) (map[string]store.OrgDelete, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := map[string]store.OrgDelete{}
	for _, o := range orgs {
		if d, ok := f.rows[strings.ToLower(o)]; ok {
			out[d.Org] = d
		}
	}
	return out, nil
}

func (f *fakeOrgDeletes) DeleteOrgBatch(_ context.Context, now time.Time, _ int) (store.OrgDelete, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	// The waiting ones first, in order, so a run meets them all before
	// the others.
	for i, org := range f.waiting {
		if i == f.waited {
			f.waited++
			d := f.rows[org]
			d.Fails++
			d.RetryAfter = now.Add(time.Minute)
			d.WaitsForHost = true
			f.rows[org] = d
			return d, true, nil
		}
	}
	for org, d := range f.rows {
		if !d.Finished.IsZero() || d.Due.After(now) || slices.Contains(f.waiting, org) {
			continue
		}
		if d.Reason == store.OrgDeleteUninstalled && d.Started.IsZero() && f.checked[org].IsZero() {
			continue
		}
		if org == f.failing {
			if f.failed > 0 {
				continue
			}
			f.failed++
			d.Fails++
			f.rows[org] = d
			return store.OrgDelete{Org: org}, false, errors.New("batch failed")
		}
		if d.Started.IsZero() {
			d.Started = now
		}
		d.Fails = 0
		d.Done++
		if d.Done >= d.Total {
			d.Finished = now
		}
		f.rows[org] = d
		return d, true, nil
	}
	return store.OrgDelete{}, false, nil
}

func (f *fakeOrgDeletes) OrgUninstalled(_ context.Context, org, host, ownerID string, repos []string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.uninstalled = append(f.uninstalled, org+" "+host+" "+ownerID)
	f.rows[strings.ToLower(org)] = store.OrgDelete{Org: strings.ToLower(org), Reason: store.OrgDeleteUninstalled, Asked: at, Due: at.Add(store.OrgDeleteWait), Repos: repos}
	return nil
}

func (f *fakeOrgDeletes) OrgUninstallsToCheck(_ context.Context, now time.Time, limit int) ([]store.OrgDelete, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []store.OrgDelete
	for org, d := range f.rows {
		if d.Reason == store.OrgDeleteUninstalled && d.Started.IsZero() && !d.Due.After(now) && f.checked[org].IsZero() {
			out = append(out, d)
		}
	}
	// By due, then organization, at most limit, as the store's.
	slices.SortFunc(out, func(a, b store.OrgDelete) int {
		if c := a.Due.Compare(b.Due); c != 0 {
			return c
		}
		return strings.Compare(a.Org, b.Org)
	})
	return out[:min(len(out), max(limit, 1))], nil
}

func (f *fakeOrgDeletes) OrgUninstallChecked(_ context.Context, org string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checked == nil {
		f.checked = map[string]time.Time{}
	}
	f.checked[strings.ToLower(org)] = now
	return nil
}

func (f *fakeOrgDeletes) OrgInstalled(_ context.Context, org string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed = append(f.installed, org)
	d, ok := f.rows[strings.ToLower(org)]
	if ok && d.Reason == store.OrgDeleteUninstalled && d.Started.IsZero() {
		delete(f.rows, strings.ToLower(org))
		return true, nil
	}
	return false, nil
}

// orgDeleteLaunchers is a launcher store that also deletes organizations'
// data.
type orgDeleteLaunchers struct {
	*fakeLaunchers
	*fakeOrgDeletes
}

// ownerHost puts a code host in front of h that answers GitHub's
// /repos/octo/app with status and, for 200, the repository (ID 5) owned by
// octo with the account ID id. /users/ isn't asked (#2043): it fails the
// test.
func ownerHost(t *testing.T, app *Server, h *setupHost, status int, id int64) {
	t.Helper()
	ownerHostAs(t, app, h, status, "octo", id)
}

// ownerHostAs is ownerHost with the owner's login in the answer login
// (another login: the repository was transferred).
func ownerHostAs(t *testing.T, app *Server, h *setupHost, status int, login string, id int64) {
	t.Helper()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/users/") {
			t.Errorf("asked for an account by its login: %s", r.URL.Path)
		}
		if r.URL.Path != "/repos/octo/app" {
			h.serve(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if status == http.StatusOK {
			fmt.Fprintf(w, `{"id":5,"full_name":"octo/app","owner":{"login":%q,"id":%d}}`, login, id)
		} else {
			io.WriteString(w, `{"message":"no"}`)
		}
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
}

// recordRepo saves settings for octo/app with the repository ID id on
// app's code host, as Mergepace records them.
func recordRepo(t *testing.T, app *Server, id string) {
	t.Helper()
	recordRepoOn(t, app, app.GitHub.Host(), id)
}

// recordRepoOn is recordRepo on the code host host.
func recordRepoOn(t *testing.T, app *Server, host, id string) {
	t.Helper()
	if app.Settings == nil {
		app.Settings = &settings.Store{Base: app.Config}
	}
	st := settings.From("octo/app", app.Config)
	st.Host, st.RepoID = host, id
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
}

// recordOwner records an earlier, finished deletion of octo's data on
// app's code host by the account ID id.
func recordOwner(app *Server, od *fakeOrgDeletes, id string) {
	od.mu.Lock()
	defer od.mu.Unlock()
	od.rows["octo"] = store.OrgDelete{Org: "octo", Host: app.GitHub.Host(), OwnerID: id, Finished: app.Now()}
}

// ownerRequest makes requests for octo/app's Stop using page as the
// signed-in octo (account ID 1) of c.
func ownerRequest(srv string, c *http.Client) func(method, body string) *http.Request {
	u, _ := url.Parse(srv)
	return func(method, body string) *http.Request {
		r := httptest.NewRequest(method, srv+"/r/octo/app/stop", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		for _, ck := range c.Jar.Cookies(u) {
			r.AddCookie(ck)
		}
		return r
	}
}

// fakeRepoOwners is the owners' account IDs recorded when repositories
// were taken on (RepoOwnerStore), by organization in lower case.
type fakeRepoOwners struct {
	mu     sync.Mutex
	owners map[string]store.RepoOwners
	err    error
}

func (f *fakeRepoOwners) TakeOnRepoOwned(context.Context, string, int64, time.Time, bool) (bool, error) {
	return true, nil
}

func (f *fakeRepoOwners) NoteRepoOwners(context.Context, []string, int64) error { return nil }

func (f *fakeRepoOwners) FillRepoOwner(context.Context, string, string, string, int64) (int64, error) {
	return 0, nil
}

func (f *fakeRepoOwners) OwnerIDOf(_ context.Context, org string) (store.RepoOwners, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.owners[strings.ToLower(org)], f.err
}

// ownerLaunchers is a launcher store that deletes organizations' data and
// keeps the owners' account IDs recorded at take-on.
type ownerLaunchers struct {
	orgDeleteLaunchers
	*fakeRepoOwners
}

// blockingOrgDeletes holds each batch until its context ends.
type blockingOrgDeletes struct {
	*fakeOrgDeletes
	in chan struct{}
}

func (b *blockingOrgDeletes) DeleteOrgBatch(ctx context.Context, _ time.Time, _ int) (store.OrgDelete, bool, error) {
	select {
	case b.in <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return store.OrgDelete{}, false, ctx.Err()
}

// blockingLaunchers is a launcher store whose organization deletions block.
type blockingLaunchers struct {
	*fakeLaunchers
	*blockingOrgDeletes
}

// deadlineOrgDeletes notes the time each batch is given.
type deadlineOrgDeletes struct {
	*fakeOrgDeletes
	gave time.Duration
}

func (d *deadlineOrgDeletes) DeleteOrgBatch(ctx context.Context, _ time.Time, _ int) (store.OrgDelete, bool, error) {
	if at, ok := ctx.Deadline(); ok {
		d.gave = time.Until(at)
	}
	return store.OrgDelete{}, false, nil
}

// stopFailing is a launcher store whose DeleteLauncher fails for launcher
// fail, listing launchers by ID so the order of removals is known.
type stopFailing struct {
	*startsDB
	fail string
}

func (f stopFailing) RepoLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error) {
	list, err := f.startsDB.RepoLaunchers(ctx, repo)
	slices.SortFunc(list, func(a, b launcher.Launcher) int { return strings.Compare(a.ID, b.ID) })
	return list, err
}

func (f stopFailing) DeleteLauncher(ctx context.Context, repo, id string) (bool, error) {
	if id == f.fail {
		return false, errors.New("database down")
	}
	return f.startsDB.DeleteLauncher(ctx, repo, id)
}

// removedEvents are repo's launcher_removed events kept, newest first.
func removedEvents(app *Server, repo string) []events.Event {
	return slices.DeleteFunc(app.Events.KeptLonger(repo), func(e events.Event) bool { return e.Kind != events.LauncherRemoved })
}
