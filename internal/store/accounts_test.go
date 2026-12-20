package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// ghIdentity is the GitHub identity of user id.
func ghIdentity(id int64, login string) auth.Identity {
	return auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://github.com", Subject: strconv.FormatInt(id, 10), Display: login}
}

func session(id string, user int64, login string, created time.Time) auth.SavedSession {
	return auth.SavedSession{ID: id, User: auth.User{ID: user, Login: login}, Token: []byte{1}, Created: created,
		Expires: created.Add(8 * time.Hour), IdleUntil: created.Add(2 * time.Hour), Identity: ghIdentity(user, login), Device: "Firefox on Linux"}
}

// Signing in finds the account by its identity (never the login), or
// makes it; first sign-ins at once make one account; the sign-in is
// recorded with its session and goes with it (#978).
func TestSignInsMakeAndFindAccounts(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	var wg sync.WaitGroup
	got := make([]int64, 8)
	errs := make([]error, 8)
	for i := range got {
		wg.Go(func() { got[i], errs[i] = db.SaveSignIn(ctx, session(fmt.Sprint("s", i), 1, "octo", now), 20) })
	}
	wg.Wait()
	for i := range got {
		if errs[i] != nil || got[i] == 0 || got[i] != got[0] {
			t.Fatalf("first sign-ins at once: accounts %v, errors %v; want one account", got, errs)
		}
	}
	renamed, err := db.SaveSignIn(ctx, session("r", 1, "octo-renamed", now), 20)
	if err != nil || renamed != got[0] {
		t.Fatalf("after a rename: account %d %v, want %d", renamed, err, got[0])
	}
	var name string
	if err := db.pool.QueryRow(ctx, `SELECT display_name FROM accounts WHERE id = $1`, renamed).Scan(&name); err != nil || name != "octo-renamed" {
		t.Fatalf("the account's name: %q %v", name, err)
	}
	other, err := db.SaveSignIn(ctx, session("o", 2, "octo", now), 20) // another person who took the login
	if err != nil || other == renamed {
		t.Fatalf("another GitHub account with the same login: account %d %v, want a new one", other, err)
	}
	loaded, ok, err := db.LoadSignIn(ctx, "r", now)
	if err != nil || !ok || loaded.User.AccountID != renamed || !loaded.IdleUntil.Equal(now.Add(2*time.Hour)) {
		t.Fatalf("load: %+v %v %v", loaded, ok, err)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM session_signins s JOIN identities i ON i.id = s.identity_id WHERE s.session_hash = 'r' AND i.account_id = $1 AND s.provider_config = 'github'`, renamed); n != 1 {
		t.Fatalf("%d sign-in rows for the session, want 1", n)
	}
	db.DeleteSignIn(ctx, "r")
	if n := count(`SELECT count(*) FROM session_signins WHERE session_hash = 'r'`); n != 0 {
		t.Fatal("the sign-in row outlived its session")
	}
	if _, err := db.SaveSignIn(ctx, auth.SavedSession{ID: "x", User: auth.User{ID: 3}, Token: []byte{1}, Created: now, Expires: now.Add(time.Hour)}, 20); err == nil {
		t.Fatal("a session without an identity was saved")
	}
}

// A session ends when idle; TouchSignIn moves its idle end on, never past
// its end and never back. The per-account cap counts sessions saved
// before accounts by their user ID. The sweep deletes idle sessions.
func TestSessionIdleAndCap(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := db.SaveSignIn(ctx, session("a", 1, "octo", now), 20); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.LoadSignIn(ctx, "a", now.Add(2*time.Hour)); ok {
		t.Fatal("an idle session loaded")
	}
	db.TouchSignIn(ctx, "a", now.Add(3*time.Hour))
	db.TouchSignIn(ctx, "a", now.Add(time.Hour)) // never back
	s, ok, _ := db.LoadSignIn(ctx, "a", now.Add(2*time.Hour))
	if !ok || !s.IdleUntil.Equal(now.Add(3*time.Hour)) {
		t.Fatalf("after a touch: %v %+v", ok, s)
	}
	db.TouchSignIn(ctx, "a", now.Add(24*time.Hour))
	if s, _, _ := db.LoadSignIn(ctx, "a", now); !s.IdleUntil.Equal(s.Expires) {
		t.Fatalf("idle end %v past the end %v", s.IdleUntil, s.Expires)
	}

	// A row an older copy saved: no account, no idle end.
	if _, err := db.pool.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ('old', 1, 'octo', '\x01', $1, $2)`,
		now.Add(-time.Hour), now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if s, ok, _ := db.LoadSignIn(ctx, "old", now.Add(30*time.Minute)); !ok || s.User.AccountID != 0 || !s.IdleUntil.Equal(s.Expires) {
		t.Fatalf("an older copy's row: %v %+v", ok, s)
	}
	if _, err := db.SaveSignIn(ctx, session("b", 1, "octo", now.Add(time.Second)), 2); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.LoadSignIn(ctx, "old", now); ok {
		t.Fatal("the cap didn't count the older copy's row of the same person")
	}

	if _, err := db.SaveSignIn(ctx, session("idle", 5, "idle", now.Add(-3*time.Hour)), 20); err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteExpiredSignIns(ctx, SignInSweep{Now: now, TriesBefore: now, CountsBefore: now, NewKeysBefore: now, NoticesBefore: now}); err != nil {
		t.Fatal(err)
	}
	var n int
	db.pool.QueryRow(ctx, `SELECT count(*) FROM sign_in_sessions WHERE id = 'idle'`).Scan(&n)
	if n != 0 {
		t.Fatal("the sweep kept an idle session")
	}
	if _, ok, _ := db.LoadSignIn(ctx, "a", now); !ok {
		t.Fatal("the sweep took a live session")
	}
}

// "Sign out everywhere" ends the account's browser sessions (also rows
// saved before accounts) and connector sign-ins, leaves other people's,
// and refuses connector sign-ins approved before it. Connector sign-ins
// belong to the account and are bound to the GitHub identity.
func TestEndAccountSignIns(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	acc, err := db.SaveSignIn(ctx, session("mine", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	db.SaveSignIn(ctx, session("theirs", 2, "hubot", now), 20)
	db.pool.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ('mine-old', 1, 'octo', '\x01', $1, $2)`, now, now.Add(time.Hour))
	grant := func(id string, user int64, approved time.Time) error {
		return db.SpendCode(ctx, "code-"+id, now.Add(oauth.CodeTTL), id, oauth.Grant{User: user, Gen: 1, Created: now, Expires: now.Add(oauth.GrantTTL), Approved: approved, App: "Claude"},
			now, 50, 20)
	}
	if err := grant("g1", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := grant("g2", 2, now); err != nil {
		t.Fatal(err)
	}
	var gAcc, gIdent int64
	if err := db.pool.QueryRow(ctx, `SELECT account_id, identity_id FROM oauth_grants WHERE id = 'g1'`).Scan(&gAcc, &gIdent); err != nil || gAcc != acc || gIdent == 0 {
		t.Fatalf("the connector sign-in's account %d and identity %d (%v), want account %d", gAcc, gIdent, err, acc)
	}

	list, err := db.AccountSignIns(ctx, acc, 1, now)
	if err != nil || len(list) != 3 || list[0].Connector || !list[2].Connector || list[2].Where != "Claude" {
		t.Fatalf("sign-ins: %+v %v, want 2 browsers then 1 connector (Claude)", list, err)
	}
	if list[0].Where != "Firefox on Linux" && list[1].Where != "Firefox on Linux" {
		t.Fatalf("sign-ins: %+v, want where the browser signed in", list)
	}

	later := now.Add(time.Minute)
	ended, err := db.EndAccountSignIns(ctx, acc, 1, later)
	if err != nil || ended.Web != 2 || ended.Connector != 1 {
		t.Fatalf("ended %+v %v, want 2 browsers and 1 connector", ended, err)
	}
	for id, want := range map[string]bool{"mine": false, "mine-old": false, "theirs": true} {
		if _, ok, _ := db.LoadSignIn(ctx, id, now); ok != want {
			t.Fatalf("session %s after signing out everywhere: %v, want %v", id, ok, want)
		}
	}
	if g, found, _ := db.Grant(ctx, "g1", later); !found || !g.Ended {
		t.Fatalf("the connector sign-in: %+v %v, want ended", g, found)
	}
	if g, _, _ := db.Grant(ctx, "g2", later); g.Ended {
		t.Fatal("someone else's connector sign-in ended")
	}
	if list, _ := db.AccountSignIns(ctx, acc, 1, later); len(list) != 0 {
		t.Fatalf("sign-ins left: %+v", list)
	}
	// Approved before signing out everywhere (an app collecting it late):
	// refused; after: fine.
	if err := grant("g3", 1, later.Add(-time.Second)); !errors.Is(err, oauth.ErrSignedOut) {
		t.Fatalf("a sign-in approved before: %v, want ErrSignedOut", err)
	}
	if err := grant("g4", 1, later.Add(time.Second)); err != nil {
		t.Fatalf("a sign-in approved after: %v", err)
	}
	// Someone with no account yet (signed in before accounts): their
	// sign-in is kept, without an account.
	if err := grant("g5", 9, now); err != nil {
		t.Fatal(err)
	}
	var none *int64
	db.pool.QueryRow(ctx, `SELECT account_id FROM oauth_grants WHERE id = 'g5'`).Scan(&none)
	if none != nil {
		t.Fatalf("account %d for someone without one", *none)
	}
}

// #2096: the sign-out mark decides whether a connector sign-in may be
// collected, with no clocks compared. Signing out everywhere for someone
// with no account yet (sessions saved before accounts) makes their
// account and records it, so a sign-in allowed before is refused.
func TestSignOutMarkAndNoAccount(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	spend := func(id string, user int64, mark string) error {
		return db.SpendCode(ctx, "code-"+id, now.Add(oauth.CodeTTL), id, oauth.Grant{User: user, Gen: 1, Created: now,
			Expires: now.Add(oauth.GrantTTL), Approved: now.Add(time.Hour), App: "Claude", SignOut: mark}, now, 50, 20)
	}

	// No account: a session saved before accounts, with its login.
	db.pool.Exec(ctx, `INSERT INTO sign_in_sessions (id, user_id, login, token, created, expires) VALUES ('old', 7, 'octo', '\x01', $1, $2)`, now, now.Add(time.Hour))
	before, err := db.SignOutMark(ctx, 7)
	if err != nil || before == "" {
		t.Fatalf("mark without an account: %q %v", before, err)
	}
	// Without the server's GitHub address, no account is guessed: refused
	// (fail closed, #2102).
	if _, err := db.EndAccountSignIns(ctx, 0, 7, now.Add(-time.Hour)); err == nil {
		t.Fatal("an account made without the server's GitHub address")
	}
	// Signed out everywhere on a copy whose clock is an hour behind the
	// one that allowed the app (Approved is after it). The account it
	// makes has the server's GitHub address, a GitHub Enterprise one here,
	// not github.com (#2102).
	ghe := auth.Identity{Provider: auth.ProviderGitHub, Issuer: "https://ghe.example", Subject: "7", Display: "octo"}
	if _, err := db.EndIdentitySignIns(ctx, 0, ghe, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	var ended *time.Time
	var display, issuer string
	if err := db.pool.QueryRow(ctx, `SELECT a.sessions_ended, i.display, i.issuer FROM accounts a JOIN identities i ON i.account_id = a.id
		WHERE i.provider_config = 'github' AND i.subject = '7'`).Scan(&ended, &display, &issuer); err != nil || ended == nil || display != "octo" || issuer != ghe.Issuer {
		t.Fatalf("account made on signing out everywhere: ended %v, shown as %q, issuer %q (%v)", ended, display, issuer, err)
	}
	// The next sign-in on that server finds the same account (the
	// identity count below stays 1).
	sameSession := session("ghe", 7, "octo", now)
	sameSession.Identity = ghe
	if _, err := db.SaveSignIn(ctx, sameSession, 20); err != nil {
		t.Fatal(err)
	}
	if err := spend("g1", 7, before); !errors.Is(err, oauth.ErrSignedOut) {
		t.Fatalf("a sign-in allowed before signing out everywhere: %v, want ErrSignedOut", err)
	}
	after, err := db.SignOutMark(ctx, 7)
	if err != nil || after == before {
		t.Fatalf("mark after signing out everywhere: %q %v, want a new one", after, err)
	}
	if err := spend("g2", 7, after); err != nil {
		t.Fatalf("a sign-in allowed after: %v", err)
	}
	// Signing out everywhere again (any clock) changes the mark again.
	if _, err := db.EndIdentitySignIns(ctx, 0, ghe, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := spend("g3", 7, after); !errors.Is(err, oauth.ErrSignedOut) {
		t.Fatalf("a sign-in allowed before the second sign-out: %v, want ErrSignedOut", err)
	}
	var accounts int
	db.pool.QueryRow(ctx, `SELECT count(*) FROM identities WHERE subject = '7'`).Scan(&accounts)
	if accounts != 1 {
		t.Fatalf("%d identities for one person, want 1", accounts)
	}

	// Someone who signed in since accounts: their account's mark.
	if _, err := db.SaveSignIn(ctx, session("new", 8, "hubot", now), 20); err != nil {
		t.Fatal(err)
	}
	m8, _ := db.SignOutMark(ctx, 8)
	if err := spend("g4", 8, m8); err != nil {
		t.Fatalf("a sign-in with the current mark: %v", err)
	}
	if err := spend("g5", 8, "something else"); !errors.Is(err, oauth.ErrSignedOut) {
		t.Fatalf("a sign-in with another mark: %v, want ErrSignedOut", err)
	}
}

// Deleting someone's data deletes their account and identities: signing
// in again makes a new account.
func TestDeleteAccountDeletesTheAccountRow(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	first, err := db.SaveSignIn(ctx, session("s", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	var n int
	db.pool.QueryRow(ctx, `SELECT count(*) FROM accounts WHERE id = $1`, first).Scan(&n)
	if n != 0 {
		t.Fatal("the account row was kept")
	}
	again, err := db.SaveSignIn(ctx, session("t", 1, "octo", now), 20)
	if err != nil || again == first {
		t.Fatalf("signing in again: account %d %v, want a new one", again, err)
	}
}

// #2123: a session made at or before its account last signed out
// everywhere is never saved (an old session brought back); one made after
// is. Someone who never signed out everywhere saves as before.
func TestSaveSignInRefusedBeforeSignOutEverywhere(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	acc, err := db.SaveSignIn(ctx, session("first", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	ended := now.Add(time.Minute)
	if _, err := db.EndAccountSignIns(ctx, acc, 1, ended); err != nil {
		t.Fatal(err)
	}
	for name, created := range map[string]time.Time{"before": now.Add(30 * time.Second), "at": ended} {
		if _, err := db.SaveSignIn(ctx, session("old-"+name, 1, "octo", created), 20); !errors.Is(err, auth.ErrSignedOutSince) {
			t.Errorf("a session made %s signing out everywhere: %v, want ErrSignedOutSince", name, err)
		}
		if _, ok, _ := db.LoadSignIn(ctx, "old-"+name, created); ok {
			t.Errorf("a session made %s signing out everywhere was saved", name)
		}
	}
	if got, err := db.SaveSignIn(ctx, session("new", 1, "octo", ended.Add(time.Second)), 20); err != nil || got != acc {
		t.Fatalf("a session made after: account %d %v, want %d", got, err, acc)
	}
	if _, err := db.SaveSignIn(ctx, session("theirs", 2, "hubot", now), 20); err != nil {
		t.Fatalf("someone else's session: %v", err)
	}
}

// #2102: a sign-in begun at or before the account signed out everywhere
// is refused when it finishes, even though its session is made after.
func TestSaveSignInRefusesSignInsBegunBefore(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	acc, err := db.SaveSignIn(ctx, session("first", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	ended := now.Add(time.Minute)
	if _, err := db.EndAccountSignIns(ctx, acc, 1, ended); err != nil {
		t.Fatal(err)
	}
	for name, began := range map[string]time.Time{"before": ended.Add(-time.Second), "at": ended} {
		s := session("pending-"+name, 1, "octo", ended.Add(time.Minute))
		s.Started = began
		if _, err := db.SaveSignIn(ctx, s, 20); !errors.Is(err, auth.ErrSignedOutSince) {
			t.Errorf("a sign-in begun %s signing out everywhere: %v, want ErrSignedOutSince", name, err)
		}
	}
	s := session("pending-after", 1, "octo", ended.Add(time.Minute))
	s.Started = ended.Add(time.Second)
	if _, err := db.SaveSignIn(ctx, s, 20); err != nil {
		t.Fatalf("a sign-in begun after: %v", err)
	}
}

// #2102: two sign-outs everywhere give two marks, even at the same time
// (the mark counts them); a code naming its account is checked against
// that account, by ID; and a code whose browser session ended since it
// was allowed is refused.
func TestSpendCodeByAccountAndSession(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	acc, err := db.SaveSignIn(ctx, session("browser", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	spend := func(id string, g oauth.Grant) error {
		g.User, g.Gen, g.Created, g.Expires, g.Approved, g.App = 1, 1, now, now.Add(oauth.GrantTTL), now, "Claude"
		return db.SpendCode(ctx, "code-"+id, now.Add(oauth.CodeTTL), id, g, now, 50, 20)
	}
	m0, err := db.AccountSignOutMark(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	if byUser, _ := db.SignOutMark(ctx, 1); byUser != m0 {
		t.Fatalf("marks by account %q and by user %q differ", m0, byUser)
	}
	if err := spend("g1", oauth.Grant{Account: acc, SignOut: m0, Session: "browser"}); err != nil {
		t.Fatalf("a code from a live session: %v", err)
	}
	var gAcc int64
	if err := db.pool.QueryRow(ctx, `SELECT account_id FROM oauth_grants WHERE id = 'g1'`).Scan(&gAcc); err != nil || gAcc != acc {
		t.Fatalf("the grant's account %d (%v), want %d", gAcc, err, acc)
	}
	// Signed out (plain sign-out) before the app collected the code.
	if err := db.DeleteSignIn(ctx, "browser"); err != nil {
		t.Fatal(err)
	}
	if err := spend("g2", oauth.Grant{Account: acc, SignOut: m0, Session: "browser"}); !errors.Is(err, oauth.ErrSessionEnded) {
		t.Fatalf("a code whose session was signed out: %v, want ErrSessionEnded", err)
	}
	// An account that doesn't hold this person's identity: refused.
	if err := spend("g3", oauth.Grant{Account: acc + 1000, SignOut: m0}); !errors.Is(err, oauth.ErrSignedOut) {
		t.Fatalf("a code naming another account: %v, want ErrSignedOut", err)
	}
	// Two sign-outs at the very same time: two marks.
	if _, err := db.EndAccountSignIns(ctx, acc, 1, now); err != nil {
		t.Fatal(err)
	}
	m1, _ := db.AccountSignOutMark(ctx, acc)
	if _, err := db.EndAccountSignIns(ctx, acc, 1, now); err != nil {
		t.Fatal(err)
	}
	m2, _ := db.AccountSignOutMark(ctx, acc)
	if m1 == m0 || m2 == m1 {
		t.Fatalf("marks %q, %q, %q: want each sign-out to change it", m0, m1, m2)
	}
	if err := spend("g4", oauth.Grant{Account: acc, SignOut: m1}); !errors.Is(err, oauth.ErrSignedOut) {
		t.Fatalf("a code from between two sign-outs at the same time: %v, want ErrSignedOut", err)
	}
	if err := spend("g5", oauth.Grant{Account: acc, SignOut: m2}); err != nil {
		t.Fatalf("a code with the current mark: %v", err)
	}
	if gone, err := db.AccountSignOutMark(ctx, acc+1000); err != nil || gone == m2 {
		t.Fatalf("an unknown account's mark %q (%v)", gone, err)
	}
}

// #2102: grants made before connections were capped at 30 days end at
// 30 days from when they were made; newer ones keep their end.
func TestMigrationCapsOldGrants(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	made := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	for id, expires := range map[string]time.Time{"old": made.Add(90 * 24 * time.Hour), "new": made.Add(20 * 24 * time.Hour)} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO oauth_grants (id, user_id, gen, created, expires, ended) VALUES ($1, 1, 1, $2, $3, false)`, id, made, expires); err != nil {
			t.Fatal(err)
		}
	}
	sql, err := migrations.ReadFile("migrations/0089_sign_out_count.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]time.Time{"old": made.Add(30 * 24 * time.Hour), "new": made.Add(20 * 24 * time.Hour)} {
		var got time.Time
		if err := db.pool.QueryRow(ctx, `SELECT expires FROM oauth_grants WHERE id = $1`, id).Scan(&got); err != nil || !got.Equal(want) {
			t.Errorf("grant %s ends %v (%v), want %v", id, got, err, want)
		}
	}
}

// #3554: Disconnect on an agent app's row ends that one connector sign-in
// of the account, found by the ID the page lists (the grant ID's hash),
// and nothing else: not the browsers, not the account's other apps, not
// another account's app (refused, with nothing ended), and not one that
// ended already.
func TestEndConnectorSignIn(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	acc, err := db.SaveSignIn(ctx, session("mine", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.SaveSignIn(ctx, session("theirs", 2, "hubot", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	grant := func(id string, user int64, app string) {
		t.Helper()
		if err := db.SpendCode(ctx, "code-"+id, now.Add(oauth.CodeTTL), id, oauth.Grant{User: user, Gen: 1, Created: now, Expires: now.Add(oauth.GrantTTL), Approved: now, App: app},
			now, 50, 20); err != nil {
			t.Fatal(err)
		}
	}
	grant("g-claude", 1, "Claude")
	grant("g-cursor", 1, "Cursor")
	grant("g-theirs", 2, "Claude")
	h := func(id string) string {
		sum := sha256.Sum256([]byte(id))
		return hex.EncodeToString(sum[:])
	}

	list, err := db.AccountSignIns(ctx, acc, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, s := range list {
		if s.Connector {
			ids[s.Where] = s.ID
		}
	}
	if ids["Claude"] != h("g-claude") || ids["Cursor"] != h("g-cursor") {
		t.Fatalf("listed apps %v, want each grant's hash", ids)
	}

	// Another account's app, a made-up one, a raw grant ID and a
	// browser's ID: refused, nothing ended.
	for name, id := range map[string]string{"someone else's": h("g-theirs"), "made up": h("g-none"), "raw grant ID": "g-claude", "a browser's": "mine"} {
		if _, found, err := db.EndConnectorSignIn(ctx, acc, 1, id, now); err != nil || found {
			t.Fatalf("%s: found %v %v, want refused", name, found, err)
		}
	}
	for _, g := range []string{"g-claude", "g-cursor", "g-theirs"} {
		if got, _, _ := db.Grant(ctx, g, now); got.Ended {
			t.Fatalf("a refusal ended %s", g)
		}
	}

	got, found, err := db.EndConnectorSignIn(ctx, acc, 1, h("g-claude"), now)
	if err != nil || !found || got.Where != "Claude" || !got.Connector || got.ID != h("g-claude") || !got.Created.Equal(now) {
		t.Fatalf("disconnect Claude: %+v %v %v", got, found, err)
	}
	if g, found, _ := db.Grant(ctx, "g-claude", now); !found || !g.Ended || g.Last != nil {
		t.Fatalf("the app disconnected: %+v %v, want ended", g, found)
	}
	for _, g := range []string{"g-cursor", "g-theirs"} {
		if got, _, _ := db.Grant(ctx, g, now); got.Ended {
			t.Fatalf("disconnecting one app ended %s", g)
		}
	}
	if _, ok, _ := db.LoadSignIn(ctx, "mine", now); !ok {
		t.Fatal("disconnecting an app signed out the browser")
	}
	if _, found, _ := db.EndConnectorSignIn(ctx, acc, 1, h("g-claude"), now); found {
		t.Fatal("an app disconnected already: found again")
	}
	list, _ = db.AccountSignIns(ctx, acc, 1, now)
	if len(list) != 2 || list[1].Where != "Cursor" {
		t.Fatalf("sign-ins after: %+v, want the browser and Cursor", list)
	}
	// The other account can end its own.
	if _, found, err := db.EndConnectorSignIn(ctx, other, 2, h("g-theirs"), now); err != nil || !found {
		t.Fatalf("their own app: %v %v", found, err)
	}
}

// A role given to a login that never signed in finds or makes the
// person's account by their code host ID, with the issuer of the
// giver's own identity, so their first sign-in later finds that same
// account; without such an identity it refuses (#4364).
func TestCodeHostAccount(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	owner, err := db.SaveSignIn(ctx, session("owner", 1, "owner", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	ana, err := db.CodeHostAccount(ctx, auth.ProviderGitHub, "42", "ana", owner, now)
	if err != nil || ana == 0 || ana == owner {
		t.Fatalf("made: %d %v", ana, err)
	}
	if again, err := db.CodeHostAccount(ctx, auth.ProviderGitHub, "42", "ana", owner, now); err != nil || again != ana {
		t.Fatalf("found again: %d %v, want %d", again, err, ana)
	}
	if signedIn, err := db.SaveSignIn(ctx, session("ana", 42, "ana", now), 20); err != nil || signedIn != ana {
		t.Fatalf("ana's first sign-in: account %d %v, want %d", signedIn, err, ana)
	}
	if _, err := db.CodeHostAccount(ctx, auth.ProviderGitHub, "43", "bob", 999999, now); err == nil {
		t.Fatal("made an account with no giver's identity to take the issuer from")
	}
	for _, bad := range [][2]string{{"", "43"}, {auth.ProviderGitHub, ""}} {
		if _, err := db.CodeHostAccount(ctx, bad[0], bad[1], "bob", owner, now); err == nil {
			t.Errorf("made an account for %q", bad)
		}
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM identities WHERE subject = '43'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("%d identities for refused accounts (%v)", n, err)
	}
	names, err := db.AccountNames(ctx, []int64{owner, ana, 999999})
	if err != nil || len(names) != 2 || names[owner] != "owner" || names[ana] != "ana" {
		t.Fatalf("names: %v %v", names, err)
	}
	if _, err := db.AccountNames(ctx, make([]int64, MaxAccountNames+1)); err == nil {
		t.Fatal("read too many names at once")
	}
}

// companyOnlySession is a session signed in only through org's own provider
// p-fabrikam (no GitHub user, login or token) as subject.
func companyOnlySession(id, org, subject string, created time.Time) auth.SavedSession {
	return auth.SavedSession{ID: id, Created: created, Expires: created.Add(12 * time.Hour), IdleUntil: created.Add(2 * time.Hour),
		Identity: auth.Identity{Provider: "p-fabrikam", Issuer: "t1", Subject: subject, Display: "Ana Lima"},
		SignIns:  []access.SignIn{{Provider: "p-fabrikam", Org: access.Org(org, "fabrikam"), Tenant: "t1", At: created, Groups: []string{"g-eng"}}},
		Device:   "Firefox on Linux"}
}

// A sign-in with a company makes a session with no GitHub user, login or
// token, under the account of its identity (the provider, tenant and
// subject, never the name or an email): a second sign-in finds the same
// account, another subject makes another. The session comes back with its
// sign-in and groups, and ends when the organization's sign-in changes.
// A sign-in through a provider that isn't the organization's is refused
// and leaves no session.
func TestCompanyOnlySessions(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	o, err := db.MakeWorkspace(ctx, "fabrikam", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	sealer := companySealer(t)
	if _, err := db.SaveCompanySignIn(ctx, companySignIn(t, sealer, o.ID, "p-fabrikam", "https://login.example.com/t1/v2.0", "t1")); err != nil {
		t.Fatal(err)
	}

	first, err := db.SaveSignIn(ctx, companyOnlySession("c1", o.ID, "oid-1", now), 20)
	if err != nil || first == 0 {
		t.Fatalf("first company sign-in: account %d, %v", first, err)
	}
	again, err := db.SaveSignIn(ctx, companyOnlySession("c2", o.ID, "oid-1", now.Add(time.Minute)), 20)
	if err != nil || again != first {
		t.Fatalf("second sign-in of the same person: account %d, %v; want %d", again, err, first)
	}
	other, err := db.SaveSignIn(ctx, companyOnlySession("c3", o.ID, "oid-2", now), 20)
	if err != nil || other == first || other == 0 {
		t.Fatalf("another person with the same name: account %d, %v; want a new one", other, err)
	}

	got, ok, err := db.LoadSignIn(ctx, "c1", now)
	if err != nil || !ok {
		t.Fatalf("load: %v %v", ok, err)
	}
	if got.User.ID != 0 || got.User.Login != "" || len(got.Token) != 0 || got.User.AccountID != first {
		t.Fatalf("loaded %+v; want no GitHub user, login or token, account %d", got.User, first)
	}
	if len(got.SignIns) != 1 || got.SignIns[0].Provider != "p-fabrikam" || got.SignIns[0].Org.ID != o.ID ||
		got.SignIns[0].Tenant != "t1" || !slices.Equal(got.SignIns[0].Groups, []string{"g-eng"}) {
		t.Fatalf("loaded sign-ins %+v", got.SignIns)
	}

	notTheirs := companyOnlySession("c4", o.ID, "oid-1", now)
	notTheirs.Identity.Provider, notTheirs.SignIns[0].Provider = "p-other", "p-other"
	if _, err := db.SaveSignIn(ctx, notTheirs, 20); !errors.Is(err, ErrNotCompanyProvider) {
		t.Fatalf("a provider that isn't the organization's: %v; want ErrNotCompanyProvider", err)
	}
	if _, ok, err := db.LoadSignIn(ctx, "c4", now); ok || err != nil {
		t.Fatalf("the refused session was kept: %v %v", ok, err)
	}
	for _, bad := range []auth.SavedSession{
		func() auth.SavedSession { s := companyOnlySession("c5", o.ID, "oid-1", now); s.SignIns = nil; return s }(),
		func() auth.SavedSession {
			s := companyOnlySession("c5", o.ID, "oid-1", now)
			s.Token = []byte{1}
			return s
		}(),
		func() auth.SavedSession {
			s := companyOnlySession("c5", o.ID, "oid-1", now)
			s.Identity, s.SignIns[0].Provider = ghIdentity(1, "octo"), auth.ProviderGitHub
			return s
		}(),
	} {
		if _, err := db.SaveSignIn(ctx, bad, 20); err == nil {
			t.Errorf("saved a session without GitHub that no company sign-in made: %+v", bad.Identity)
		}
	}

	// The organization's sign-in moves to another issuer: its sign-ins
	// stop counting, so the session comes back with none.
	if _, err := db.SaveCompanySignIn(ctx, companySignIn(t, sealer, o.ID, "p-fabrikam", "https://login.example.com/t9/v2.0", "t9")); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := db.LoadSignIn(ctx, "c1", now); err != nil || !ok || len(got.SignIns) != 0 {
		t.Fatalf("after the issuer changed: %v %v, sign-ins %+v; want none", ok, err, got.SignIns)
	}
}

// Saving a session's GitHub sign-in again keeps its company sign-in
// (#5340): only that identity's row is replaced.
func TestSaveSignInKeepsCompanySignIn(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	o, err := db.MakeWorkspace(ctx, "fabrikam", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveCompanySignIn(ctx, companySignIn(t, companySealer(t), o.ID, "p-fabrikam", "https://login.example.com/t1/v2.0", "t1")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSignIn(ctx, companyOnlySession("c1", o.ID, "oid-1", now), 20); err != nil {
		t.Fatal(err)
	}
	var companyIdentity int64
	if err := db.pool.QueryRow(ctx, `SELECT id FROM identities WHERE provider_config = 'p-fabrikam'`).Scan(&companyIdentity); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSignIn(ctx, session("s1", 1, "octo", now), 20); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSessionSignIn(ctx, "s1", companyIdentity, access.SignIn{Provider: "p-fabrikam", Org: access.Org(o.ID, "fabrikam"), Tenant: "t1", At: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSignIn(ctx, session("s1", 1, "octo", now.Add(time.Minute)), 20); err != nil {
		t.Fatal(err)
	}
	got, ok, err := db.LoadSignIn(ctx, "s1", now)
	if err != nil || !ok || got.User.ID != 1 || len(got.SignIns) != 1 || got.SignIns[0].Provider != "p-fabrikam" {
		t.Fatalf("after saving the GitHub sign-in again: %v %v, %+v; want the company sign-in kept", ok, err, got.SignIns)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM session_signins WHERE session_hash = 's1'`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("session_signins rows %d %v; want GitHub's and the company's", rows, err)
	}
}

// A GitHub user ID above 2^31 gets its own lock key: IDs that used to wrap
// to the same 32 bits no longer share one (#69).
func TestGitHubUserLockKeyUsesWholeID(t *testing.T) {
	t.Parallel()
	small := int64(1234)
	big := small + 1<<32
	if int32(small) != int32(big) {
		t.Fatal("test IDs must collide when cut to 32 bits")
	}
	if gitHubUserLockKey(oauthCodeLock, small) == gitHubUserLockKey(oauthCodeLock, big) {
		t.Fatalf("IDs %d and %d share a lock key", small, big)
	}
	seen := map[int64]int64{}
	for _, id := range []int64{1, 2, 1 << 31, 1<<31 + 1, 1 << 32, 1<<32 + 1, 1<<53 - 1, 1<<62 + 7} {
		for _, kind := range []int32{oauthCodeLock, oauthGrantLock} {
			k := gitHubUserLockKey(kind, id)
			if prev, ok := seen[k]; ok {
				t.Fatalf("IDs %d and %d share key %d (kind %x)", prev, id, k, kind)
			}
			seen[k] = id
		}
	}
}

// accountGitHubUsers keeps whole IDs, each once and in order.
func TestAccountGitHubUsersKeepsLargeIDs(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	big := int64(1<<32 + 5)
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		got, err := accountGitHubUsers(ctx, tx, 0, big)
		if err != nil {
			return err
		}
		if !slices.Equal(got, []int64{big}) {
			t.Fatalf("keys = %v, want [%d]", got, big)
		}
		return lockGitHubUser(ctx, tx, oauthGrantLock, big)
	})
	if err != nil {
		t.Fatal(err)
	}
}
