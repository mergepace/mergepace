package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// #3379: a repository's renames apply one after the other across server
// copies, by a lock in the database taken behind each copy's own
// (renameLocks). The database tests need MERGEPACE_TEST_DATABASE_URL (CI
// sets it); they skip without it.

// renamingLaunchers is the launcher store with RenameRepo, as the
// database's (store.DB.RenameRepo): launchers move by code host and ID.
type renamingLaunchers struct {
	*fakeLaunchers
	renames int
	// pauseFails makes pausing a launcher fail, the rest working.
	pauseFails bool
}

func (r *renamingLaunchers) SetLauncherPaused(ctx context.Context, repo, id string, paused bool) (bool, error) {
	r.mu.Lock()
	fails := r.pauseFails
	r.mu.Unlock()
	if fails {
		return false, ErrNoDatabase
	}
	return r.fakeLaunchers.SetLauncherPaused(ctx, repo, id, paused)
}

func (r *renamingLaunchers) RenameRepo(_ context.Context, host, id, newName string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.down {
		return 0, ErrNoDatabase
	}
	r.renames++
	var n int64
	for k, l := range r.saved {
		if l.Host == host && l.RepoID == id && l.Repo != newName {
			l.Repo = newName
			r.saved[k] = l
			n++
		}
	}
	return n, nil
}

// renameRepos is what the fake GitHub of renameServer says about
// repositories beyond their IDs: the names the app isn't installed on, and
// old names it still answers for with the repository's newer name.
type renameRepos struct {
	mu        sync.Mutex
	missing   map[string]bool
	renamedTo map[string]string
	// owners are the owners GitHub names, by the owner part of the name
	// asked for (lower case); none: the answer names no owner.
	owners map[string]github.RepoOwner
	// onRead, if set, runs as GitHub is asked for a repository, before it
	// answers.
	onRead func(ctx context.Context, repo string)
}

func (r *renameRepos) notInstalled(repo string, missing bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.missing == nil {
		r.missing = map[string]bool{}
	}
	r.missing[repo] = missing
}

func (r *renameRepos) rename(old, now string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.renamedTo == nil {
		r.renamedTo = map[string]string{}
	}
	r.renamedTo[strings.ToLower(old)] = now
}

// answer is GitHub's answer for repo: the name it says the repository has
// now, or not found.
func (r *renameRepos) answer(repo string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.missing[repo] {
		return "", false
	}
	if now := r.renamedTo[strings.ToLower(repo)]; now != "" {
		return now, true
	}
	return repo, true
}

