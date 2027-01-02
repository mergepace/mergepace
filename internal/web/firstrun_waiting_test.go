package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// The server's people database keeps the waits (installWaits).
var _ InstallWaitStore = (*store.DB)(nil)

// memWaits is InstallWaitStore in memory, as store.DB keeps it.
type memWaits struct {
	mu    sync.Mutex
	waits map[int64]store.InstallWait
}

func newMemWaits() *memWaits { return &memWaits{waits: map[int64]store.InstallWait{}} }

func (m *memWaits) SaveInstallWait(_ context.Context, w store.InstallWait) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waits[w.UserID] = w
	return nil
}

func (m *memWaits) InstallWaitOf(_ context.Context, userID int64, since time.Time) (store.InstallWait, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	w, ok := m.waits[userID]
	if !ok || w.AskedAt.Before(since) {
		return store.InstallWait{}, false, nil
	}
	return w, true, nil
}

func (m *memWaits) SetInstallWaitAccount(_ context.Context, userID int64, asked time.Time, account string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if w, ok := m.waits[userID]; ok && w.AskedAt.Equal(asked) {
		w.Account = account
		m.waits[userID] = w
	}
	return nil
}

func (m *memWaits) DropInstallWait(_ context.Context, userID int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.waits, userID)
	return nil
}

func (m *memWaits) has(userID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.waits[userID]
	return ok
}

// waitPeople is a people store that keeps waits, as store.DB does; it
// has no grants (a call for one fails the test).
type waitPeople struct {
	PeopleStore
	*memWaits
}

// waitClock is a server clock a test moves.
type waitClock struct{ ahead atomic.Int64 }

func (c *waitClock) now() time.Time      { return time.Now().Add(time.Duration(c.ahead.Load())) }
func (c *waitClock) add(d time.Duration) { c.ahead.Add(int64(d)) }

// waitApp is firstApp with waits saved in memory, the pending install
// requests answered by requests (nil: not found), and a clock to move.
func waitApp(t *testing.T, requests http.HandlerFunc) (*httptest.Server, *Server, *firstHost, *memWaits, *waitClock) {
	t.Helper()
	waits, clock := newMemWaits(), &waitClock{}
	site, s, h, _, _ := firstAppWith(t, func(s *Server) {
		s.People = waitPeople{memWaits: waits}
		s.Now = clock.now
	})
	if requests != nil {
		h.requests.Store(&requests)
	}
	return site, s, h, waits, clock
}

// requestsOf answers the pending install requests with body.
func requestsOf(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(body)) }
}

// octo's own request for acme-corp, and someone else's newer one for
// secret-co: only octo's is ever named.
const waitRequests = `[{"id":1,"account":{"login":"acme-corp"},"requester":{"id":1,"login":"octo"},"created_at":"2027-01-01T10:00:00Z"},
{"id":2,"account":{"login":"secret-co"},"requester":{"id":2,"login":"other"},"created_at":"2027-01-01T11:00:00Z"}]`

// After asking an owner, Home says so on another device, naming the
// account from the pending requests once it is read, and only the person
// who asked sees it (#1795).
func TestWaitingIsRememberedOnAnyDevice(t *testing.T) {
	t.Parallel()
	site, s, _, waits, _ := waitApp(t, requestsOf(waitRequests))
	tab, _ := signIn(t, site, "good")
	body := pageOK(t, tab, site.URL+"/installed?setup_action=request")
	wantIn(t, "the tab that asked", body, "Waiting for an organization&#39;s owner to accept Mergepace.", "Stop waiting", `action="/start/stop-waiting"`)
	if !waits.has(1) {
		t.Fatal("the wait wasn't saved with the person")
	}
	settleBackground(t, s)

	other, _ := signIn(t, site, "good") // another device, same person
	body = pageOK(t, other, site.URL+"/")
	wantIn(t, "Home on another device", body, "Waiting for an owner of acme-corp to accept Mergepace.", "Stop waiting")
	if strings.Contains(body, "secret-co") || strings.Contains(body, "Install on GitHub") {
		t.Fatalf("Home names someone else's request or offers the install again\n%s", body)
	}
	// The tab's own check takes the account from the saved wait.
	if body := pageOK(t, tab, site.URL+"/start/part?waiting=1&had="); !strings.Contains(body, "Waiting for an owner of acme-corp") {
		t.Fatalf("the check\n%s", body)
	}

	// Somebody else's wait is never shown to octo.
	waits.DropInstallWait(context.Background(), 1)
	waits.SaveInstallWait(context.Background(), store.InstallWait{UserID: 2, AskedAt: s.Now(), Account: "secret-co"})
	body = pageOK(t, other, site.URL+"/")
	if strings.Contains(body, "Waiting for an") || strings.Contains(body, "secret-co") {
		t.Fatalf("another person's wait shows\n%s", body)
	}
}

