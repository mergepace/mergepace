package web

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
)

// orgReposDB is fakeLaunchers that also counts each organization's
// repositories against one cap (OrgRepoStore), as store.DB does.
type orgReposDB struct {
	*fakeLaunchers
	mu    sync.Mutex
	cap   int
	taken map[string]bool // lower-case owner/name -> holds a place (false: freed)
	err   error           // the repositories can't be counted
	asked int             // TakeOnRepo and CheckRepoAt calls
}

func newOrgReposDB(cap int, taken ...string) *orgReposDB {
	d := &orgReposDB{fakeLaunchers: &fakeLaunchers{}, cap: cap, taken: map[string]bool{}}
	for _, r := range taken {
		d.taken[strings.ToLower(r)] = true
	}
	return d
}

// room is nil when repo's organization has room.
func (d *orgReposDB) room(repo string) error {
	org, n := orglimits.OrgOf(repo), 0
	for r, held := range d.taken {
		if held && strings.EqualFold(orglimits.OrgOf(r), org) {
			n++
		}
	}
	if n >= d.cap {
		return &orglimits.FullError{Org: org, Kind: orglimits.Repositories, Cap: d.cap}
	}
	return nil
}

func (d *orgReposDB) TakeOnRepo(_ context.Context, repo string, _ time.Time, delivered bool) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked++
	if d.err != nil {
		return false, d.err
	}
	key := strings.ToLower(repo)
	held, known := d.taken[key]
	if held {
		return true, nil
	}
	if err := d.room(repo); err != nil || known && delivered {
		return false, err
	}
	d.taken[key] = true
	return true, nil
}

func (d *orgReposDB) CheckRepoAt(_ context.Context, repo string, _ time.Time) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked++
	if d.err != nil {
		return false, d.err
	}
	if d.taken[strings.ToLower(repo)] {
		return true, nil
	}
	return false, d.room(repo)
}

func (d *orgReposDB) FreeRepo(_ context.Context, repo string, _ time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	d.taken[strings.ToLower(repo)] = false
	return nil
}

func (d *orgReposDB) DropRepos(_ context.Context, repos []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	for _, r := range repos {
		delete(d.taken, strings.ToLower(r))
	}
	return nil
}

func (d *orgReposDB) MoveRepo(_ context.Context, from, to string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return d.err
	}
	held, ok := d.taken[strings.ToLower(from)]
	delete(d.taken, strings.ToLower(from))
	if ok && strings.EqualFold(orglimits.OrgOf(from), orglimits.OrgOf(to)) {
		d.taken[strings.ToLower(to)] = held
	}
	return nil
}

// MoveRepoOwned is MoveRepo: orgReposDB keeps no owners' account IDs.
func (d *orgReposDB) MoveRepoOwned(ctx context.Context, from, to string, _ int64) error {
	return d.MoveRepo(ctx, from, to)
}

func (d *orgReposDB) TakenRepos(_ context.Context, limit int) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	var out []string
	for r, held := range d.taken {
		if held && len(out) < limit {
			out = append(out, r)
		}
	}
	return out, nil
}

func (d *orgReposDB) has(repo string) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.taken[strings.ToLower(repo)]
}

func (d *orgReposDB) setErr(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.err, d.asked = err, 0
}

func (d *orgReposDB) askedN() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.asked
}

// fullRepos is the design's refusal for acme at a cap of 2.
const fullRepos = "acme already has 2 repositories on this server, the most it allows. Turn Mergepace off on one you no longer use, or ask whoever runs this server for more."