// renameServer is a server with settings, a launcher and an access key
// saved for acme/app (ID 42), signed webhooks on, and repository IDs read
// from h; repos says which names the app isn't on, and which old names
// GitHub answers for with a newer one. Reading a repository from GitHub
// (GET /repos/{owner}/{name}) answers from h and repos; everything else
// goes to the usual fake.
func renameServer(t *testing.T) (*Server, string, *renamingLaunchers, *repoIDHost, *renameRepos, string) {
	t.Helper()
	app, u, db := launcherServer(t)
	base := strings.TrimSuffix(u, "/api/v1/launchers")
	store := &renamingLaunchers{fakeLaunchers: db}
	app.Launch.Store = store
	app.WebhookSecret = "s3cret"
	h := &repoIDHost{}
	withRepoIDs(app, h)
	repos := &renameRepos{}
	app.RepoIDs.Fetch = func(ctx context.Context, owner, name string) (string, error) {
		if _, ok := repos.answer(owner + "/" + name); !ok {
			return "", github.ErrNoRepo
		}
		return h.fetch(ctx, owner, name)
	}
	old := app.GitHub
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if r.Method != http.MethodGet || len(parts) != 3 || parts[0] != "repos" {
			req, _ := http.NewRequestWithContext(r.Context(), r.Method, old.BaseURL+r.URL.RequestURI(), r.Body)
			req.Header = r.Header.Clone()
			resp, err := old.HTTP.Do(req)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			for k, v := range resp.Header {
				w.Header()[k] = v
			}
			w.WriteHeader(resp.StatusCode)
			io.Copy(w, resp.Body)
			return
		}
		repo := parts[1] + "/" + parts[2]
		repos.mu.Lock()
		onRead := repos.onRead
		repos.mu.Unlock()
		if onRead != nil {
			onRead(r.Context(), repo)
		}
		now, ok := repos.answer(repo)
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		id, err := h.fetch(r.Context(), parts[1], parts[2])
		if err != nil {
			http.Error(w, `{"message":"unreachable"}`, http.StatusBadGateway)
			return
		}
		n, _ := strconv.ParseInt(id, 10, 64)
		repos.mu.Lock()
		owner := repos.owners[strings.ToLower(parts[1])]
		repos.mu.Unlock()
		json.NewEncoder(w).Encode(github.Repo{ID: n, FullName: now, DefaultBranch: "main", Owner: owner})
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	if app.GitHub.Host() != old.Host() {
		t.Fatalf("fake GitHub host %q, want %q", app.GitHub.Host(), old.Host())
	}
	host := app.GitHub.Host()
	saved := settings.From("acme/app", app.Settings.Base)
	saved.Host, saved.RepoID, saved.ClaimMinutes = host, "42", 45
	if err := saved.Validate(); err != nil {
		t.Fatal(err)
	}
	app.Settings.Restore([]settings.Settings{saved})
	db.saved["l1"] = launcher.Launcher{ID: "l1", Repo: "acme/app", Host: host, RepoID: "42", Kind: "pasted"}
	_, c, err := app.Tokens.MakeFor(agenttoken.Repo{Name: "acme/app", Host: host, ID: "42"}, "octo", 1, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := app.Issued.Add(c, time.Now()); err != nil {
		t.Fatal(err)
	}
	return app, base, store, h, repos, c.Nonce
}

// where says under which names acme/app's (ID 42) settings, launcher and
// key are kept now.
func where(app *Server, store *renamingLaunchers, nonce string) string {
	setName := "none"
	for _, name := range []string{"acme/app", "acme/new", "other/new"} {
		if st, ok := app.Settings.Get(name); ok && st.RepoID == "42" {
			setName = name
		}
	}
	store.mu.Lock()
	l := store.saved["l1"]
	store.mu.Unlock()
	tok, _ := app.Issued.Get(nonce)
	return setName + " " + l.Repo + " " + tok.Repo
}

// A signed repository renamed or transferred delivery moves the
// repository's settings, launchers and keys to its new name, keeping its
// ID, once GitHub confirms the new name has that ID.
func TestWebhookRepositoryRenamedMovesEverything(t *testing.T) {
	t.Parallel()

	app, base, store, h, _, nonce := renameServer(t)
	h.set("acme/new", "42")
	body := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new","default_branch":"main"},"installation":{"id":7},"changes":{"repository":{"name":{"from":"app"}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed: %d", code)
	}
	if got := where(app, store, nonce); got != "acme/new acme/new acme/new" {
		t.Fatalf("after the rename, kept under %q; want all under acme/new", got)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("the old name still has settings")
	}
	if st, own, err := app.settingsChecked(context.Background(), "acme/new"); err != nil || !own || st.ClaimMinutes != 45 {
		t.Fatalf("settings in force under the new name: %+v own=%v err=%v", st, own, err)
	}
	if tok, _ := app.Issued.Get(nonce); tok.RepoID != "42" {
		t.Fatalf("key lost its ID: %+v", tok)
	}
	if launcherPaused(store, "l1") {
		t.Fatal("a rename within the same owner paused the launcher")
	}

	// Transferred to another owner: the same.
	h.set("other/new", "42")
	body = `{"action":"transferred","repository":{"id":42,"full_name":"other/new","default_branch":"main"},"installation":{"id":7}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("transferred: %d", code)
	}
	if got := where(app, store, nonce); got != "other/new other/new other/new" {
		t.Fatalf("after the transfer, kept under %q; want all under other/new", got)
	}
	// Its launchers were set up for the old owner: paused.
	if !launcherPaused(store, "l1") {
		t.Fatal("the transfer left the launcher running")
	}
}

// A transfer pauses the repository's launchers before anything moves: a
// pause that fails leaves everything under the old name, the launcher
// untouched, and asks for a redelivery, which then moves it all, paused
// (#2304).
func TestWebhookRepositoryTransferPausesFirst(t *testing.T) {
	t.Parallel()

	app, base, store, h, _, nonce := renameServer(t)
	h.set("other/new", "42")
	store.mu.Lock()
	store.pauseFails = true
	store.mu.Unlock()
	body := `{"action":"transferred","repository":{"id":42,"full_name":"other/new","default_branch":"main"},"installation":{"id":7},"changes":{"owner":{"from":{"organization":{"login":"acme"}}},"repository":{"name":{"from":"app"}}}}`
	if code := deliverAs(t, base, "d-transfer-2304", "repository", body, sign("s3cret", body)); code != http.StatusServiceUnavailable {
		t.Fatalf("transfer with a failing pause: %d, want 503", code)
	}
	if got := where(app, store, nonce); got != "acme/app acme/app acme/app" || store.renames != 0 {
		t.Fatalf("a failing pause moved things to %q (%d database renames); want nothing moved", got, store.renames)
	}
	if launcherPaused(store, "l1") {
		t.Fatal("the launcher changed though the pause failed")
	}

	// Redelivered once pausing works: paused first, then moved.
	store.mu.Lock()
	store.pauseFails = false
	store.mu.Unlock()
	if code := deliverAs(t, base, "d-transfer-2304", "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("redelivered: %d", code)
	}
	if got := where(app, store, nonce); got != "other/new other/new other/new" || !launcherPaused(store, "l1") {
		t.Fatalf("after the redelivery: kept under %q, paused %v; want all under other/new, paused", got, launcherPaused(store, "l1"))
	}
}

// Confirming a rename stays under the 10 seconds GitHub waits for an
// answer: a GitHub that doesn't answer in time gives a delivery that can be
// redelivered, with nothing moved (#2304).
func TestWebhookRepositoryRenameWithinGitHubsWait(t *testing.T) {
	t.Parallel()
	if renameWait >= 10*time.Second {
		t.Fatalf("renameWait %v; want under GitHub's 10s", renameWait)
	}

	app, _, store, h, repos, nonce := renameServer(t)
	h.set("acme/new", "42")
	repos.mu.Lock()
	repos.onRead = func(ctx context.Context, _ string) { <-ctx.Done() } // never answers in time
	repos.mu.Unlock()
	// The caller's deadline has passed already (renameWait, run out).
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
	defer cancel()
	repo := &webhookRepo{ID: 42, FullName: "acme/new"}
	if err := app.renameRepo(ctx, app.Now(), repo, "acme/app", false, true); !errors.Is(err, errRenameUnconfirmed) {
		t.Fatalf("GitHub too slow: %v, want errRenameUnconfirmed", err)
	}
	if got := where(app, store, nonce); got != "acme/app acme/app acme/app" {
		t.Fatalf("a rename GitHub didn't confirm in time moved things to %q", got)
	}
}

// Two deliveries for one repository confirm and apply one after the
// other; the lock is gone once both are done (#2304).
func TestWebhookRepositoryRenamesOneAtATime(t *testing.T) {
	t.Parallel()

	app, base, _, h, repos, _ := renameServer(t)
	const id = "2304" // a repository of its own: no other test waits for its lock
	h.set("acme/one", id)
	h.set("acme/two", id)
	repos.rename("acme/one", "acme/two") // renamed twice: only the newer applies
	key := app.GitHub.Host() + "/" + id
	release := make(chan struct{})
	reading := make(chan string, 2)
	var mu sync.Mutex
	inside, most := 0, 0
	repos.mu.Lock()
	repos.onRead = func(ctx context.Context, repo string) {
		mu.Lock()
		inside++
		most = max(most, inside)
		mu.Unlock()
		reading <- repo
		select {
		case <-release:
		case <-ctx.Done():
		}
		mu.Lock()
		inside--
		mu.Unlock()
	}
	repos.mu.Unlock()
	send := func(name string, codes chan<- int) {
		body := fmt.Sprintf(`{"action":"renamed","repository":{"id":%s,"full_name":%q},"installation":{"id":7}}`, id, name)
		codes <- deliver(t, base, "repository", body, sign("s3cret", body))
	}
	codes := make(chan int, 2)
	go send("acme/one", codes)
	first := <-reading // the first is asking GitHub, holding the lock
	go send("acme/two", codes)
	stop := sync.OnceFunc(func() { close(release) })
	// The second waits for it; if it never does, the test fails rather
	// than hangs.
	for giveUp := time.Now().Add(5 * time.Second); renameLocks.waiting(key) < 2; runtime.Gosched() {
		if time.Now().After(giveUp) {
			stop()
			for range 2 {
				<-codes
			}
			t.Fatalf("the second delivery never waited for the first's lock (%d waiting)", renameLocks.waiting(key))
		}
	}
	select {
	case r := <-reading:
		stop()
		t.Fatalf("%s asked GitHub while %s's rename was running", r, first)
	default:
	}
	stop()
	for range 2 {
		if code := <-codes; code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
	}
	if most != 1 {
		t.Fatalf("%d renames of one repository ran at once, want 1", most)
	}
	if n := renameLocks.waiting(key); n != 0 {
		t.Fatalf("the lock is still kept for %d after both deliveries", n)
	}
	if got, err := app.RepoIDs.Current(context.Background(), "acme/two"); err != nil || got != id {
		t.Fatalf("acme/two's ID: %q %v", got, err)
	}
}

// placeDeadline is renamingOrgRepos noting how long moving the place may
// take.
type placeDeadline struct {
	renamingOrgRepos
	left atomic.Int64 // nanoseconds until MoveRepo's deadline
}

func (p *placeDeadline) MoveRepo(ctx context.Context, from, to string) error {
	if d, ok := ctx.Deadline(); ok {
		p.left.Store(int64(time.Until(d)))
	}
	return p.renamingOrgRepos.MoveRepo(ctx, from, to)
}

// #2338: moving the place gets at most renamePlaceWait of the rename's
// deadline, not moveRepo's own takeOnWait, so confirming the rename
// always keeps the rest.
func TestWebhookRepositoryRenamePlaceShare(t *testing.T) {
	t.Parallel()
	if renamePlaceWait >= takeOnWait || renameWait-renamePlaceWait < renameWait/2 {
		t.Fatalf("renamePlaceWait %v; want under takeOnWait (%v) and leaving at least half of renameWait (%v)", renamePlaceWait, takeOnWait, renameWait)
	}
	app, base, store, h, _, nonce := renameServer(t)
	place := &placeDeadline{renamingOrgRepos: renamingOrgRepos{renamingLaunchers: store, org: newOrgReposDB(10, "acme/app")}}
	app.Launch.Store = place
	h.set("acme/new", "42")
	body := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new","default_branch":"main"},"installation":{"id":7},"changes":{"repository":{"name":{"from":"app"}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed: %d", code)
	}
	if left := time.Duration(place.left.Load()); left <= 0 || left > renamePlaceWait {
		t.Fatalf("moving the place had %v; want at most renamePlaceWait (%v)", left, renamePlaceWait)
	}
	if got := where(app, store, nonce); got != "acme/new acme/new acme/new" {
		t.Fatalf("after the rename, kept under %q", got)
	}
}

// slowPlace is renamingOrgRepos whose MoveRepo (an earlier step of a
// rename) takes step on the test's clock.
type slowPlace struct {
	renamingOrgRepos
	clock *atomic.Int64 // added to the real time, in nanoseconds
	step  atomic.Int64  // nanoseconds
}

func (s *slowPlace) MoveRepo(ctx context.Context, from, to string) error {
	s.clock.Add(s.step.Load())
	return s.renamingOrgRepos.MoveRepo(ctx, from, to)
}

// renameWait counts from the delivery's arrival: what earlier steps took
// is gone from what confirming the rename may take, so the whole answer
// stays within GitHub's wait. A delivery whose earlier steps took it all
// moves nothing and can be redelivered (#2319).
func TestWebhookRepositoryRenameWaitFromArrival(t *testing.T) {
	t.Parallel()

	app, base, store, h, repos, nonce := renameServer(t)
	var clock atomic.Int64
	app.Now = func() time.Time { return time.Now().Add(time.Duration(clock.Load())) }
	slow := &slowPlace{renamingOrgRepos: renamingOrgRepos{renamingLaunchers: store, org: newOrgReposDB(10, "acme/app")}, clock: &clock}
	app.Launch.Store = slow
	var hang atomic.Bool
	repos.mu.Lock()
	repos.onRead = func(ctx context.Context, _ string) {
		if hang.Load() {
			<-ctx.Done() // Mergepace hung up
		}
	}
	repos.mu.Unlock()
	h.set("acme/new", "42")
	h.set("acme/newer", "42")
	rename := func(from, to string) int {
		body := fmt.Sprintf(`{"action":"renamed","repository":{"id":42,"full_name":"acme/%s","default_branch":"main"},"installation":{"id":7},"changes":{"repository":{"name":{"from":%q}}}}`, to, from)
		return deliver(t, base, "repository", body, sign("s3cret", body))
	}

	// Earlier steps took all but 100ms; GitHub doesn't answer: given up
	// then, not renameWait later.
	slow.step.Store(int64(renameWait - 100*time.Millisecond))
	hang.Store(true)
	start := time.Now()
	if code := rename("app", "new"); code != http.StatusServiceUnavailable {
		t.Fatalf("GitHub too slow after a slow earlier step: %d, want 503", code)
	}
	if took := time.Since(start); took >= renameWait/2 {
		t.Fatalf("answered after %v; want within what was left of renameWait (100ms)", took)
	}
	if got := where(app, store, nonce); got != "acme/app acme/app acme/app" {
		t.Fatalf("a rename out of time moved things to %q", got)
	}

	// Earlier steps took all but a second, GitHub answers: applied.
	slow.step.Store(int64(renameWait - time.Second))
	hang.Store(false)
	if code := rename("app", "new"); code != http.StatusNoContent {
		t.Fatalf("redelivered: %d", code)
	}
	if got := where(app, store, nonce); got != "acme/new acme/new acme/new" {
		t.Fatalf("after the rename, kept under %q", got)
	}

	// Earlier steps took all of renameWait: nothing moves.
	slow.step.Store(int64(renameWait))
	if code := rename("new", "newer"); code != http.StatusServiceUnavailable {
		t.Fatalf("renamed after earlier steps took all of renameWait: %d, want 503", code)
	}
	if got := where(app, store, nonce); got != "acme/new acme/new acme/new" || store.renames != 1 {
		t.Fatalf("a rename out of time moved things to %q (%d database renames); want nothing moved", got, store.renames)
	}
}

func launcherPaused(store *renamingLaunchers, id string) bool {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.saved[id].Paused
}

// A late or redelivered rename (acme/app → acme/new) after a newer one
// (acme/new → acme/newer) moves nothing back: GitHub still answers for
// acme/new with the same ID, but with the newer name.
func TestWebhookRepositoryRenamedStaleDelivery(t *testing.T) {
	t.Parallel()

	app, base, store, h, repos, nonce := renameServer(t)
	h.set("acme/new", "42")
	h.set("acme/newer", "42")
	older := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new"},"installation":{"id":7}}`
	newer := `{"action":"renamed","repository":{"id":42,"full_name":"acme/newer"},"installation":{"id":7}}`
	// Renamed twice before the first delivery arrives.
	repos.rename("acme/app", "acme/newer")
	repos.rename("acme/new", "acme/newer")
	if code := deliver(t, base, "repository", newer, sign("s3cret", newer)); code != http.StatusNoContent {
		t.Fatalf("newer: %d", code)
	}
	if code := deliver(t, base, "repository", older, sign("s3cret", older)); code != http.StatusNoContent {
		t.Fatalf("older, late: %d", code)
	}
	if _, ok := app.Settings.Get("acme/newer"); !ok {
		t.Fatal("settings not under acme/newer")
	}
	if _, ok := app.Settings.Get("acme/new"); ok {
		t.Fatal("the late delivery moved the settings back to acme/new")
	}
	store.mu.Lock()
	l := store.saved["l1"]
	store.mu.Unlock()
	tok, _ := app.Issued.Get(nonce)
	if l.Repo != "acme/newer" || tok.Repo != "acme/newer" {
		t.Fatalf("launcher under %q, key under %q; want acme/newer", l.Repo, tok.Repo)
	}
	if id, err := app.RepoIDs.Current(context.Background(), "acme/newer"); err != nil || id != "42" {
		t.Fatalf("acme/newer's ID: %q %v", id, err)
	}
}

