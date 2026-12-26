package web

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/store"
)

// pressDelete posts an empty form to u from the site itself (same origin).
func pressDelete(t *testing.T, c *http.Client, site, u string) *http.Response {
	t.Helper()
	return pressDeleteFrom(t, c, site, site, u)
}

// pressDeleteFrom posts an empty form to u on site from a page of origin.
func pressDeleteFrom(t *testing.T, c *http.Client, origin, site, u string) *http.Response {
	t.Helper()
	form := url.Values{}
	if u == "/account/delete" {
		form.Set("confirm", "octo")
	}
	req, _ := http.NewRequest(http.MethodPost, site+u, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", origin)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp
}

// "Delete my account" (#1905) on two server copies sharing a database:
// octo's launchers and secrets, keys, sign-ins and notifications go, on
// both copies at once; hubot's stay; history keeps "a deleted account";
// octo is signed out, and signing in again starts afresh. Copy A's writer
// saves the events it took before the delete with the login right after
// the database's rename, and either calls Written before the delete
// renames copy A's events (#2286), or only after (#2315), so the delete
// really waits for it.
func TestDeleteMyAccount(t *testing.T) {
	t.Parallel()
	for _, afterRename := range []bool{false, true} {
		name := "written before the rename in memory"
		if afterRename {
			name = "written after the rename in memory"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testDeleteMyAccount(t, afterRename)
		})
	}
}