// #1569: an access key's call takes its repository on; at the cap a new
// one is refused with the design's words, naming only its organization;
// one already taken on keeps working, even when the repositories can't be
// counted; one that can't be counted is refused (fail closed) with what
// to do next; freeing one makes room.
func TestOrgReposCapAPI(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	db := newOrgReposDB(2, "acme/zero", "beta/full", "beta/fuller")
	app.Launch.Store = db
	now := time.Now()
	keyFor := func(repo string) string {
		tok, _, err := listed(t, app)(app.Tokens.Make(repo, "octo", now))
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}
	next := func(repo string) (int, string) {
		return call(t, "POST", srv.URL+"/api/v1/next", keyFor(repo), `{"repo":"`+repo+`","agent":"a1"}`)
	}
	if code, body := next("acme/app"); code == http.StatusForbidden || strings.Contains(body, "already has") {
		t.Fatalf("below the cap: %d %s", code, body)
	}
	if !db.has("acme/app") {
		t.Fatal("acme/app wasn't taken on")
	}
	code, body := next("acme/other")
	if code != http.StatusForbidden || !strings.Contains(body, fullRepos) || strings.Contains(body, "beta") {
		t.Fatalf("at the cap: %d %s", code, body)
	}
	if db.has("acme/other") {
		t.Fatal("a refused repository was taken on")
	}

	// Taken on: served from memory, even when counting fails.
	db.mu.Lock()
	db.err, db.asked = errors.New("database down"), 0
	db.mu.Unlock()
	if code, body := next("acme/app"); code == http.StatusForbidden || code == http.StatusServiceUnavailable {
		t.Fatalf("taken on, database down: %d %s", code, body)
	}
	if db.asked != 0 {
		t.Fatalf("asked the database %d times for a repository taken on", db.asked)
	}
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/next", strings.NewReader(`{"repo":"gamma/app","agent":"a1"}`))
	req.Header.Set("Authorization", "Bearer "+keyFor("gamma/app"))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" ||
		!strings.Contains(string(b), "to count gamma's repositories just now") || !strings.Contains(string(b), "Try again in a minute.") {
		t.Fatalf("can't be counted: %d %s", resp.StatusCode, b)
	}

	// "Stop using Mergepace" (or the app removed) frees a place.
	db.mu.Lock()
	db.err = nil
	db.mu.Unlock()
	if err := app.freeRepo(context.Background(), "acme/zero"); err != nil {
		t.Fatal(err)
	}
	if code, body := next("acme/other"); code == http.StatusForbidden {
		t.Fatalf("after one was freed: %d %s", code, body)
	}
	if !db.has("acme/other") {
		t.Fatal("acme/other wasn't taken on after one was freed")
	}
}

// #1569: without a database repositories aren't capped.
func TestOrgReposNoDatabase(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	app.Launch.Store = &fakeLaunchers{}
	if code, msg := app.takeOnRepo(context.Background(), "acme/app"); code != 0 {
		t.Fatalf("not capped without a database: %d %s", code, msg)
	}
}

// #1569: the repository's page is refused at the cap with the design's
// words; nothing is shown for it.
func TestOrgReposCapPage(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	var installed atomic.Bool
	installed.Store(true)
	app.App = removedAppHost(t, &installed)
	db := newOrgReposDB(2, "acme/zero", "acme/one")
	app.Launch.Store = db
	code, body := get(t, http.DefaultClient, srv.URL+"/r/acme/app/today")
	if code != http.StatusForbidden || !strings.Contains(html.UnescapeString(body), fullRepos) {
		t.Fatalf("at the cap: %d\n%s", code, body)
	}
	db.mu.Lock()
	db.cap = 3
	db.mu.Unlock()
	if code, body := get(t, http.DefaultClient, srv.URL+"/r/acme/app/today"); code != http.StatusOK {
		t.Fatalf("below the cap: %d\n%s", code, body)
	}
	if !db.has("acme/app") {
		t.Fatal("the page didn't take acme/app on")
	}
}