// Settings left under the new name without an ID (made for no repository
// that has it now) are marked gone when a repository with none of its own
// is renamed there, as the database does: the next save doesn't write
// them back for the ID fill to hand them to the renamed repository.
func TestWebhookRepositoryRenamedDropsStaleSettings(t *testing.T) {
	t.Parallel()

	app, base, _, h, _, _ := renameServer(t)
	h.set("acme/app", "42") // the settings saved under acme/app are its own
	if err := app.Settings.Reset("acme/app", time.Now()); err != nil {
		t.Fatal(err)
	}
	h.set("acme/app", "")
	stale := settings.From("acme/new", app.Settings.Base)
	stale.ClaimMinutes = 15
	if err := stale.Validate(); err != nil {
		t.Fatal(err)
	}
	app.Settings.Restore([]settings.Settings{stale})
	h.set("acme/new", "42")
	body := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new"},"installation":{"id":7}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed: %d", code)
	}
	if st, ok := app.Settings.Get("acme/new"); ok && st.RepoID != settings.RepoIDGone {
		t.Fatalf("settings without an ID left under acme/new: %+v", st)
	}
	// An ID fill (as after a restart) can't hand them to the repository.
	app.Settings.FillIDs("acme/new", app.GitHub.Host(), "42")
	if st, own, err := app.settingsChecked(context.Background(), "acme/new"); own || st.ClaimMinutes == 15 {
		t.Fatalf("the renamed repository took the stale settings: %+v own=%v err=%v", st, own, err)
	}
}