func testDeleteMyAccount(t *testing.T, afterRename bool) {
	db := sharedDB(t)
	ctx := context.Background()
	now := time.Now()
	srvA, appA := sharedCopy(t, db, time.Now)
	srvB, appB := sharedCopy(t, db, time.Now)
	appA.Launch.Store, appB.Launch.Store = db, db

	// octo (account 1) and hubot (account 2) each added a launcher and
	// made a key; hubot follows a pull request.
	for who, id := range map[string]int64{"octo": 1, "hubot": 2} {
		if err := db.SaveLauncher(ctx, launcher.Launcher{ID: "l-" + who, Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
			URL: "https://agents.example/" + who, Sealed: appA.Launch.Sealer.Seal("l-"+who, "whsec"), Created: now, CreatedBy: who, CreatedByID: id}); err != nil {
			t.Fatal(err)
		}
	}
	key := map[string]string{}
	for who, id := range map[string]int64{"octo": 1, "hubot": 2} {
		tok, c, err := appA.Tokens.MakeBy("acme/app", who, id, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := appA.Issued.Add(c, now); err != nil {
			t.Fatal(err)
		}
		key[who] = tok
	}
	if err := db.AddFollow(ctx, notify.Follow{Person: 2, Login: "hubot", Repo: "acme/app", PR: 7, Since: now, Ends: now.Add(time.Hour)}, now); err != nil {
		t.Fatal(err)
	}

	// octo built #77's pull request through their key under a bare agent
	// name: the claim's key login is the only place their login shows.
	if err := db.AddEvents(ctx, []events.Event{{At: now, Repo: "acme/app", Kind: events.ClaimGranted, Task: "#77",
		Agent: "builder-1", MakerID: 1, Maker: "octo"}}, now); err != nil {
		t.Fatal(err)
	}

	c, _ := signIn(t, srvA, "good")
	if st, page := get(t, c, srvA.URL+"/notifications"); st != http.StatusOK || !strings.Contains(page, `href="/account">Account</a>`) {
		t.Fatalf("account menu: %d, want a link to the account page named Account, as its heading (#3216)", st)
	}
	st, page := get(t, c, srvA.URL+"/settings?open=delme")
	if st != http.StatusOK || !strings.Contains(page, "<strong>octo</strong>") || !strings.Contains(page, `href="/account/digest"`) || !strings.Contains(page, `action="/account/delete"`) ||
		!strings.Contains(page, "The connections you added and their secrets") {
		t.Fatalf("account page: %d\n%s", st, page)
	}

	// Another site can't press it for octo: refused, nothing deleted.
	if resp := pressDeleteFrom(t, c, "https://evil.example", srvA.URL, "/account/delete"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("delete from another site: %d, want 403", resp.StatusCode)
	}
	if _, err := appA.Issued.Check(appA.Tokens, key["octo"], time.Now()); err != nil {
		t.Fatalf("octo's key after a refused delete: %v", err)
	}
	if left, err := db.RepoLaunchers(ctx, "acme/app"); err != nil || len(left) != 2 {
		t.Fatalf("launchers after a refused delete: %d %v", len(left), err)
	}
	if st, _ := get(t, c, srvA.URL+"/settings?open=signin"); st != http.StatusOK {
		t.Fatalf("still signed in after a refused delete: %d", st)
	}

	// octo acted on pages served by copy A: paused everything (written to
	// the database), then paused an agent through their key, an event
	// copy A's writer takes, with the login, with the launcher removals,
	// and saves right after the database's rename. Both copies read the
	// database's events, as cmd/mergepace sets them up.
	appA.Events.UseBackend(db.Events())
	appB.Events.UseBackend(db.Events())
	appA.Events.Add(events.Event{Repo: "acme/app", Kind: events.PausedEverything, Agent: "octo", Detail: "until a person resumes"})
	written, mark := appA.Events.Pending()
	if err := db.AddEvents(ctx, written, now); err != nil {
		t.Fatal(err)
	}
	appA.Events.Written(mark)
	appA.Events.Add(events.Event{Repo: "acme/app", Kind: events.AgentPaused, Agent: "octo (access key)", Detail: "octo/b"})
	pressed := make(chan struct{})
	writer := &lateWriter{DB: db, write: func() error { // copy A's writer, slow
		late, lateMark := appA.Events.Pending() // the key pause and the launcher removals, with the login
		save := func() error {
			if err := db.AddEvents(ctx, late, now); err != nil {
				return err
			}
			appA.Events.Written(lateMark)
			return nil
		}
		if !afterRename {
			return save()
		}
		// Saved once the delete renamed copy A's events, which waits.
		go func() {
			for !renamedPending(appA.Events) {
				select {
				case <-pressed: // the delete gave up: the test fails below
					return
				default:
					runtime.Gosched()
				}
			}
			if err := save(); err != nil {
				t.Error(err)
			}
		}()
		return nil
	}}
	appA.SignIns = func() SignInStore { return writer }

	// octo's key and octo's own connector session each hold a claim, and
	// so does hubot's key: deleting octo's account gives back octo's two and
	// keeps hubot's (#3065).
	octoKey, _ := appA.Issued.Get(mustCheck(t, appA, key["octo"]).Nonce)
	hubotKey, _ := appA.Issued.Get(mustCheck(t, appA, key["hubot"]).Nonce)
	grant := func(agent, holder, file string) lease.Lease {
		l, err := appA.Router.Leases.GrantBy("acme/app", agent, holder, "#"+file, []string{file}, time.Hour, now)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	grant("octo/b1", "token:"+octoKey.Nonce, "a.go")
	grant("octo/b2", lease.AccountHolder(1), "b.go")
	grant("hubot/b1", "token:"+hubotKey.Nonce, "c.go")

	resp := pressDelete(t, c, srvA.URL, "/account/delete")
	close(pressed)
	if writer.err != nil {
		t.Fatal(writer.err)
	}
	if writer.calls < 2 {
		t.Errorf("delete renamed the database's events %d times, want again once the late event was written", writer.calls)
	}
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != accountDeletedPath+"?claims=2" {
		t.Fatalf("delete: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if st, page := get(t, c, srvA.URL+accountDeletedPath+"?claims=2"); st != http.StatusOK || !strings.Contains(page, "Your account is deleted") ||
		!strings.Contains(page, "2 tasks you held were given back") {
		t.Fatalf("deleted page: %d, want it to say 2 tasks were given back", st)
	}
	heldAfter, err := appA.Router.Leases.ReadActive("acme/app", time.Now())
	if err != nil || len(heldAfter) != 1 || heldAfter[0].Agent != "hubot/b1" {
		t.Fatalf("claims after the delete: %+v %v, want only hubot's", heldAfter, err)
	}

	// Signed out, on both copies.
	if st, _ := get(t, c, srvA.URL+"/settings?open=signin"); st != http.StatusFound {
		t.Errorf("after delete on A: %d, want sent to sign in", st)
	}
	if st, _ := get(t, carry(t, c, srvA, srvB), srvB.URL+"/account"); st != http.StatusFound {
		t.Errorf("after delete on B: %d, want sent to sign in", st)
	}

	// octo's key is refused at once everywhere; hubot's works.
	for name, app := range map[string]*Server{"A": appA, "B": appB} {
		if _, err := app.Issued.Check(app.Tokens, key["octo"], time.Now()); !errors.Is(err, agenttoken.ErrCancelled) {
			t.Errorf("octo's key on %s: %v, want cancelled", name, err)
		}
		if _, err := app.Issued.Check(app.Tokens, key["hubot"], time.Now()); err != nil {
			t.Errorf("hubot's key on %s: %v", name, err)
		}
	}

	// octo's launcher and secret are gone; hubot's stays.
	left, err := db.RepoLaunchers(ctx, "acme/app")
	if err != nil || len(left) != 1 || left[0].ID != "l-hubot" || len(left[0].Sealed) == 0 {
		t.Errorf("launchers left: %+v %v", left, err)
	}
	if f, err := db.Follows(ctx, 2, time.Now()); err != nil || len(f) != 1 {
		t.Errorf("hubot's follows: %d %v", len(f), err)
	}

	// History keeps what happened, with "a deleted account", each event
	// once: on copy A (which held them in memory), on copy B and in the
	// database.
	rest, restMark := appA.Events.Pending() // copy A's writer, next time
	if err := db.AddEvents(ctx, rest, time.Now()); err != nil {
		t.Fatal(err)
	}
	appA.Events.Written(restMark)
	appB.Events.SharedKnown("acme/app")
	dbRecent, err := db.Events().Recent(ctx, "acme/app", 50, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for where, list := range map[string][]events.Event{
		"A": appA.Events.Recent("acme/app", 50), "A kept longer": appA.Events.KeptLonger("acme/app"),
		"B": appB.Events.Recent("acme/app", 50), "database": dbRecent,
	} {
		seen := map[string]int{}
		for _, e := range list {
			if strings.Contains(e.Agent, "octo") && e.Kind != events.ClaimGranted {
				t.Errorf("%s: an event still names octo: %+v", where, e)
			}
			seen[e.Kind+" "+e.Agent]++
			if e.Kind == events.LauncherRemoved && e.Launcher != "l-octo" { // #2182
				t.Errorf("%s: launcher_removed names launcher %q, want l-octo", where, e.Launcher)
			}
		}
		if where != "A kept longer" && seen["launcher_removed "+store.DeletedAccount] == 0 {
			t.Errorf("%s: no launcher_removed event by a deleted account", where)
		}
		if n := seen[events.PausedEverything+" "+store.DeletedAccount]; n != 1 {
			t.Errorf("%s: octo's pause shows %d times as a deleted account, want once", where, n)
		}
		if n := seen[events.AgentPaused+" "+store.DeletedAccount+" (access key)"]; n != 1 {
			t.Errorf("%s: octo's agent pause shows %d times as a deleted account, want once", where, n)
		}
	}

	// The merge rules still tell octo from another reviewer: a connector
	// approval as octo on the pull request octo built counts as the
	// builder's, read from the saved claims alone (copy B never saw it).
	appB.TaskClaims = func(ctx context.Context, repo string, tasks []string) ([]events.Event, error) {
		return db.TaskClaims(ctx, repo, tasks, 100)
	}
	appB.Events.UseClaims(db)
	var pd github.PullDetail
	pd.User.ID, pd.User.Login, pd.Body = 2, "hubot", "Fixes #77"
	b, err := appB.prBuildersOf(ctx, "acme/app", builtFrom{pd: pd, files: []string{"web/app.go"}})
	if err != nil {
		t.Fatal(err)
	}
	if who, own := b.approval(approvals.Approval{Agent: "octo/rev"}); !own || who != "octo" {
		t.Errorf("octo's approval after deleting: builder %v (%q), want counted as the builder's", own, who)
	}

	// Signing in again starts a new account.
	c, _ = signIn(t, srvA, "good")
	if st, page := get(t, c, srvA.URL+"/settings?open=delme"); st != http.StatusOK || !strings.Contains(page, "<strong>octo</strong>") {
		t.Fatalf("signed in again: %d", st)
	}
}

// Launchers saved before Mergepace kept who added them by account ID
// (#1929) count as the person's only while GitHub says their login is
// still their account: while it can't say, deleting asks to try again and
// deletes nothing; while the login is another account's, the confirmation
// names them ("remove them on Setup") and deleting leaves them; once it's
// theirs, they go.
func TestDeleteMyAccountOldLaunchers(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	ctx := context.Background()
	now := time.Now()
	srv, app := sharedCopy(t, db, time.Now)
	app.Launch.Store = db
	host, gh := newAccountsHost(t)
	app.GitHub = gh // sign-in keeps its own fake
	saveIn := func(repo, host, id string, byID int64) {
		t.Helper()
		if err := db.SaveLauncher(ctx, launcher.Launcher{ID: id, Repo: repo, Kind: "webhook", Role: launcher.RoleBuilder,
			URL: "https://" + host + "/" + id, Sealed: app.Launch.Sealer.Seal(id, "whsec"), Created: now, CreatedBy: "octo", CreatedByID: byID}); err != nil {
			t.Fatal(err)
		}
	}
	save := func(id string, byID int64) { saveIn("acme/app", "agents.example", id, byID) }
	save("l-new", 1) // octo's, by account
	save("l-old", 0) // under the login octo, before IDs were kept
	// Under the login octo too, in a private repository octo can't open
	// (GitHub answers 404): maybe an earlier holder's, so never named
	// (#1977).
	saveIn("acme/secret", "hidden.example", "l-hidden", 0)
	left := func() []string {
		t.Helper()
		list, err := db.RepoLaunchers(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, l := range list {
			ids = append(ids, l.ID)
		}
		slices.Sort(ids)
		return ids
	}
	const unsure = "remove them on the Agents page first"

	// GitHub can't be read: nothing is deleted, and pressing again is
	// the next step.
	c, _ := signIn(t, srv, "good")
	host.set("octo", 0, true)
	if resp := pressDelete(t, c, srv.URL, "/account/delete"); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("GitHub down, delete: %d, want 503", resp.StatusCode)
	}
	if got := left(); !slices.Equal(got, []string{"l-new", "l-old"}) {
		t.Errorf("GitHub down, launchers left: %v", got)
	}

	// The login octo is account 3's now: the old launcher is named on
	// the confirmation and stays; octo's own goes.
	host.set("octo", 3, false)
	st, page := get(t, c, srv.URL+"/settings?open=delme")
	if st != http.StatusOK || !strings.Contains(page, unsure) || !strings.Contains(page, `href="/r/acme/app/agents"`) || !strings.Contains(page, "agents.example") || strings.Contains(page, "l-old") ||
		strings.Contains(page, "l-new") || !strings.Contains(page, "1 more in a repository you can't open") {
		t.Fatalf("account page, login taken: %d\n%s", st, page)
	}
	for _, private := range []string{"acme/secret", "hidden.example", "l-hidden"} {
		if strings.Contains(page, private) {
			t.Errorf("account page names %q, in a repository octo can't open", private)
		}
	}
	if resp := pressDelete(t, c, srv.URL, "/account/delete"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete, login taken: %d", resp.StatusCode)
	}
	if got := left(); !slices.Equal(got, []string{"l-old"}) {
		t.Errorf("login taken, launchers left: %v, want only the old one", got)
	}

	// octo signs in again and the login is theirs: nothing is named, and
	// the old launcher goes.
	host.set("octo", 1, false)
	c, _ = signIn(t, srv, "good")
	if st, page := get(t, c, srv.URL+"/settings?open=delme"); st != http.StatusOK || strings.Contains(page, unsure) {
		t.Fatalf("account page, login theirs: %d\n%s", st, page)
	}
	if resp := pressDelete(t, c, srv.URL, "/account/delete"); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete, login theirs: %d", resp.StatusCode)
	}
	if got := left(); len(got) != 0 {
		t.Errorf("login theirs, launchers left: %v", got)
	}
}

// failDeleteAccount is the database with DeleteAccount failing.
type failDeleteAccount struct{ *store.DB }

// postDelete presses Delete my account on site and returns the page.
func postDelete(t *testing.T, c *http.Client, site string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, site+"/account/delete", strings.NewReader(url.Values{"confirm": {"octo"}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A delete that fails partway shows the page again with the launchers it
// leaves still listed (#1978): pressing again is the next step, and the
// person still sees which to remove on Setup.
func TestDeleteMyAccountFailedKeepsList(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	ctx := context.Background()
	srv, app := sharedCopy(t, db, time.Now)
	app.Launch.Store = db
	app.SignIns = func() SignInStore { return failDeleteAccount{db} }
	host, gh := newAccountsHost(t)
	app.GitHub = gh
	host.set("octo", 3, false) // the login octo is someone else's now
	if err := db.SaveLauncher(ctx, launcher.Launcher{ID: "l-old", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		URL: "https://agents.example/l-old", Sealed: app.Launch.Sealer.Seal("l-old", "whsec"), Created: time.Now(), CreatedBy: "octo"}); err != nil {
		t.Fatal(err)
	}
	c, _ := signIn(t, srv, "good")
	before := host.reads.Load()
	st, page := postDelete(t, c, srv.URL)
	if st != http.StatusServiceUnavailable || !strings.Contains(page, "couldn&#39;t delete your sign-ins") ||
		!strings.Contains(page, "remove them on the Agents page first") || !strings.Contains(page, `href="/r/acme/app/agents"`) {
		t.Fatalf("failed delete: %d, want 503 with the launcher listed\n%s", st, page)
	}
	// The list shown again comes from what the press read (#1994): the
	// login's account is read once, not again for the page.
	if n := host.reads.Load() - before; n != 1 {
		t.Errorf("the login's account was read %d times, want 1", n)
	}
}

// failOldLaunchersOnce is a database whose first read of the launchers
// saved by login, after armed is set, fails.
type failOldLaunchersOnce struct {
	*store.DB
	armed *atomic.Bool
}

// When step 1 can't read the launchers saved by login, the page shown
// again still lists them, as it did before the press (#2062), with the
// "couldn't remove your connections" message.
func TestDeleteMyAccountLaunchersUnreadKeepsList(t *testing.T) {
	t.Parallel()

	db := sharedDB(t)
	ctx := context.Background()
	srv, app := sharedCopy(t, db, time.Now)
	app.Launch.Store = db
	armed := new(atomic.Bool)
	app.SignIns = func() SignInStore { return failOldLaunchersOnce{db, armed} }
	host, gh := newAccountsHost(t)
	app.GitHub = gh
	host.set("octo", 3, false) // the login octo is someone else's now
	if err := db.SaveLauncher(ctx, launcher.Launcher{ID: "l-old", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder,
		URL: "https://agents.example/l-old", Sealed: app.Launch.Sealer.Seal("l-old", "whsec"), Created: time.Now(), CreatedBy: "octo"}); err != nil {
		t.Fatal(err)
	}
	c, _ := signIn(t, srv, "good")
	armed.Store(true)
	st, page := postDelete(t, c, srv.URL)
	if st != http.StatusServiceUnavailable || !strings.Contains(page, "couldn&#39;t remove your connections just now") ||
		!strings.Contains(page, "remove them on the Agents page first") || !strings.Contains(page, `href="/r/acme/app/agents"`) {
		t.Fatalf("failed delete: %d, want 503 with the launcher listed\n%s", st, page)
	}
}

// lateWriter is the database with copy A's writer taking the events not
// written yet right after DeleteAccount's first rename, then saving them
// with the login (#2286, #2315).
type lateWriter struct {
	*store.DB
	write func() error
	calls int
	err   error
}

// noEvents is a database holding no events, so the log waits for writes.
type noEvents struct{}

// renameStore counts DeleteAccount's calls, failing the first fail.
type renameStore struct {
	AccountStore
	calls, fail int
}

// When the database's second rename can't be done while deleting (this
// copy's events aren't written in time, or the rename fails), it is
// retried in the background after each of accountRenameRetries' waits,
// at most that many times, then only logged (#2315). The waits are fake.
func TestDeleteAccountRenameLater(t *testing.T) {
	t.Parallel()
	a := store.Account{ID: 1, Login: "octo"}
	newServer := func() *Server {
		s := &Server{Events: &events.Log{}, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		s.Events.UseBackend(noEvents{})
		return s
	}
	var waits []time.Duration
	fakeAfter := func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		c := make(chan time.Time, 1)
		c <- time.Time{}
		return c
	}

	// Not written in time at first: the retry after the writer saved
	// them renames the database's events.
	s := newServer()
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.AgentPaused, Agent: "octo (access key)"})
	mark := s.Events.RenameAgent(store.PageEventKinds(), a.Login, store.DeletedAccount)
	db := &renameStore{}
	ctx := context.Background()
	if err := s.renameWritten(ctx, db, a, mark, 0); !errors.Is(err, errNotWritten) || db.calls != 0 {
		t.Fatalf("nothing written: %v, %d renames", err, db.calls)
	}
	tries := 0
	written := func(d time.Duration) <-chan time.Time {
		if tries++; tries == 2 {
			_, m := s.Events.Pending() // the writer saves them now
			s.Events.Written(m)
		}
		return fakeAfter(d)
	}
	if !s.renameLater(ctx, db, a, mark, 0, written) || db.calls != 1 || tries != 2 {
		t.Errorf("retry once written: done after %d tries, %d renames, want 2 tries and 1 rename", tries, db.calls)
	}

	// The rename fails every time: tried once per wait, then given up.
	waits = nil
	db = &renameStore{fail: 99}
	if s.renameLater(ctx, db, a, mark, 0, fakeAfter) || db.calls != len(accountRenameRetries) || !slices.Equal(waits, accountRenameRetries) {
		t.Errorf("failing database: %d renames after waits %v, want %d after %v", db.calls, waits, len(accountRenameRetries), accountRenameRetries)
	}

	// Stopped (the server shutting down): no more tries.
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	db = &renameStore{}
	never := func(time.Duration) <-chan time.Time { return nil }
	if s.renameLater(stopped, db, a, mark, 0, never) || db.calls != 0 {
		t.Errorf("stopped: %d renames", db.calls)
	}
	// The background deadline leaves room for every wait and try, and
	// with the request's own first wait it ends inside events' 5 minutes.
	var all time.Duration
	for _, d := range accountRenameRetries {
		all += d + accountWriteWait
	}
	if all >= accountRenameLimit || accountWriteWait+accountRenameLimit >= 5*time.Minute {
		t.Errorf("retries take up to %v; accountRenameLimit %v must be above it, and with the request's wait %v below events' 5 minutes", all, accountRenameLimit, accountWriteWait)
	}
}

// fakeAccounts is an AccountStore that deletes nothing and counts the
// deletes it was asked for (it is also the launcher store the account page
// looks for it in; no launcher method is called here).
type fakeAccounts struct {
	LauncherStore
	deletes atomic.Int32
}

// Delete my account needs the account name typed (#2933): without it, or
// with another name, nothing is deleted and the page says what to type.
func TestDeleteMyAccountNeedsTheName(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	fake := &fakeAccounts{}
	app.Launch.Store = fake
	c, _ := signIn(t, site, "good")
	if st, page := get(t, c, site.URL+"/settings?open=delme"); st != http.StatusOK || !strings.Contains(page, `name="confirm"`) {
		t.Fatalf("account page: %d, want the name field\n%s", st, page)
	} else if strings.Contains(page, `pattern=`) {
		// The server takes the name in any case (below); a browser
		// pattern is case-sensitive and would refuse " OCTO " first.
		t.Errorf("the name field has a browser pattern the server doesn't use\n%s", page)
	}
	for name, form := range map[string]url.Values{
		"missing": {},
		"empty":   {"confirm": {" "}},
		"wrong":   {"confirm": {"hubot"}},
	} {
		req, _ := http.NewRequest(http.MethodPost, site.URL+"/account/delete", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", site.URL)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(b), "Type octo to delete your account.") {
			t.Errorf("%s name: %d, want 400 saying to type octo\n%s", name, resp.StatusCode, b)
		}
	}
	if n := fake.deletes.Load(); n != 0 {
		t.Fatalf("%d deletes after a wrong or missing name, want none", n)
	}
	// The right name, in any case and with spaces around, deletes.
	req, _ := http.NewRequest(http.MethodPost, site.URL+"/account/delete", strings.NewReader(url.Values{"confirm": {" OCTO "}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", site.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || fake.deletes.Load() == 0 {
		t.Errorf("right name: %d with %d deletes, want 303 and a delete", resp.StatusCode, fake.deletes.Load())
	}
}

// #2984: Delete my account answers a press with its panel only. A wrong name
// is said in it (200, nothing deleted); the right one sends the browser to the
// page that says it's done (HX-Redirect). The form keeps method and action for
// use without script, where a wrong name shows Settings with the panel open.
func TestDeleteMyAccountAnswersInItsPanel(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	fake := &fakeAccounts{}
	app.Launch.Store = fake
	c, _ := signIn(t, site, "good")
	_, page := get(t, c, site.URL+"/settings?open=delme")
	for _, want := range []string{`method="post" action="/account/delete"`, `hx-post="/account/delete"`, `hx-target="#panel"`, "Type octo to delete it"} {
		if !strings.Contains(panelOf(page), want) {
			t.Fatalf("the panel lacks %q\n%s", want, page)
		}
	}
	form := url.Values{"confirm": {"hubot"}, panelField: {"/settings/panel/delme"}}
	code, _, b := panelHX(t, c, site.URL, http.MethodPost, "/account/delete", form)
	if code != http.StatusOK || strings.Contains(b, "<html") || !strings.Contains(b, `data-panel="delme"`) || !strings.Contains(b, "Type octo to go on.") {
		t.Fatalf("wrong name: %d\n%s", code, b)
	}
	if code, b := postPage(t, c, site.URL, "/account/delete", form); code != http.StatusBadRequest || !strings.Contains(b, "Type octo to delete your account.") || !strings.Contains(b, "This deletes, for good:") {
		t.Fatalf("wrong name without script: %d\n%s", code, b)
	}
	if n := fake.deletes.Load(); n != 0 {
		t.Fatalf("%d deletes after a wrong name", n)
	}
	form.Set("confirm", "octo")
	code, h, _ := panelHX(t, c, site.URL, http.MethodPost, "/account/delete", form)
	if code != http.StatusOK || h.Get("HX-Redirect") != accountDeletedPath || fake.deletes.Load() == 0 {
		t.Fatalf("right name: %d, HX-Redirect %q, %d deletes", code, h.Get("HX-Redirect"), fake.deletes.Load())
	}
}

// mustCheck opens a key's claims.
func mustCheck(t *testing.T, app *Server, key string) agenttoken.Claims {
	t.Helper()
	c, err := app.Tokens.Check(key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Delete my account, both what it asks before and the page after, says it
// in plain words: no internal names (ui design, "Layout (amendment,
// 2026-11-20)", Words and pattern 7; #3182).
func TestAccountDeletePlainWords(t *testing.T) {
	t.Parallel()

	_, app, _ := mergeSite(t)
	for name, v := range map[string]*accountView{
		"confirm": {Login: "octo", CanDelete: true, UnsureUnchecked: true, UnsureMore: 3},
		"hidden":  {Login: "octo", CanDelete: true, UnsureHidden: 2},
		"deleted": {Deleted: true, Released: 2},
	} {
		w := httptest.NewRecorder()
		if v.Deleted {
			app.renderAccount(w, httptest.NewRequest(http.MethodGet, "/account", nil), v)
		} else {
			body, err := app.partial("account", "deletegoes", v) // what its panel lists
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.WriteString(w, string(body))
		}
		page := w.Body.String()
		for _, bad := range []string{"launcher", "start key", "claim", "called in", "mergepace login"} {
			if strings.Contains(strings.ToLower(page), bad) {
				t.Errorf("%s: says %q\n%s", name, bad, page)
			}
		}
		want := map[string][]string{
			"confirm": {"computers where you signed in from the command line",
				"The access keys you made, including the ones your connections use.",
				"The connections you added and their secrets.",
				"in the tasks held by agents that used your keys",
				"the agent runs that signed in through your connector"},
			"hidden":  {"2 connections in repositories you can't open"},
			"deleted": {"2 tasks you held were given back", "in the tasks held by agents that used your keys", "the agent runs that signed in through your connector"},
		}[name]
		for _, w := range want {
			if !strings.Contains(page, w) {
				t.Errorf("%s: want %q\n%s", name, w, page)
			}
		}
	}
}

// #4944: deleting octo's account removes the builder octo added, which
// ran on the account hubot's reviewer runs as: the confirmation lists the
// "Looser:" line first (no new step), the removal says the reviewer's
// approvals now count, and Today › Needs you shows it. When octo's
// connection keeps nobody's approvals from counting, nothing is listed,
// recorded or shown.
func TestDeleteMyAccountLooser(t *testing.T) {
	t.Parallel()
	for _, octoBuilds := range []bool{true, false} {
		t.Run(fmt.Sprintf("octo builds %v", octoBuilds), func(t *testing.T) {
			t.Parallel()
			db := sharedDB(t)
			ctx := context.Background()
			srv, app := sharedCopy(t, db, time.Now)
			app.Launch.Store = db
			octoRole, hubotRole := launcher.RoleBuilder, launcher.RoleReviewer
			if !octoBuilds {
				octoRole, hubotRole = hubotRole, octoRole
			}
			for who, l := range map[string]launcher.Launcher{
				"octo":  {ID: "l-octo", Role: octoRole, CreatedByID: 1},
				"hubot": {ID: "l-hubot", Role: hubotRole, CreatedByID: 2},
			} {
				l.Repo, l.Kind, l.URL, l.RunsAs, l.CreatedBy, l.Created = "acme/app", "webhook", "https://agents.example/"+who, "mallory", who, time.Now()
				l.Sealed = app.Launch.Sealer.Seal(l.ID, "whsec")
				if err := db.SaveLauncher(ctx, l); err != nil {
					t.Fatal(err)
				}
			}
			const line = `In acme/app: Reviewer approvals from "Reviewer · standard" now count as another reviewer: it runs as mallory.`
			c, _ := signIn(t, srv, "good")
			st, page := get(t, c, srv.URL+"/settings?open=delme")
			page = html.UnescapeString(page)
			if st != http.StatusOK || strings.Contains(page, "Looser:") != octoBuilds || strings.Contains(page, line) != octoBuilds {
				t.Fatalf("account page: %d, want Looser: %v\n%s", st, octoBuilds, page)
			}
			if strings.Count(page, `name="confirm"`) != 1 {
				t.Errorf("the confirmation asks more than the account name:\n%s", page)
			}
			if resp := pressDelete(t, c, srv.URL, "/account/delete"); resp.StatusCode != http.StatusSeeOther {
				t.Fatalf("delete: %d", resp.StatusCode)
			}
			ev := removedEvents(app, "acme/app")
			if len(ev) != 1 || ev[0].Launcher != "l-octo" || strings.HasSuffix(ev[0].Detail, rolesCountsOther) != octoBuilds {
				t.Fatalf("events: %+v", ev)
			}
			item := app.runsAsNeedFor("acme/app")
			if want := "the reviewer's approvals of its pull requests now count"; (item != nil) != octoBuilds || octoBuilds && !strings.Contains(item.Text, want) {
				t.Fatalf("Needs you: %+v", item)
			}
		})
	}
}

// accountReposDown is an AccountStore that can't read the person's
// repositories' launchers.
type accountReposDown struct{ *store.DB }

// #4944, fail closed: when what deleting makes looser can't be read, the
// confirmation says so and what to do, and each builder removed counts as
// making approvals count.
func TestDeleteLooserUnread(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	_, app := sharedCopy(t, db, time.Now)
	a := store.Account{ID: 1, Login: "octo"}
	got := app.deleteLooser(context.Background(), accountReposDown{db}, a, false)
	if got == nil || !slices.Equal(got.Lines, []string{deleteLooserUnread}) {
		t.Fatalf("looser: %+v", got)
	}
	if got := app.deleteLooser(context.Background(), db, a, false); got != nil {
		t.Fatalf("looser with no launchers: %+v", got)
	}
}