// A read of the pending requests that fails, or never answers, leaves the
// line without a name, at once.
func TestWaitingWithoutTheAccount(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var asked atomic.Int32
	site, s, _, _, _ := waitApp(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		select { // never answers while the test reads the pages
		case <-release:
		case <-r.Context().Done():
		}
		http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
	})
	c, _ := signIn(t, site, "good")
	wantIn(t, "asked", pageOK(t, c, site.URL+"/installed?setup_action=request"), "Waiting for an organization&#39;s owner to accept Mergepace.")
	wantIn(t, "Home while the read hangs", pageOK(t, c, site.URL+"/"), "Waiting for an organization&#39;s owner to accept Mergepace.")
	close(release)
	settleBackground(t, s)
	if asked.Load() == 0 {
		t.Fatal("the pending requests were never read")
	}
	wantIn(t, "Home after the read failed", pageOK(t, c, site.URL+"/"), "Waiting for an organization&#39;s owner to accept Mergepace.")
	settleBackground(t, s)
}

// "Stop waiting" ends the wait, and so do 30 days; Home offers the install
// again.
func TestWaitingStopsAndEnds(t *testing.T) {
	t.Parallel()
	site, s, _, waits, clock := waitApp(t, nil)
	c, _ := signIn(t, site, "good")
	pageOK(t, c, site.URL+"/installed?setup_action=request")
	settleBackground(t, s)
	req, _ := http.NewRequest(http.MethodPost, site.URL+stopWaitingPath, nil)
	req.Header.Set("Origin", s.Auth.PublicURL())
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/" || waits.has(1) {
		t.Fatalf("Stop waiting: %d to %q, wait kept %v", resp.StatusCode, resp.Header.Get("Location"), waits.has(1))
	}
	body := pageOK(t, c, site.URL+"/")
	if strings.Contains(body, "Waiting for an") || !strings.Contains(body, "Install on GitHub") {
		t.Fatalf("after Stop waiting\n%s", body)
	}

	pageOK(t, c, site.URL+"/installed?setup_action=request")
	settleBackground(t, s)
	clock.add(31 * 24 * time.Hour)
	if body := pageOK(t, c, site.URL+"/"); strings.Contains(body, "Waiting for an") {
		t.Fatalf("a wait older than 30 days still shows\n%s", body)
	}
}

// Once it is installed, the next visit goes on with setup, and the wait
// ends: on Home, and in the asking tab's check.
func TestWaitingGoesOnOnceInstalled(t *testing.T) {
	t.Parallel()
	site, s, h, waits, _ := waitApp(t, nil)
	h.installed.Store(true)
	// octo asked when they could see nothing; acme/app is new since.
	waits.SaveInstallWait(context.Background(), store.InstallWait{UserID: 1, AskedAt: s.Now()})
	c, _ := signIn(t, site, "good")
	resp, err := c.Get(site.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if to := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || to != "/start?repo=acme%2Fapp&step=agent&installed=1" {
		t.Fatalf("Home once installed: %d to %q", resp.StatusCode, to)
	}
	if waits.has(1) {
		t.Fatal("the wait outlived the install on Home")
	}

	waits.SaveInstallWait(context.Background(), store.InstallWait{UserID: 1, AskedAt: s.Now()})
	resp, err = c.Get(site.URL + "/start/part?waiting=1&had=")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("HX-Redirect") == "" || waits.has(1) {
		t.Fatalf("the check once installed: HX-Redirect %q, wait kept %v", resp.Header.Get("HX-Redirect"), waits.has(1))
	}
}

// Installed from New workspace, GitHub's return comes back to New
// workspace by itself.
func TestInstalledFromNewWorkspaceComesBack(t *testing.T) {
	t.Parallel()
	site, _, h, _, _ := waitApp(t, nil)
	h.installed.Store(true)
	c, _ := signIn(t, site, "good")
	resp, err := c.Get(site.URL + "/installed?setup_action=install&installation_id=7&state=" + newOrgState)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != newOrgPath {
		t.Fatalf("back: %d to %q, want %s", resp.StatusCode, resp.Header.Get("Location"), newOrgPath)
	}
}

// With no free account, New workspace puts installing first, with the
// install coming back to it; an empty workspace stays a plain link away.
func TestNewWorkspaceInstallFirst(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	o.gh("/orgs/acme/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"acme","id":50}}`)
	f.setUp = map[string]bool{fabrikamID: true}
	o.app.App = removedAppHost(t, new(atomic.Bool))
	page := mustGet(t, o, newOrgPath)
	wantIn(t, "install first", page, "First, install Mergepace on the GitHub account that holds your code.",
		`class="button primary" href="https://github.com/apps/mergepace-x/installations/new?state=new-workspace"`, "Install on GitHub",
		`href="/organizations/new?empty=1"`, "Make an empty workspace instead")
	if strings.Contains(page, `class="primary">Make workspace`) || strings.Contains(page, `name="name"`) {
		t.Fatalf("the form shows with the install first\n%s", page)
	}
	empty := mustGet(t, o, newOrgPath+"?empty=1")
	wantIn(t, "empty", empty, `name="name"`, "Make workspace", "No GitHub account of yours is free",
		`href="https://github.com/apps/mergepace-x/installations/new?state=new-workspace"`)
	if strings.Contains(empty, "First, install Mergepace") {
		t.Fatalf("the empty workspace's form still puts installing first\n%s", empty)
	}
}