// Deliveries that must not move anything: unsigned, not from an
// installation, for a repository the app isn't on, or one whose name has
// another ID now. One that can't be checked with GitHub, or saved, fails
// (so it can be redelivered) and moves nothing.
func TestWebhookRepositoryRenamedIgnoredOrRefused(t *testing.T) {
	t.Parallel()

	app, base, store, h, repos, nonce := renameServer(t)
	const before = "acme/app acme/app acme/app"
	step := 0
	payload := func(id int, installed bool) string {
		inst := ""
		if installed {
			inst = `,"installation":{"id":7}`
		}
		// Each body differs (its hook number): a body handled once is
		// "Already handled." when sent again (#1648).
		step++
		return fmt.Sprintf(`{"action":"renamed","repository":{"id":%d,"full_name":"acme/new"}%s,"hook":%d}`, id, inst, step)
	}
	send := func(id int, installed bool) int {
		body := payload(id, installed)
		return deliver(t, base, "repository", body, sign("s3cret", body))
	}
	h.set("acme/new", "42")
	// Bad signature: refused as today.
	if code := deliver(t, base, "repository", payload(42, true), sign("wrong", payload(42, true))); code != http.StatusUnauthorized {
		t.Fatalf("bad signature: %d", code)
	}
	// Not from an installation.
	if code := send(42, false); code != http.StatusNoContent {
		t.Fatalf("no installation: %d", code)
	}
	// The name has another ID on GitHub than the delivery says.
	if code := send(43, true); code != http.StatusNoContent {
		t.Fatalf("other ID: %d", code)
	}
	if got := where(app, store, nonce); got != before {
		t.Fatalf("moved to %q by an ignored delivery", got)
	}
	// The app isn't installed on the new name.
	repos.notInstalled("acme/new", true)
	if code := send(42, true); code != http.StatusNoContent {
		t.Fatalf("not installed: %d", code)
	}
	repos.notInstalled("acme/new", false)
	// Another event's action with the same words changes nothing.
	edited := `{"action":"edited","repository":{"id":42,"full_name":"acme/new"},"installation":{"id":7}}`
	if code := deliver(t, base, "repository", edited, sign("s3cret", edited)); code != http.StatusNoContent {
		t.Fatalf("edited: %d", code)
	}
	if got := where(app, store, nonce); got != before || store.renames != 0 {
		t.Fatalf("moved to %q (%d database renames) by an ignored delivery", got, store.renames)
	}
	// GitHub can't be reached: 503, nothing moves.
	h.set("acme/new", "")
	if code := send(42, true); code != http.StatusServiceUnavailable {
		t.Fatalf("GitHub unreachable: %d; want 503", code)
	}
	// The database is down: 503, nothing moves in memory either.
	h.set("acme/new", "42")
	store.mu.Lock()
	store.down = true
	store.mu.Unlock()
	if code := send(42, true); code != http.StatusServiceUnavailable {
		t.Fatalf("database down: %d; want 503", code)
	}
	if got := where(app, store, nonce); got != before {
		t.Fatalf("moved to %q by a refused delivery", got)
	}
}