// #1569: the connector takes a repository on once the person's access is
// known, and refuses a new one at the cap with the design's words.
func TestOrgReposCapConnector(t *testing.T) {
	t.Parallel()
	_, app := connectorApp(t, "write")
	db := newOrgReposDB(2, "acme/zero", "acme/one")
	app.Launch.Store = db
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	err := app.need(octo, "acme/app", true)
	var ue *mcp.UserError
	if !errors.As(err, &ue) || ue.Msg != fullRepos {
		t.Fatalf("at the cap: %v", err)
	}
	// Naming a repository the person can't reach takes no place.
	if err := app.need(octo, "other/secret", false); err == nil || db.has("other/secret") {
		t.Fatalf("no access: %v, taken %v", err, db.has("other/secret"))
	}
	db.mu.Lock()
	db.cap = 3
	db.mu.Unlock()
	if err := app.need(octo, "acme/app", true); err != nil || !db.has("acme/app") {
		t.Fatalf("below the cap: %v, taken %v", err, db.has("acme/app"))
	}
}

// #1569: a delivery takes its repository on like any other use; one for
// a repository not taken on is refused when its organization is full
// (nothing recorded); one "Stop using Mergepace" freed isn't taken back;
// the app removed from a repository, or the repository deleted, frees its
// place.
func TestOrgReposCapWebhook(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	app.WebhookSecret = "s3cret"
	db := newOrgReposDB(2, "acme/zero", "acme/one")
	app.Launch.Store = db
	body := `{"action":"opened","repository":{"full_name":"acme/app"}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusForbidden {
		t.Fatalf("at the cap: %d", code)
	}
	if len(app.Events.Recent("acme/app", 10)) != 0 {
		t.Fatal("recorded events for a refused repository")
	}
	body = `{"action":"opened","repository":{"full_name":"beta/app"}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("another organization: %d", code)
	}
	if !db.has("beta/app") {
		t.Fatal("a delivery didn't take its repository on")
	}
	// "Stop using Mergepace": later deliveries don't take it back.
	if err := app.freeRepo(context.Background(), "beta/app"); err != nil {
		t.Fatal(err)
	}
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("after Stop using: %d", code)
	}
	if db.has("beta/app") {
		t.Fatal("a delivery took back a place Stop using freed")
	}
	body = `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/zero"}]}`
	if code := deliver(t, srv.URL, "installation_repositories", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("removed: %d", code)
	}
	if db.has("acme/zero") {
		t.Fatal("the app was removed and its place wasn't freed")
	}
	body = `{"action":"opened","repository":{"full_name":"acme/app"}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("after one was freed: %d", code)
	}
	if !db.has("acme/app") {
		t.Fatal("acme/app wasn't taken on after one was freed")
	}
	// A deleted repository takes no place and frees its own, even with
	// its organization full.
	body = `{"action":"deleted","repository":{"full_name":"acme/one"}}`
	if code := deliver(t, srv.URL, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("deleted: %d", code)
	}
	if db.has("acme/one") {
		t.Fatal("a deleted repository still holds a place")
	}
	body = `{"action":"deleted","repository":{"full_name":"acme/gone"}}`
	if code := deliver(t, srv.URL, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("deleted, never taken on: %d", code)
	}
	if db.has("acme/gone") {
		t.Fatal("a deleted repository's delivery took a place")
	}
}

// #1569: while the database can't be read, repositories already recorded
// keep working: those this copy served (past the 10 minutes it trusts
// its memory) and those it loaded when the database was up, deliveries
// for them included. A new repository, or a delivery for one, is
// refused (fail closed).
func TestOrgReposRecordedServedWhileDown(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	app.WebhookSecret = "s3cret"
	var clock atomic.Int64
	clock.Store(time.Now().UnixNano())
	app.Now = func() time.Time { return time.Unix(0, clock.Load()) }
	db := newOrgReposDB(5, "acme/zero")
	app.Launch.Store = db
	ctx := context.Background()
	if code, msg := app.takeOnRepo(ctx, "acme/app"); code != 0 {
		t.Fatalf("%d %s", code, msg)
	}
	clock.Add(int64(time.Hour))
	db.setErr(errors.New("database down"))
	for _, repo := range []string{"acme/app", "acme/zero"} {
		if code, msg := app.takeOnRepo(ctx, repo); code != 0 {
			t.Fatalf("%s, recorded, database down: %d %s", repo, code, msg)
		}
		if code, msg := app.checkOrgRepo(ctx, repo); code != 0 {
			t.Fatalf("%s, recorded, database down, check: %d %s", repo, code, msg)
		}
	}
	if db.askedN() == 0 {
		t.Fatal("past 10 minutes, the database wasn't asked again")
	}
	if code, _ := app.takeOnRepo(ctx, "acme/new"); code != http.StatusServiceUnavailable {
		t.Fatalf("new, database down: %d", code)
	}
	for _, repo := range []string{"acme/zero", "acme/app"} {
		body := `{"action":"opened","repository":{"full_name":"` + repo + `"}}`
		if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("a delivery for %s, database down: %d", repo, code)
		}
	}
	// A delivery for a repository never counted is refused (fail closed),
	// and nothing is recorded for it.
	body := `{"action":"opened","repository":{"full_name":"acme/new"}}`
	if code := deliver(t, srv.URL, "pull_request", body, sign("s3cret", body)); code != http.StatusServiceUnavailable {
		t.Fatalf("a delivery for acme/new, never counted, database down: %d", code)
	}
	if len(app.Events.Recent("acme/new", 10)) != 0 {
		t.Fatal("recorded events for a repository that couldn't be counted")
	}
	// Stop using takes it out of this copy's memory.
	db.setErr(nil)
	if err := app.freeRepo(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	db.setErr(errors.New("database down"))
	if code, _ := app.takeOnRepo(ctx, "acme/app"); code != http.StatusServiceUnavailable {
		t.Fatalf("freed, database down: %d", code)
	}
}

// renamingOrgRepos is renamingLaunchers that also counts repositories.
type renamingOrgRepos struct {
	*renamingLaunchers
	org *orgReposDB
}

func (r renamingOrgRepos) TakeOnRepo(ctx context.Context, repo string, now time.Time, delivered bool) (bool, error) {
	return r.org.TakeOnRepo(ctx, repo, now, delivered)
}
func (r renamingOrgRepos) CheckRepoAt(ctx context.Context, repo string, now time.Time) (bool, error) {
	return r.org.CheckRepoAt(ctx, repo, now)
}
func (r renamingOrgRepos) FreeRepo(ctx context.Context, repo string, now time.Time) error {
	return r.org.FreeRepo(ctx, repo, now)
}
func (r renamingOrgRepos) DropRepos(ctx context.Context, repos []string) error {
	return r.org.DropRepos(ctx, repos)
}
func (r renamingOrgRepos) MoveRepo(ctx context.Context, from, to string) error {
	return r.org.MoveRepo(ctx, from, to)
}
func (r renamingOrgRepos) MoveRepoOwned(ctx context.Context, from, to string, ownerID int64) error {
	return r.org.MoveRepoOwned(ctx, from, to, ownerID)
}
func (r renamingOrgRepos) TakenRepos(ctx context.Context, limit int) ([]string, error) {
	return r.org.TakenRepos(ctx, limit)
}

// #1569: a rename delivery names the new name, not recorded yet: at the
// cap it isn't refused, the rename is applied and the place moves with
// it, so the new name is served and the old one holds no place.
func TestOrgReposRename(t *testing.T) {
	t.Parallel()
	app, base, store, h, _, nonce := renameServer(t)
	db := newOrgReposDB(1, "acme/app")
	app.Launch.Store = renamingOrgRepos{renamingLaunchers: store, org: db}
	h.set("acme/new", "42")
	body := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new","default_branch":"main"},"installation":{"id":7},"changes":{"repository":{"name":{"from":"app"}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed at the cap: %d", code)
	}
	if got := where(app, store, nonce); got != "acme/new acme/new acme/new" {
		t.Fatalf("after the rename, kept under %q", got)
	}
	if !db.has("acme/new") || db.has("acme/app") {
		t.Fatalf("the place didn't move: %v", db.taken)
	}
	body = `{"action":"opened","repository":{"full_name":"acme/new"}}`
	if code := deliver(t, base, "pull_request", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("a delivery for the new name: %d", code)
	}
	// Transferred to another owner: the old place is freed.
	h.set("other/new", "42")
	body = `{"action":"transferred","repository":{"id":42,"full_name":"other/new","default_branch":"main"},"installation":{"id":7},"changes":{"owner":{"from":{"organization":{"login":"acme"}}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("transferred: %d", code)
	}
	if db.has("acme/new") {
		t.Fatal("the transfer left the old name holding a place")
	}
}

// oldName reads the name a rename or transfer delivery says the
// repository had.
func TestRepoChangesOldName(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ changes, now, want string }{
		{`{"repository":{"name":{"from":"app"}}}`, "acme/new", "acme/app"},
		{`{"owner":{"from":{"user":{"login":"octo"}}}}`, "acme/app", "octo/app"},
		{`{"owner":{"from":{"organization":{"login":"beta"}}}}`, "acme/app", "beta/app"},
		{`{}`, "acme/app", ""},
		{`{"repository":{"name":{"from":"bad name"}}}`, "acme/app", ""},
	} {
		var ch repoChanges
		if err := json.Unmarshal([]byte(c.changes), &ch); err != nil {
			t.Fatal(err)
		}
		if got := ch.oldName(&webhookRepo{FullName: c.now}); got != c.want {
			t.Errorf("%s on %s: %q, want %q", c.changes, c.now, got, c.want)
		}
	}
	var none *repoChanges
	if got := none.oldName(&webhookRepo{FullName: "acme/app"}); got != "" {
		t.Errorf("no changes: %q", got)
	}
}

