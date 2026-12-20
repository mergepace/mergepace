package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// linkSetup is a database with organization fabrikam (its own sign-in
// p-fabrikam) and organization beta, linked to the GitHub organization
// github.com:500.
func linkSetup(t *testing.T) (*DB, context.Context, workspaces.Workspace, workspaces.Workspace, time.Time) {
	t.Helper()
	db, ctx := testDB(t), context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	fabrikam, err := db.MakeWorkspace(ctx, "fabrikam", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	beta, err := db.MakeWorkspace(ctx, "beta", "beta", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveCompanySignIn(ctx, companySignIn(t, companySealer(t), fabrikam.ID, "p-fabrikam", "https://login.example.com/t1/v2.0", "t1")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ('github.com', '500', $1)`, fabrikam.ID); err != nil {
		t.Fatal(err)
	}
	return db, ctx, fabrikam, beta, now
}

// companyIdentity is subject's identity through fabrikam's own sign-in.
func companyIdentity(subject string) auth.Identity {
	return auth.Identity{Provider: "p-fabrikam", Issuer: "t1", Subject: subject, Display: "Ana Lima"}
}

// giveGrant gives account a role at level (org or project) levelID.
func giveGrant(t *testing.T, db *DB, account int64, level, levelID string) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
		VALUES ($1, $2, 'account', $3::bigint::text, 'github.com', '1', 'member', '7', now())`, level, levelID, account); err != nil {
		t.Fatal(err)
	}
}

// Linking a new identity adds it to the account and records the change;
// one already there, one on another account with grants or keys, or an
// eleventh are refused, changing nothing. A lone identity on an empty
// account moves only when confirmed, and that account goes.
func TestLinkIdentity(t *testing.T) {
	t.Parallel()
	db, ctx, fabrikam, _, now := linkSetup(t)
	octo, err := db.SaveSignIn(ctx, session("gh", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}

	ana := companyIdentity("oid-ana")
	plan, err := db.CheckLink(ctx, LinkRequest{Account: octo, Identity: ana, Now: now})
	if err != nil || plan.Move || plan.Method != "fabrikam's company sign-in" {
		t.Fatalf("check a new identity: %+v %v", plan, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM identities WHERE account_id = $1`, octo); n != 1 {
		t.Fatalf("checking linked something: %d identities", n)
	}
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: ana, Now: now}); err != nil {
		t.Fatal(err)
	}
	list, err := db.AccountIdentities(ctx, octo)
	if err != nil || len(list) != 2 || list[1].Identity != ana || list[1].Method != "fabrikam's company sign-in" || list[0].Method != "GitHub" {
		t.Fatalf("identities after linking: %+v %v", list, err)
	}
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: ana, Now: now}); !errors.Is(err, ErrIdentityHere) {
		t.Fatalf("linking it again: %v", err)
	}

	// A lone identity on an empty account: moved only when confirmed,
	// and that account goes with its sessions.
	lone, err := db.SaveSignIn(ctx, companyOnlySession("c1", fabrikam.ID, "oid-bo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	bo := companyIdentity("oid-bo")
	plan, err = db.CheckLink(ctx, LinkRequest{Account: octo, Identity: bo, Now: now})
	if err != nil || !plan.Move || !plan.MovesFrom.Equal(now) {
		t.Fatalf("check a lone identity: %+v %v", plan, err)
	}
	var move *MoveNeeded
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: bo, Now: now}); !errors.As(err, &move) {
		t.Fatalf("moving without confirming: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM identities WHERE account_id = $1`, lone); n != 1 {
		t.Fatal("an unconfirmed move moved the identity")
	}
	if plan, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: bo, Move: true, Now: now}); err != nil || !plan.Move {
		t.Fatalf("confirmed move: %+v %v", plan, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM accounts WHERE id = $1`, lone); n != 0 {
		t.Fatal("the emptied account was kept")
	}
	if _, ok, _ := db.LoadSignIn(ctx, "c1", now); ok {
		t.Fatal("the moved account's session was kept")
	}

	// An identity on an account with a grant, or a GitHub one whose user
	// made a key, stays there.
	held, err := db.SaveSignIn(ctx, companyOnlySession("c2", fabrikam.ID, "oid-cy", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	giveGrant(t, db, held, "org", fabrikam.ID)
	if _, err := db.CheckLink(ctx, LinkRequest{Account: octo, Identity: companyIdentity("oid-cy"), Move: true, Now: now}); !errors.Is(err, ErrIdentityElsewhere) {
		t.Fatalf("an identity on an account with a grant: %v", err)
	}
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: companyIdentity("oid-cy"), Move: true, Now: now}); !errors.Is(err, ErrIdentityElsewhere) {
		t.Fatalf("linking an identity on an account with a grant: %v", err)
	}
	if _, err := db.SaveSignIn(ctx, session("gh2", 2, "keymaker", now), 20); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id) VALUES ('n1', 'acme/app', 'keymaker', now(), now() + interval '1 day', 2)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: ghIdentity(2, "keymaker"), Move: true, Now: now}); !errors.Is(err, ErrIdentityElsewhere) {
		t.Fatalf("linking a GitHub identity whose user made a key: %v", err)
	}

	// At most MaxIdentities: the account has 3 now.
	for i := 3; i < MaxIdentities; i++ {
		if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: companyIdentity("oid-" + string(rune('a'+i))), Now: now}); err != nil {
			t.Fatalf("identity %d: %v", i+1, err)
		}
	}
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: companyIdentity("oid-z"), Now: now}); !errors.Is(err, ErrTooManyIdentities) {
		t.Fatalf("an eleventh identity: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM identities WHERE account_id = $1`, octo); n != MaxIdentities {
		t.Fatalf("%d identities, want %d", n, MaxIdentities)
	}
	if n := countRows(t, db, `SELECT count(*) FROM account_changes WHERE account_id = $1 AND kind = 'linked'`, octo); n != MaxIdentities-2 {
		t.Fatalf("%d linked changes recorded, want %d", n, MaxIdentities-2)
	}
	if n := countRows(t, db, `SELECT count(*) FROM account_changes WHERE account_id = $1 AND kind = 'moved'`, octo); n != 1 {
		t.Fatalf("%d moved changes recorded, want 1", n)
	}
}

// A session signed in only through fabrikam's provider links only the
// account's first GitHub identity, and only while the account's grants
// are all in fabrikam (its level, a linked code account, their projects).
func TestCompanyOnlyLink(t *testing.T) {
	t.Parallel()
	db, ctx, fabrikam, beta, now := linkSetup(t)
	ana, err := db.SaveSignIn(ctx, companyOnlySession("c1", fabrikam.ID, "oid-ana", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	req := func(id auth.Identity) LinkRequest {
		return LinkRequest{Account: ana, Identity: id, CompanyOrg: fabrikam.ID, Now: now}
	}
	if _, err := db.CheckLink(ctx, req(companyIdentity("oid-other"))); !errors.Is(err, ErrCompanyOnlyLink) {
		t.Fatalf("linking another company identity: %v", err)
	}
	giveGrant(t, db, ana, "org", fabrikam.ID)
	giveGrant(t, db, ana, "org", "github.com:500")
	p, err := db.MakeProject(ctx, "github.com", "500", "fabrikam", "web", Who{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	giveGrant(t, db, ana, "project", p.ID)
	if _, err := db.CheckLink(ctx, req(ghIdentity(1, "ana-gh"))); err != nil {
		t.Fatalf("grants only in fabrikam: %v", err)
	}
	// A role on one repository is never a grant (it comes from the code
	// host), so none can count against the link: the table refuses one.
	if _, err := db.pool.Exec(ctx, `INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
		VALUES ('repo', 'github.com:900', 'account', $1::bigint::text, 'github.com', '1', 'member', '7', now())`, ana); err == nil {
		t.Fatal("a grant at a repository was saved: grantsOutside must count the organization's repositories as inside")
	}
	giveGrant(t, db, ana, "org", beta.ID)
	if _, err := db.LinkIdentity(ctx, req(ghIdentity(1, "ana-gh"))); !errors.Is(err, ErrCompanyOnlyGrants) {
		t.Fatalf("a grant at beta: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM grants WHERE level_id = $1`, beta.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LinkIdentity(ctx, req(ghIdentity(1, "ana-gh"))); err != nil {
		t.Fatalf("first GitHub identity: %v", err)
	}
	if _, err := db.CheckLink(ctx, req(ghIdentity(2, "ana-second"))); !errors.Is(err, ErrCompanyOnlyLink) {
		t.Fatalf("a second GitHub identity through the company alone: %v", err)
	}
	// Signing in with that GitHub account now finds the same account.
	if got, err := db.SaveSignIn(ctx, session("gh", 1, "ana-gh", now), 20); err != nil || got != ana {
		t.Fatalf("GitHub sign-in after linking: account %d %v, want %d", got, err, ana)
	}
}

// Unlinking takes an identity off, ending the sessions made through it;
// the last one, or the one this session uses, stays. The changes show
// once on the next sign-in's notice.
func TestUnlinkAndNotices(t *testing.T) {
	t.Parallel()
	db, ctx, fabrikam, _, now := linkSetup(t)
	octo, err := db.SaveSignIn(ctx, session("gh", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	ana := companyIdentity("oid-ana")
	if _, err := db.LinkIdentity(ctx, LinkRequest{Account: octo, Identity: ana, Now: now}); err != nil {
		t.Fatal(err)
	}
	// A company session of the linked identity, now on octo's account.
	if got, err := db.SaveSignIn(ctx, companyOnlySession("c1", fabrikam.ID, "oid-ana", now.Add(time.Second)), 20); err != nil || got != octo {
		t.Fatalf("company sign-in after linking: %d %v", got, err)
	}
	list, _ := db.AccountIdentities(ctx, octo)
	gh, company := list[0], list[1]
	if _, err := db.UnlinkIdentity(ctx, octo, gh.ID, gh.Identity, now); !errors.Is(err, ErrIdentityInUse) {
		t.Fatalf("unlinking the identity in use: %v", err)
	}
	if _, err := db.UnlinkIdentity(ctx, octo, 999999, gh.Identity, now); !errors.Is(err, ErrNoSuchIdentity) {
		t.Fatalf("unlinking someone else's: %v", err)
	}
	gone, err := db.UnlinkIdentity(ctx, octo, company.ID, gh.Identity, now.Add(time.Minute))
	if err != nil || gone.Identity != ana {
		t.Fatalf("unlink: %+v %v", gone, err)
	}
	if _, ok, _ := db.LoadSignIn(ctx, "c1", now); ok {
		t.Fatal("the session signed in through the unlinked identity was kept")
	}
	if _, ok, _ := db.LoadSignIn(ctx, "gh", now); !ok {
		t.Fatal("the GitHub session ended")
	}
	if _, err := db.UnlinkIdentity(ctx, octo, gh.ID, auth.Identity{}, now); !errors.Is(err, ErrLastIdentity) {
		t.Fatalf("unlinking the last identity: %v", err)
	}

	// Notices: changes made before a sign-in, once.
	later := now.Add(time.Hour)
	if has, err := db.HasAccountChanges(ctx, octo, now); err != nil || has {
		t.Fatalf("changes before they were made: %v %v", has, err)
	}
	got, err := db.UnnoticedAccountChanges(ctx, octo, later)
	if err != nil || len(got) != 2 || got[0].Kind != ChangeUnlinked || got[1].Kind != ChangeLinked ||
		got[0].Method != "fabrikam's company sign-in" || got[0].Display != "Ana Lima" {
		t.Fatalf("notices: %+v %v", got, err)
	}
	if err := db.NoticeAccountChanges(ctx, octo, later, later); err != nil {
		t.Fatal(err)
	}
	if has, err := db.HasAccountChanges(ctx, octo, later.Add(time.Hour)); err != nil || has {
		t.Fatalf("shown twice: %v %v", has, err)
	}
	// Kept as long as the audit.
	if n, err := db.DeleteOldAccountChanges(ctx, now.Add(AuditKeep+2*time.Minute)); err != nil || n != 2 {
		t.Fatalf("old changes deleted: %d %v", n, err)
	}
}

// A company-only account deletes itself with its sessions; the roles
// given to it go, each audited without its name. One with GitHub can't
// this way.
func TestDeleteCompanyAccount(t *testing.T) {
	t.Parallel()
	db, ctx, fabrikam, _, now := linkSetup(t)
	ana, err := db.SaveSignIn(ctx, companyOnlySession("c1", fabrikam.ID, "oid-ana", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	giveGrant(t, db, ana, "org", fabrikam.ID)
	if err := db.DeleteCompanyAccount(ctx, ana, now); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM accounts WHERE id = $1`, ana); n != 0 {
		t.Fatal("the account was kept")
	}
	if n := countRows(t, db, `SELECT count(*) FROM grants WHERE grantee = $1::bigint::text`, ana); n != 0 {
		t.Fatal("its grants were kept")
	}
	if n := countRows(t, db, `SELECT count(*) FROM audit WHERE what = 'role removed' AND summary NOT LIKE '%Ana%'`); n != 1 {
		t.Fatalf("%d audit lines for the removed role, want 1 without the name", n)
	}
	if _, ok, _ := db.LoadSignIn(ctx, "c1", now); ok {
		t.Fatal("its session was kept")
	}
	octo, err := db.SaveSignIn(ctx, session("gh", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteCompanyAccount(ctx, octo, now); !errors.Is(err, ErrNotCompanyOnly) {
		t.Fatalf("an account with GitHub: %v", err)
	}
}

// A company-only account that was used with a GitHub sign-in (an agent
// app it allowed while it had a GitHub identity) isn't deleted while that
// GitHub user's agent keys are tied to it, changing nothing; once that
// GitHub identity is on another account, which keeps them, it is.
func TestDeleteCompanyAccountMade(t *testing.T) {
	t.Parallel()
	db, ctx, fabrikam, _, now := linkSetup(t)
	ana, err := db.SaveSignIn(ctx, companyOnlySession("c1", fabrikam.ID, "oid-ana", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	giveGrant(t, db, ana, "org", fabrikam.ID)
	if _, err := db.pool.Exec(ctx, `INSERT INTO oauth_grants (id, user_id, gen, created, expires, ended, account_id)
		VALUES ('g1', 9, 1, now(), now() + interval '1 day', true, $1)`, ana); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id) VALUES ('n9', 'acme/app', 'ana-gh', now(), now() + interval '1 day', 9)`); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteCompanyAccount(ctx, ana, now); !errors.Is(err, ErrCompanyAccountMade) {
		t.Fatalf("an account whose GitHub user made a key: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM accounts WHERE id = $1`, ana); n != 1 {
		t.Fatal("the refused account was deleted")
	}
	if n := countRows(t, db, `SELECT count(*) FROM grants WHERE grantee = $1::bigint::text`, ana); n != 1 {
		t.Fatal("the refused account's grants were removed")
	}
	// Signing in with that GitHub account makes its own account, which
	// keeps the key: the company-only one may go now.
	if gh, err := db.SaveSignIn(ctx, session("gh9", 9, "ana-gh", now), 20); err != nil || gh == ana {
		t.Fatalf("GitHub sign-in: account %d %v", gh, err)
	}
	if err := db.DeleteCompanyAccount(ctx, ana, now); err != nil {
		t.Fatalf("after the GitHub identity has its own account: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM accounts WHERE id = $1`, ana); n != 0 {
		t.Fatal("the account was kept")
	}
}

// A company sign-in alone on an account tied to a GitHub user's agent key
// (a connector sign-in it made with GitHub user 9, whose identity was
// unlinked since) isn't moved: the link is refused, saying what to do,
// and nothing moves or is deleted. Once user 9's GitHub identity is on
// another account, which keeps the key, it moves.
func TestLinkCompanyAccountMade(t *testing.T) {
	t.Parallel()
	db, ctx, fabrikam, _, now := linkSetup(t)
	octo, err := db.SaveSignIn(ctx, session("gh", 1, "octo", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	ana, err := db.SaveSignIn(ctx, companyOnlySession("c1", fabrikam.ID, "oid-ana", now), 20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO oauth_grants (id, user_id, gen, created, expires, ended, account_id)
		VALUES ('g1', 9, 1, now(), now() + interval '1 day', true, $1)`, ana); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO agent_tokens (nonce, repo, made_by, issued, expires, maker_id) VALUES ('n9', 'acme/app', 'ana-gh', now(), now() + interval '1 day', 9)`); err != nil {
		t.Fatal(err)
	}
	req := LinkRequest{Account: octo, Identity: companyIdentity("oid-ana"), Move: true, Now: now}
	if _, err := db.CheckLink(ctx, req); !errors.Is(err, ErrIdentityElsewhere) || !errors.Is(err, ErrIdentityElsewhereMade) {
		t.Fatalf("check: %v", err)
	}
	_, err = db.LinkIdentity(ctx, req)
	if !errors.Is(err, ErrIdentityElsewhere) || !strings.Contains(err.Error(), "Sign in with that GitHub account once") {
		t.Fatalf("link: %v", err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM identities WHERE account_id = $1`, ana); n != 1 {
		t.Fatal("the refused identity moved")
	}
	if n := countRows(t, db, `SELECT count(*) FROM oauth_grants WHERE account_id = $1`, ana); n != 1 {
		t.Fatal("the refused account's connector sign-in was deleted")
	}
	if n := countRows(t, db, `SELECT count(*) FROM identities WHERE account_id = $1`, octo); n != 1 {
		t.Fatal("the refused link added an identity")
	}
	// Signing in with that GitHub account makes its own account, which
	// keeps the key: the company sign-in may move now.
	if gh, err := db.SaveSignIn(ctx, session("gh9", 9, "ana-gh", now), 20); err != nil || gh == ana {
		t.Fatalf("GitHub sign-in: account %d %v", gh, err)
	}
	if plan, err := db.LinkIdentity(ctx, req); err != nil || !plan.Move || plan.From != ana {
		t.Fatalf("after the GitHub identity has its own account: %+v %v", plan, err)
	}
	if n := countRows(t, db, `SELECT count(*) FROM accounts WHERE id = $1`, ana); n != 0 {
		t.Fatal("the emptied account was kept")
	}
}