// The repository page says "This repository was replaced" when something
// saved under its name (settings, a launcher or a key) belongs to another
// repository (different ID), and for no other repository.
func TestRepoPageReplacedNotice(t *testing.T) {
	t.Parallel()

	app, base, store, h, _, nonce := renameServer(t)
	page := func() string {
		resp, err := webhookClient.Get(base + "/r/acme/app")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%d\n%s", resp.StatusCode, b)
		}
		return string(b)
	}
	const (
		notice   = "This repository was replaced (different ID)"
		defaults = "The default rules apply."
		agents   = `href="/r/acme/app/agents?open=addagent">Add an agent`
		rules    = `href="/r/acme/app/merging">Open Merging`
	)
	// want checks the notice: shown, saying the default rules apply or
	// not, and linking to the one tab that fixes it.
	want := func(what string, dflt bool, link string) {
		t.Helper()
		body := page()
		if !strings.Contains(body, notice) || strings.Contains(body, defaults) != dflt || !strings.Contains(body, link) {
			t.Fatalf("%s: want the notice (default rules: %v, link %s):\n%s", what, dflt, link, body)
		}
	}
	// Its own settings, launcher and key: no notice.
	h.set("acme/app", "42")
	if strings.Contains(page(), notice) {
		t.Fatal("notice shown for the repository's own settings, launcher and key")
	}
	// The ID can't be read: no notice (nothing is used anyway).
	h.set("acme/app", "")
	if strings.Contains(page(), notice) {
		t.Fatal("notice shown while the ID can't be read")
	}
	// Another repository has the name now, and all three are the old one's:
	// the default rules apply, and connecting agents comes first.
	h.set("acme/app", "99")
	want("settings, launcher and key replaced", true, agents)
	// Launcher and key alone, no settings saved: nothing to say about the
	// rules; connecting agents is the next step. (The old repository's
	// settings are cleared while the name is still its own.)
	h.set("acme/app", "42")
	if err := app.Settings.Reset("acme/app", time.Now()); err != nil {
		t.Fatal(err)
	}
	h.set("acme/app", "99")
	want("launcher and key of the old repository", false, agents)
	// The new repository saved its own rules, and an old launcher and key
	// are left: its own rules decide, so the notice mustn't say the default
	// rules apply.
	own := settings.From("acme/app", app.Settings.Base)
	own.Host, own.RepoID, own.ClaimMinutes = app.GitHub.Host(), "99", 50
	if err := app.Settings.Set(own); err != nil {
		t.Fatal(err)
	}
	want("own settings, old launcher and key", false, agents)
	store.mu.Lock()
	delete(store.saved, "l1")
	store.mu.Unlock()
	want("own settings, old key", false, agents)
	if _, err := app.Issued.Cancel(nonce, "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(page(), notice) {
		t.Fatal("notice shown with nothing of the old repository left")
	}
	store.mu.Lock()
	store.saved["l1"] = launcher.Launcher{ID: "l1", Repo: "acme/app", Host: app.GitHub.Host(), RepoID: "42", Kind: "pasted"}
	store.mu.Unlock()
	want("own settings, old launcher", false, agents)
	// Only the settings are the old repository's: the default rules apply,
	// and the next step is on the Merging page, not Agents.
	store.mu.Lock()
	delete(store.saved, "l1")
	store.mu.Unlock()
	old := settings.From("acme/app", app.Settings.Base)
	old.Host, old.RepoID, old.ClaimMinutes = app.GitHub.Host(), "42", 45
	saveWithID(t, app, h, old)
	want("only the settings replaced", true, rules)
	// The notice is one paragraph; the page's cards may link to Agents too.
	body := page()
	i := strings.Index(body, notice)
	if i < 0 {
		t.Fatal("only the settings replaced: no notice")
	}
	if strings.Contains(body[i:i+strings.Index(body[i:], "</p>")], agents) {
		t.Fatal("only the settings replaced: the notice links to Agents")
	}
}