// countingAppHost is removedAppHost (acme/app installed) counting what is
// read from it about repositories.
func countingAppHost(t *testing.T, reads *atomic.Int64) *ghapp.App {
	t.Helper()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/repos/") {
			reads.Add(1)
		}
		switch r.URL.Path {
		case "/app":
			io.WriteString(w, `{"slug":"mergepace-x"}`)
		case "/repos/acme/app/installation":
			io.WriteString(w, `{"id":5}`)
		case "/app/installations/5/access_tokens":
			io.WriteString(w, `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`)
		default:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		}
	}))
	t.Cleanup(host.Close)
	key := testAppKey(t)
	return ghapp.New(1, key, host.URL)
}

// #1569: nothing is read from the code host for a repository refused at
// the cap (its page, an access key's call); without sign-in a page takes
// a place only for a repository the app is installed on.
func TestOrgReposRefusedReadsNothing(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	var reads atomic.Int64
	app.App = countingAppHost(t, &reads)
	db := newOrgReposDB(2, "acme/zero", "acme/one")
	app.Launch.Store = db
	if code, _ := get(t, http.DefaultClient, srv.URL+"/r/acme/app/today"); code != http.StatusForbidden {
		t.Fatalf("page at the cap: %d", code)
	}
	tok, _, err := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if code, body := call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"a1"}`); code != http.StatusForbidden || !strings.Contains(body, fullRepos) {
		t.Fatalf("key at the cap: %d %s", code, body)
	}
	if n := reads.Load(); n != 0 {
		t.Fatalf("read the code host %d times for a refused repository", n)
	}
	db.mu.Lock()
	db.cap = 5
	db.mu.Unlock()
	if code, _ := get(t, http.DefaultClient, srv.URL+"/r/acme/no-such-repo"); code != http.StatusNotFound {
		t.Fatalf("not installed: %d", code)
	}
	if db.has("acme/no-such-repo") {
		t.Fatal("a repository the app isn't installed on took a place")
	}
	if code, _ := get(t, http.DefaultClient, srv.URL+"/r/acme/app/today"); code != http.StatusOK {
		t.Fatalf("installed, below the cap: %d", code)
	}
	if !db.has("acme/app") {
		t.Fatal("acme/app wasn't taken on")
	}
}

// #1569 review: in a full organization, someone without access gets the
// same answer for a repository that holds a place and one that doesn't,
// on a page with sign-in and through the connector, so a cap refusal
// never tells them which private names use Mergepace. Someone with
// access still gets the cap's words.
func TestOrgReposCapNoOracle(t *testing.T) {
	t.Parallel()
	site, _, app := signinApp(t)
	var installed atomic.Bool
	installed.Store(true)
	app.App = removedAppHost(t, &installed)
	db := newOrgReposDB(2, "acme/zero", "acme/one")
	app.Launch.Store = db
	c, _ := signIn(t, site, "good")
	page := func(repo string) (int, string) {
		code, body := get(t, c, site.URL+"/r/"+repo+"/today")
		return code, strings.ReplaceAll(html.UnescapeString(body), repo, "REPO")
	}
	recCode, recBody := page("acme/zero")
	newCode, newBody := page("acme/secret")
	if recCode != http.StatusNotFound || newCode != recCode || newBody != recBody || strings.Contains(newBody, "already has") {
		t.Fatalf("page without access: recorded %d, not recorded %d\n%s", recCode, newCode, newBody)
	}
	if code, body := page("acme/app"); code != http.StatusForbidden || !strings.Contains(body, fullRepos) {
		t.Fatalf("page with access, at the cap: %d\n%s", code, body)
	}

	// The connector: octo can only read acme/app, so taking work there
	// is refused the same way whether or not it holds a place.
	_, capp := connectorApp(t, "read")
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 1})
	answer := func(taken ...string) string {
		capp.Launch.Store = newOrgReposDB(2, taken...)
		err := capp.need(octo, "acme/app", true)
		var ue *mcp.UserError
		if !errors.As(err, &ue) {
			t.Fatalf("not a refusal: %v", err)
		}
		return ue.Msg
	}
	if rec, unrec := answer("acme/app", "acme/zero"), answer("acme/zero", "acme/one"); rec != unrec || strings.Contains(unrec, "already has") {
		t.Fatalf("connector without write access: recorded %q, not recorded %q", rec, unrec)
	}
}

// ownerMoves is orgReposDB noting each MoveRepoOwned's owner ID.
type ownerMoves struct {
	*orgReposDB
	ids []int64
}

func (o *ownerMoves) MoveRepoOwned(ctx context.Context, from, to string, ownerID int64) error {
	o.orgReposDB.mu.Lock()
	o.ids = append(o.ids, ownerID)
	o.orgReposDB.mu.Unlock()
	return o.orgReposDB.MoveRepoOwned(ctx, from, to, ownerID)
}

// #2260 item 10: MoveRepoOwned is part of OrgRepoStore, so a rename that
// names the owner's account ID always gives it to the store; without one,
// the repository moves as before.
func TestMoveRepoGivesOwnerID(t *testing.T) {
	t.Parallel()

	st := &ownerMoves{orgReposDB: newOrgReposDB(10, "acme/app", "acme/other")}
	app := &Server{}
	app.Launch.Store = st
	if err := app.moveRepo(context.Background(), "acme/app", "acme/renamed", 7); err != nil {
		t.Fatal(err)
	}
	if err := app.moveRepo(context.Background(), "acme/other", "acme/moved", 0); err != nil {
		t.Fatal(err)
	}
	if len(st.ids) != 1 || st.ids[0] != 7 {
		t.Fatalf("owner IDs given to the store: %v, want [7]", st.ids)
	}
	for _, r := range []string{"acme/renamed", "acme/moved"} {
		if !st.taken[r] {
			t.Fatalf("%s doesn't hold the place: %v", r, st.taken)
		}
	}
}

// missOwners is ownedOrgRepos whose FillRepoOwnerWhy answers fill, counting
// the calls, as store.DB does for a repository whose owner it can't record.
type missOwners struct {
	*ownedOrgRepos
	fill  store.OwnerFill
	asked int
}

func (m *missOwners) FillRepoOwnerWhy(_ context.Context, _, _, _ string, _ int64) (store.OwnerFill, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.asked++
	return m.fill, nil
}

func (m *missOwners) set(f store.OwnerFill) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fill = f
}

func (m *missOwners) askedTimes() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.asked
}

// #2006: an owner that can't be recorded is logged once per repository and
// copy, saying which cause it is, until the answer changes; the database is
// asked again only every ten minutes, not on every delivery, and at once
// for a delivery naming another owner.
func TestFillOwnerLogsMissOnce(t *testing.T) {
	t.Parallel()
	var log syncBuffer
	app, err := New(reachHost(t, func(string) bool { return true }), config.Default(), slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var clock struct {
		sync.Mutex
		now time.Time
	}
	clock.now = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { clock.Lock(); defer clock.Unlock(); return clock.now }
	later := func(d time.Duration) { clock.Lock(); clock.now = clock.now.Add(d); clock.Unlock() }
	db := &missOwners{ownedOrgRepos: newOwnedOrgRepos("acme/app"), fill: store.OwnerFill{Taken: true, Earlier: []string{"settings", "access key"}}}
	app.Launch.Store = db
	app.noteTaken("acme/app", app.Now())
	deliverNamed := func(owner string) {
		t.Helper()
		var r webhookRepo
		if err := json.Unmarshal([]byte(`{"id":12,"full_name":"acme/app","owner":{"login":"acme","id":`+owner+`}}`), &r); err != nil {
			t.Fatal(err)
		}
		fillOwner(context.Background(), app, &r)
	}
	check := func(asked int, lines ...string) {
		t.Helper()
		if n := db.askedTimes(); n != asked {
			t.Errorf("asked %d times, want %d", n, asked)
		}
		got := strings.Split(strings.TrimSpace(log.String()), "\n")
		if len(got) != len(lines) {
			t.Fatalf("logged %d lines, want %d: %s", len(got), len(lines), log.String())
		}
		for i, want := range lines {
			if !strings.Contains(got[i], want) {
				t.Errorf("line %d: %s; want %q in it", i, got[i], want)
			}
		}
	}
	const earlier = `an earlier repository with this name still has saved rows`
	for range 3 {
		deliverNamed("5")
	}
	check(1, earlier)
	if s := log.String(); !strings.Contains(s, `held_by="settings, access key"`) || !strings.Contains(s, "named=5 recorded=0") {
		t.Errorf("the line doesn't say what holds the name: %s", s)
	}
	later(9 * time.Minute)
	deliverNamed("5")
	check(1, earlier)
	later(2 * time.Minute) // asked again, the same answer: not logged again
	deliverNamed("5")
	deliverNamed("5")
	check(2, earlier)
	deliverNamed("6") // another owner named: a new question
	check(3, earlier, earlier)
	db.set(store.OwnerFill{Taken: true, OtherOwner: true})
	later(11 * time.Minute)
	deliverNamed("6")
	check(4, earlier, earlier, "names another owner than the one recorded for another repository")
	// Recorded once the answer allows it, and asked no more.
	db.set(store.OwnerFill{Owner: 6, Taken: true})
	later(11 * time.Minute)
	deliverNamed("6")
	deliverNamed("6")
	check(5, earlier, earlier, "names another owner")
	// Another owner named for it now: logged from what is recorded, with
	// no read, once.
	deliverNamed("9")
	deliverNamed("9")
	check(5, earlier, earlier, "names another owner", "another owner than the one recorded for this repository")
}

// #2006: the memory of owners not recorded is bounded: a full one drops the
// tenth asked about longest ago.
func TestNoteMissBounded(t *testing.T) {
	t.Parallel()
	var tr takenRepos
	now := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	for i := range ownerMissKept + 1 {
		tr.noteMiss(strconv.Itoa(i), ownerMiss{named: 1, again: now.Add(time.Duration(i) * time.Second)})
	}
	if n := len(tr.missed); n > ownerMissKept || n < ownerMissKept*9/10 {
		t.Fatalf("%d remembered, want at most %d", n, ownerMissKept)
	}
	if _, ok := tr.missed["0"]; ok {
		t.Error("the oldest is still remembered")
	}
	if _, ok := tr.missed[strconv.Itoa(ownerMissKept)]; !ok {
		t.Error("the newest was dropped")
	}
}