// A pull request event is labelled agent or person by the lists of the
// repository with its current ID; while that can't be read it gets no
// label rather than one from the server's lists.
func TestPullRequestEventLabelWhileRepoIDUnknown(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.AgentBranchPrefixes = []string{"bot/"} })
	opened := func(n int) string {
		pr := &webhookPR{Number: n}
		pr.Head.Ref = "bot/x"
		pr.Head.Repo = &github.Repo{FullName: "acme/app"}
		pr.Base.Repo = pr.Head.Repo
		app.recordEvents("pull_request", "opened", "acme/app", "main", pr, nil, nil)
		for _, e := range app.Events.Recent("acme/app", 20) {
			if e.Kind == events.PROpened && e.PR == n {
				return e.Detail
			}
		}
		t.Fatalf("#%d: no event", n)
		return ""
	}
	if d := opened(1); d != "agent bot/x" {
		t.Fatalf("ID readable: %q; want agent bot/x", d)
	}
	h.set("acme/app", "")
	if d := opened(2); d != "bot/x" {
		t.Fatalf("ID unknown: %q; want the branch alone", d)
	}
}

// renameCopy is one server copy (renameServer) taking its rename locks in
// db; reads counts its GitHub reads of a repository.
func renameCopy(t *testing.T, db *store.DB, reads *readCount) (*Server, string, *renamingLaunchers, *repoIDHost) {
	t.Helper()
	app, base, st, h, repos, _ := renameServer(t)
	app.Launch.Store = lockingLaunchers{renamingLaunchers: st, lock: db.LockRename}
	repos.mu.Lock()
	repos.onRead = func(context.Context, string) { reads.add() }
	repos.mu.Unlock()
	return app, base, st, h
}

// readCount counts GitHub reads, and the most running at once is what a
// copy's own lock and the database's let through.
type readCount struct {
	mu sync.Mutex
	n  int
}

func (r *readCount) add() {
	r.mu.Lock()
	r.n++
	r.mu.Unlock()
}

func (r *readCount) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.n
}

// lockDB is a fresh test database as sharedDB's, and a check of whether
// someone waits for an advisory lock in it.
func lockDB(t *testing.T) (*store.DB, func() bool) {
	t.Helper()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	// Advisory locks are taken beside the claims for an hour after an update
	// (the test database may be older).
	if _, err := conn.Exec(context.Background(), `UPDATE lock_both SET until = now() + interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	return db, func() bool {
		t.Helper()
		var waiting bool
		if err := conn.QueryRow(context.Background(), `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE locktype = 'advisory' AND NOT granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	}
}

// saved is how many renames st saved.
func saved(st *renamingLaunchers) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.renames
}

func renameBody(id, name string) string {
	return fmt.Sprintf(`{"action":"renamed","repository":{"id":%s,"full_name":%q},"installation":{"id":7}}`, id, name)
}

// renamesFrom is a launcher store that also takes the old name (the
// database's RenameRepoFrom) and records it.
type renamesFrom struct {
	*renamingLaunchers
	oldNames []string
}

func (r *renamesFrom) RenameRepoFrom(ctx context.Context, host, id, newName, oldName string) (int64, error) {
	r.mu.Lock()
	r.oldNames = append(r.oldNames, oldName)
	r.mu.Unlock()
	return r.renamingLaunchers.RenameRepo(ctx, host, id, newName)
}

// A rename or transfer passes the old name the delivery names to a store
// that takes it, so a repository with only history keeps it when its old
// organization is deleted (#4268); a store without it is renamed as before.
func TestWebhookRepositoryRenamePassesOldName(t *testing.T) {
	t.Parallel()
	app, base, plain, h, _, nonce := renameServer(t)
	store := &renamesFrom{renamingLaunchers: plain}
	app.Launch.Store = store
	h.set("acme/new", "42")
	body := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new","default_branch":"main"},"installation":{"id":7},"changes":{"repository":{"name":{"from":"app"}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed: %d", code)
	}
	h.set("other/new", "42")
	body = `{"action":"transferred","repository":{"id":42,"full_name":"other/new","default_branch":"main"},"installation":{"id":7},"changes":{"owner":{"from":{"organization":{"login":"acme","id":7}}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("transferred: %d", code)
	}
	store.mu.Lock()
	got := slices.Clone(store.oldNames)
	store.mu.Unlock()
	if want := []string{"acme/app", "acme/new"}; !slices.Equal(got, want) {
		t.Fatalf("old names passed: %v, want %v", got, want)
	}
	if got := where(app, plain, nonce); got != "other/new other/new other/new" {
		t.Fatalf("after the moves, kept under %q", got)
	}
}
