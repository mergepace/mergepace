package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/invitemail"
	"github.com/mergepace/mergepace/internal/levels"
)

var inviteOwner = Who{ID: "1", Login: "owner"}

// inviteDB is a test database where inviteOwner has an account, as a
// maker of an invite link needs (#4772).
func inviteDB(t *testing.T) *DB {
	t.Helper()
	db := testDB(t)
	testIdentity(t, db, 0, inviteOwner.ID, inviteOwner.Login)
	return db
}

// testIdentity gives the code host account subject (a GitHub user ID)
// the Mergepace account account (a new one when 0), shown as login, as
// signing in does.
func testIdentity(t *testing.T, db *DB, account int64, subject, login string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if account == 0 {
		if err := db.pool.QueryRow(ctx, `INSERT INTO accounts (display_name, created) VALUES ($1, $2) RETURNING id`, login, now).Scan(&account); err != nil {
			t.Fatal(err)
		}
	} else if _, err := db.pool.Exec(ctx, `INSERT INTO accounts (id, display_name, created) VALUES ($1, $2, $3)`, account, login, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO identities (account_id, provider_config, issuer, subject, display, linked_at)
		VALUES ($1, 'github', 'https://github.com', $2, $3, $4)`, account, subject, login, now); err != nil {
		t.Fatal(err)
	}
}

// testAccept is account accepting with the code host account uid at at.
func testAccept(account int64, uid string, at time.Time) InviteAccept {
	return InviteAccept{Account: account, CodeHost: "github.com", CodeHostUserID: uid, At: at}
}

// An invite is made with a token returned once and only its hash stored,
// listed while open, and accepted once: the grant is added in the same
// transaction, made by the invite's maker, and the invite is no longer
// open (#4362).
func TestInviteMakeListAccept(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")

	inv, token, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, inviteTokenPrefix) || len(token) < len(inviteTokenPrefix)+22 {
		t.Fatalf("token %q: want the prefix and at least 128 bits", token)
	}
	if inv.Role != GrantMember || inv.By != inviteOwner || !inv.Created.Equal(t0) || !inv.Expires.Equal(t0.Add(7*24*time.Hour)) {
		t.Fatalf("made: %+v", inv)
	}

	// Only the hash is stored: no column holds the token.
	var hash string
	var found bool
	if err := db.pool.QueryRow(ctx, `SELECT token_hash, EXISTS (SELECT 1 FROM invites i WHERE strpos(i::text, $2) > 0)
		FROM invites WHERE id = $1`, inv.ID, token).Scan(&hash, &found); err != nil {
		t.Fatal(err)
	}
	if hash != inviteTokenHash(token) || found {
		t.Fatalf("stored hash %q (want the token's hash), token stored: %v", hash, found)
	}
	// A second invite has another token.
	if _, token2, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, inviteOwner, t0); err != nil || token2 == token {
		t.Fatalf("second invite: %v, same token: %v", err, token2 == token)
	}

	open, err := db.OpenInvites(ctx, levels.Org, org, t0)
	if err != nil || len(open) != 2 || open[0].ID != inv.ID {
		t.Fatalf("open: %+v, %v", open, err)
	}

	at := t0.Add(time.Hour)
	used, ch, err := db.AcceptInvite(ctx, token, testAccept(7, "4242", at))
	if err != nil {
		t.Fatal(err)
	}
	if used.ID != inv.ID || used.UsedBy != "7" || !used.UsedAt.Equal(at) {
		t.Fatalf("used: %+v", used)
	}
	want := GrantChange{By: inviteOwner, Level: levels.Org, LevelID: org, GranteeKind: GranteeAccount, Grantee: "7",
		CodeHost: "github.com", CodeHostUserID: "4242", NewRole: GrantMember, At: at}
	if ch != want {
		t.Fatalf("change: %+v, want %+v", ch, want)
	}
	grants, err := db.LevelGrants(ctx, levels.Org, org)
	if err != nil || len(grants) != 1 || grants[0].Grantee != "7" || grants[0].Role != GrantMember || grants[0].By != inviteOwner {
		t.Fatalf("grants: %+v, %v", grants, err)
	}
	open, err = db.OpenInvites(ctx, levels.Org, org, at)
	if err != nil || len(open) != 1 || open[0].ID == inv.ID {
		t.Fatalf("open after accepting: %+v, %v", open, err)
	}
}

// Two accepts of one invite at the same time give one grant: one succeeds
// and the other is refused as used (#4362).
func TestInviteAcceptOnceAtTheSameTime(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	_, token, err := db.MakeInvite(ctx, levels.Org, org, GrantAdmin, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}

	const n = 8
	errs := make([]error, n)
	var start, wg sync.WaitGroup
	start.Add(1)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			start.Wait()
			_, _, errs[i] = db.AcceptInvite(ctx, token, testAccept(int64(10+i), "u"+string(rune('a'+i)), t0.Add(time.Minute)))
		}()
	}
	start.Done()
	wg.Wait()
	ok := 0
	for _, err := range errs {
		switch {
		case err == nil:
			ok++
		case !errors.Is(err, ErrInviteUsed):
			t.Errorf("accept: %v, want ErrInviteUsed", err)
		}
	}
	grants, err := db.LevelGrants(ctx, levels.Org, org)
	if err != nil {
		t.Fatal(err)
	}
	if ok != 1 || len(grants) != 1 {
		t.Fatalf("%d accepts succeeded, %d grants: want 1 and 1", ok, len(grants))
	}
}

// Used, withdrawn, expired and unknown invites are refused, each in its
// own words, with no grant added; withdrawing only reaches the level's
// own open invites (#4362).
func TestInviteRefusals(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	other := OrgKey("github.com", "200")
	mk := func() (Invite, string) {
		t.Helper()
		inv, token, err := db.MakeInvite(ctx, levels.Project, "p1", GrantViewer, inviteOwner, t0)
		if err != nil {
			t.Fatal(err)
		}
		return inv, token
	}

	// Used.
	_, used := mk()
	if _, _, err := db.AcceptInvite(ctx, used, testAccept(7, "4242", t0)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AcceptInvite(ctx, used, testAccept(8, "4343", t0)); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("used: %v", err)
	}

	// Withdrawn: not by another level, then by its own.
	w, withdrawn := mk()
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, other, w.ID, inviteOwner, t0); err != nil || ok {
		t.Fatalf("withdraw from another level: %v, %v", ok, err)
	}
	got, ok, err := db.WithdrawInvite(ctx, levels.Project, "p1", w.ID, inviteOwner, t0.Add(time.Minute))
	if err != nil || !ok || !got.WithdrawnAt.Equal(t0.Add(time.Minute)) {
		t.Fatalf("withdraw: %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := db.WithdrawInvite(ctx, levels.Project, "p1", w.ID, inviteOwner, t0.Add(time.Minute)); err != nil || ok {
		t.Fatalf("withdraw again: %v, %v", ok, err)
	}
	if _, _, err := db.AcceptInvite(ctx, withdrawn, testAccept(9, "4444", t0.Add(time.Hour))); !errors.Is(err, ErrInviteWithdrawn) {
		t.Fatalf("withdrawn: %v", err)
	}

	// Expired: at exactly 7 days, and after.
	_, expired := mk()
	for _, at := range []time.Time{t0.Add(InviteLifetime), t0.Add(InviteLifetime + time.Hour)} {
		if _, _, err := db.AcceptInvite(ctx, expired, testAccept(9, "4444", at)); !errors.Is(err, ErrInviteExpired) {
			t.Fatalf("expired at %v: %v", at, err)
		}
	}
	if open, err := db.OpenInvites(ctx, levels.Project, "p1", t0.Add(InviteLifetime)); err != nil || len(open) != 0 {
		t.Fatalf("open after 7 days: %+v, %v", open, err)
	}

	// Unknown, empty, too long or a token of another kind.
	for _, tok := range []string{inviteTokenPrefix + "nope", "", strings.Repeat("a", 300), "mpx_" + strings.TrimPrefix(used, inviteTokenPrefix)} {
		if _, _, err := db.AcceptInvite(ctx, tok, testAccept(9, "4444", t0)); !errors.Is(err, ErrInviteUnknown) {
			t.Fatalf("unknown %q: %v", tok, err)
		}
	}
	// Not signed in.
	_, open := mk()
	if _, _, err := db.AcceptInvite(ctx, open, InviteAccept{At: t0}); err == nil {
		t.Fatal("accepted with no account")
	}

	grants, err := db.LevelGrants(ctx, levels.Project, "p1")
	if err != nil || len(grants) != 1 || grants[0].Grantee != "7" {
		t.Fatalf("grants: %+v, %v", grants, err)
	}
}

// An invite can't give Owner or a role that isn't one, can't be at a
// level grants aren't at, and the 21st open invite of a level is refused;
// used, withdrawn and expired ones don't count, and another level's
// don't either (#4362).
func TestInviteMakeRefusals(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")

	for _, role := range []string{GrantOwner, "Owner", "", "root"} {
		if _, tok, err := db.MakeInvite(ctx, levels.Org, org, role, inviteOwner, t0); err == nil || tok != "" {
			t.Fatalf("role %q: made", role)
		}
	}
	if _, _, err := db.MakeInvite(ctx, levels.Repo, "github.com:1", GrantViewer, inviteOwner, t0); err == nil {
		t.Fatal("made at a repository")
	}
	for _, by := range []Who{{}, {Login: "nobody"}, ServerWho} {
		if _, _, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, by, t0); err == nil {
			t.Fatalf("made by %+v", by)
		}
	}

	// One used, one withdrawn and one expired don't count against the 20.
	if _, _, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, inviteOwner, t0.Add(-8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	_, tok, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AcceptInvite(ctx, tok, testAccept(7, "4242", t0)); err != nil {
		t.Fatal(err)
	}
	w, _, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, org, w.ID, inviteOwner, t0); err != nil || !ok {
		t.Fatalf("withdraw: %v, %v", ok, err)
	}
	for i := range MaxOpenInvites {
		if _, _, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, inviteOwner, t0); err != nil {
			t.Fatalf("invite %d: %v", i+1, err)
		}
	}
	if _, tok, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, inviteOwner, t0); !errors.Is(err, ErrInvitesFull) || tok != "" {
		t.Fatalf("21st: %v", err)
	}
	if open, err := db.OpenInvites(ctx, levels.Org, org, t0); err != nil || len(open) != MaxOpenInvites {
		t.Fatalf("open: %d, %v", len(open), err)
	}
	// Another level has its own 20.
	if _, _, err := db.MakeInvite(ctx, levels.Project, "p1", GrantMember, inviteOwner, t0); err != nil {
		t.Fatal(err)
	}
	// Once one expires, there's room again.
	if _, _, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, inviteOwner, t0.Add(InviteLifetime)); err != nil {
		t.Fatalf("after they expire: %v", err)
	}
}

// Accepting never lowers a role: an Admin accepting a Viewer link keeps
// Admin and the link stays open; a Viewer accepting a Member link is
// raised to Member; a full level refuses a new grantee and leaves the
// link open (#4362).
func TestInviteAcceptKeepsHigherRoleAndFullLevel(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")

	if _, err := db.AddGrant(ctx, testGrant(org, 7, "4242", GrantAdmin, t0), GrantOwner); err != nil {
		t.Fatal(err)
	}
	_, viewer, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.AcceptInvite(ctx, viewer, testAccept(7, "4242", t0)); !errors.Is(err, ErrInviteHigherRole) {
		t.Fatalf("admin accepting a viewer link: %v", err)
	}
	if open, err := db.OpenInvites(ctx, levels.Org, org, t0); err != nil || len(open) != 1 {
		t.Fatalf("open after the refusal: %+v, %v", open, err)
	}

	if _, err := db.AddGrant(ctx, testGrant(org, 8, "4343", GrantViewer, t0), GrantOwner); err != nil {
		t.Fatal(err)
	}
	_, member, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	_, ch, err := db.AcceptInvite(ctx, member, testAccept(8, "4343", t0))
	if err != nil || ch.OldRole != GrantViewer || ch.NewRole != GrantMember {
		t.Fatalf("viewer accepting a member link: %+v, %v", ch, err)
	}

	// A full level: the grant is refused and the invite stays unused.
	for i := range MaxLevelGrants - 2 {
		if _, err := db.AddGrant(ctx, testGrant(org, int64(100+i), "x", GrantViewer, t0), GrantOwner); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := db.AcceptInvite(ctx, viewer, testAccept(9, "4444", t0)); !errors.Is(err, ErrGrantsFull) {
		t.Fatalf("full level: %v", err)
	}
	if open, err := db.OpenInvites(ctx, levels.Org, org, t0); err != nil || len(open) != 1 || open[0].UsedBy != "" {
		t.Fatalf("open after a full level: %+v, %v", open, err)
	}
}

// Making an invite removes the level's invites that ended more than 30
// days before, so a level's rows stay bounded (#4362).
func TestInviteOldOnesRemoved(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	if _, _, err := db.MakeInvite(ctx, levels.Project, "p1", GrantViewer, inviteOwner, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.MakeInvite(ctx, levels.Project, "p2", GrantViewer, inviteOwner, t0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.MakeInvite(ctx, levels.Project, "p1", GrantViewer, inviteOwner, t0.Add(InviteLifetime+inviteKeep+time.Hour)); err != nil {
		t.Fatal(err)
	}
	var p1, p2 int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE level_id = 'p1'), count(*) FILTER (WHERE level_id = 'p2') FROM invites`).Scan(&p1, &p2); err != nil {
		t.Fatal(err)
	}
	if p1 != 1 || p2 != 1 {
		t.Fatalf("rows: p1 %d (want 1), p2 %d (want 1, another level's)", p1, p2)
	}
}

// Making, withdrawing and accepting an invite are each in the level's
// audit log, by who did it; the accept names the level (#4364).
func TestInviteAudited(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme')`); err != nil {
		t.Fatal(err)
	}
	first, _, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, org, first.ID, Who{ID: "2", Login: "alex"}, t0); err != nil || !ok {
		t.Fatalf("withdraw: %v %v", ok, err)
	}
	// Withdrawing it again changes nothing and adds nothing.
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, org, first.ID, Who{ID: "2", Login: "alex"}, t0); err != nil || ok {
		t.Fatalf("withdraw again: %v %v", ok, err)
	}
	_, token, err := db.MakeInvite(ctx, levels.Org, org, GrantAdmin, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	accept := testAccept(7, "4242", t0.Add(time.Minute))
	accept.Login = "ana"
	used, _, err := db.AcceptInvite(ctx, token, accept)
	if err != nil || used.LevelName != "acme" {
		t.Fatalf("accept: %+v %v", used, err)
	}
	// A refused accept adds nothing.
	if _, _, err := db.AcceptInvite(ctx, token, accept); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("second accept: %v", err)
	}
	got := auditOf(t, db, levels.Ref{Kind: levels.Org, ID: org, Name: "acme"})
	want := []string{
		"invite accepted: Accepted an invite link from owner for the Admin role. (ana)",
		"invite made: Made an invite link for the Admin role, open for 7 days. (owner)",
		"invite withdrawn: Withdrew an invite link for the Viewer role made by owner. (alex)",
		"invite made: Made an invite link for the Viewer role, open for 7 days. (owner)",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A preview reads what an open invite gives without changing it: its
// level's name, its role and how many repositories its level has (an
// organization's that hold a place, a project's). A used, withdrawn,
// expired or unknown invite is refused as accepting it would be (#4615).
func TestInvitePreview(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	const project = "0190b7e4-0000-7000-8000-000000000001"
	for _, q := range []string{
		`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'Acme')`,
		`INSERT INTO org_repos (repo, org, taken) VALUES ('acme/app', 'acme', now()), ('acme/api', 'acme', now()), ('other/x', 'other', now())`,
		`INSERT INTO org_repos (repo, org, taken, freed) VALUES ('acme/old', 'acme', now(), now())`,
		`INSERT INTO projects (id, host, owner_id, name) VALUES ('` + project + `', 'github.com', '100', 'Mobile')`,
		`INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '1', '` + project + `', 'acme/app')`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	inv, token, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.PreviewInvite(ctx, token, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if got.Invite.ID != inv.ID || got.Invite.Role != GrantMember || got.Invite.LevelName != "Acme" || got.Repos != 2 || !got.ReposKnown {
		t.Fatalf("org preview: %+v", got)
	}
	// Nothing changed: it is still open, and accepting still works.
	if open, err := db.OpenInvites(ctx, levels.Org, org, t0.Add(time.Hour)); err != nil || len(open) != 1 {
		t.Fatalf("open after preview: %+v, %v", open, err)
	}
	if list, err := db.AuditFor(ctx, levels.Ref{Kind: levels.Org, ID: org}, 0); err != nil || len(list) != 1 {
		t.Fatalf("audit after preview (want only the invite made): %+v, %v", list, err)
	}

	_, ptoken, err := db.MakeInvite(ctx, levels.Project, project, GrantViewer, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.PreviewInvite(ctx, ptoken, t0); err != nil || got.Invite.LevelName != "Mobile" || got.Invite.Role != GrantViewer || got.Repos != 1 || !got.ReposKnown {
		t.Fatalf("project preview: %+v, %v", got, err)
	}
	// An organization whose name isn't stored: its repositories can't be
	// counted, which isn't 0.
	_, utoken, err := db.MakeInvite(ctx, levels.Org, OrgKey("github.com", "300"), GrantViewer, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.PreviewInvite(ctx, utoken, t0); err != nil || got.Invite.LevelName != "" || got.ReposKnown {
		t.Fatalf("unnamed organization: %+v, %v", got, err)
	}

	// Expired, then used, then unknown: each refused in its own words.
	if _, err := db.PreviewInvite(ctx, token, t0.Add(InviteLifetime)); !errors.Is(err, ErrInviteExpired) {
		t.Fatalf("expired: %v", err)
	}
	if _, _, err := db.AcceptInvite(ctx, token, testAccept(7, "4242", t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.PreviewInvite(ctx, token, t0.Add(2*time.Hour)); !errors.Is(err, ErrInviteUsed) {
		t.Fatalf("used: %v", err)
	}
	w, wtoken, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, inviteOwner, t0)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, org, w.ID, inviteOwner, t0); err != nil || !ok {
		t.Fatalf("withdraw: %v, %v", ok, err)
	}
	if _, err := db.PreviewInvite(ctx, wtoken, t0); !errors.Is(err, ErrInviteWithdrawn) {
		t.Fatalf("withdrawn: %v", err)
	}
	for _, tok := range []string{"", inviteTokenPrefix + "nope", strings.Repeat("a", 300), "mpx_" + strings.TrimPrefix(ptoken, inviteTokenPrefix)} {
		if _, err := db.PreviewInvite(ctx, tok, t0); !errors.Is(err, ErrInviteUnknown) {
			t.Fatalf("unknown %q: %v", tok, err)
		}
	}
}

// "Delete this organization's data" removes every invite link made at the
// organization and at its projects (a deleted one waiting for its 30 days
// included), open, used or withdrawn, and leaves another organization's
// alone (#4419).
func TestDeleteOrgInvites(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	live, err := db.MakeProject(ctx, "github.com", "7", "acme", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	gone, err := db.MakeProject(ctx, "github.com", "7", "acme", "Old", alice)
	if err != nil {
		t.Fatal(err)
	}
	others, err := db.MakeProject(ctx, "github.com", "8", "other", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	acme, other := OrgKey("github.com", "7"), OrgKey("github.com", "8")
	mkAt := func(level levels.Kind, id string) (Invite, string) {
		t.Helper()
		inv, token, err := db.MakeInvite(ctx, level, id, GrantMember, inviteOwner, now)
		if err != nil {
			t.Fatal(err)
		}
		return inv, token
	}
	// At acme: one open, one used, one withdrawn; one at each project.
	mkAt(levels.Org, acme)
	_, token := mkAt(levels.Org, acme)
	if _, _, err := db.AcceptInvite(ctx, token, testAccept(7, "4242", now)); err != nil {
		t.Fatal(err)
	}
	withdrawn, _ := mkAt(levels.Org, acme)
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, acme, withdrawn.ID, inviteOwner, now); err != nil || !ok {
		t.Fatalf("withdraw: %v %v", ok, err)
	}
	mkAt(levels.Project, live.ID)
	mkAt(levels.Project, gone.ID)
	if err := db.DeleteProject(ctx, gone.ID, bob); err != nil {
		t.Fatal(err)
	}
	mkAt(levels.Org, other)
	mkAt(levels.Project, others.ID)
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	rows, err := db.pool.Query(ctx, `SELECT level || ' ' || level_id FROM invites ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"org " + other, "project " + others.ID}; !slices.Equal(left, want) {
		t.Errorf("invites left: %v, want %v", left, want)
	}
}

// Delete my account leaves no invite link naming the person: their login
// goes from the ones they made (open, used or withdrawn) and their
// Mergepace account ID from the one they accepted, which stays used.
// Other people's invites are unchanged (#4419).
func TestDeleteAccountInvites(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	// octo is code host user 1, account 501; hubot is user 2, account 502.
	testIdentity(t, db, 501, "1", "x")
	testIdentity(t, db, 502, "2", "x")
	org := OrgKey("github.com", "100")
	octo, hubot := Who{ID: "1", Login: "octo"}, Who{ID: "2", Login: "hubot"}
	mk := func(by Who) (Invite, string) {
		t.Helper()
		inv, token, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, by, now)
		if err != nil {
			t.Fatal(err)
		}
		return inv, token
	}
	accept := func(token string, account int64, uid string) {
		t.Helper()
		if _, _, err := db.AcceptInvite(ctx, token, testAccept(account, uid, now)); err != nil {
			t.Fatal(err)
		}
	}
	// octo made an open one, one hubot accepted and one withdrawn; octo
	// accepted one of hubot's; hubot made one account 1 (not octo's: only
	// its code host ID is 1) accepted, and one open.
	mk(octo)
	_, t1 := mk(octo)
	accept(t1, 502, "2")
	w, _ := mk(octo)
	if _, ok, err := db.WithdrawInvite(ctx, levels.Org, org, w.ID, hubot, now); err != nil || !ok {
		t.Fatalf("withdraw: %v %v", ok, err)
	}
	_, t2 := mk(hubot)
	accept(t2, 501, "1")
	_, t3 := mk(hubot)
	accept(t3, 1, "77")
	mk(hubot)

	read := func() []string {
		t.Helper()
		rows, err := db.pool.Query(ctx, `SELECT by || ' ' || by_login || ' ' || COALESCE(used_by, '-') || ' ' || (used_at IS NOT NULL)::text FROM invites ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if _, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"1 " + DeletedAccount + " - false",
		"1 " + DeletedAccount + " 502 true",
		"1 " + DeletedAccount + " - false",
		"2 hubot  true",
		"2 hubot 1 true",
		"2 hubot - false",
	}
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("invites:\n got %q\nwant %q", got, want)
	}
	// The one octo accepted stays used.
	if _, _, err := db.AcceptInvite(ctx, t2, testAccept(502, "2", now)); !errors.Is(err, ErrInviteUsed) {
		t.Errorf("accepting the deleted account's invite again: %v, want ErrInviteUsed", err)
	}
	// Again: nothing more to do.
	if got, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil || got.Renamed != 0 {
		t.Errorf("again: %+v %v", got, err)
	}
	if got := read(); !slices.Equal(got, want) {
		t.Errorf("invites after again: %q", got)
	}
}

// Delete my account withdraws the invite links the person made that are
// still open, so accepting or looking at one is refused as withdrawn,
// with one audit line each by the server naming no one. Their used and
// expired links, and other people's open ones, are left as they were
// (#4758).
func TestDeleteAccountWithdrawsInvites(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	org := OrgKey("github.com", "100")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme')`); err != nil {
		t.Fatal(err)
	}
	testIdentity(t, db, 0, "1", "octo")
	testIdentity(t, db, 0, "2", "hubot")
	octo, hubot := Who{ID: "1", Login: "octo"}, Who{ID: "2", Login: "hubot"}
	mk := func(by Who, role string, at time.Time) string {
		t.Helper()
		_, token, err := db.MakeInvite(ctx, levels.Org, org, role, by, at)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	open := mk(octo, GrantAdmin, now)
	expired := mk(octo, GrantViewer, now.Add(-8*24*time.Hour))
	used := mk(octo, GrantViewer, now)
	if _, _, err := db.AcceptInvite(ctx, used, testAccept(502, "2", now)); err != nil {
		t.Fatal(err)
	}
	others := mk(hubot, GrantMember, now)

	got, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Invites != 1 {
		t.Errorf("open invites withdrawn: %d, want 1", got.Invites)
	}
	at := now.Add(time.Minute)
	if _, _, err := db.AcceptInvite(ctx, open, testAccept(503, "3", at)); !errors.Is(err, ErrInviteWithdrawn) {
		t.Errorf("accepting the deleted account's open link: %v, want ErrInviteWithdrawn", err)
	}
	if _, err := db.PreviewInvite(ctx, open, at); !errors.Is(err, ErrInviteWithdrawn) {
		t.Errorf("looking at the deleted account's open link: %v, want ErrInviteWithdrawn", err)
	}
	if _, _, err := db.AcceptInvite(ctx, expired, testAccept(503, "3", at)); err == nil {
		t.Error("the deleted account's expired link was accepted")
	}
	if _, _, err := db.AcceptInvite(ctx, used, testAccept(503, "3", at)); !errors.Is(err, ErrInviteUsed) {
		t.Errorf("the deleted account's used link: %v, want ErrInviteUsed", err)
	}
	var usedBy string
	if err := db.pool.QueryRow(ctx, `SELECT used_by FROM invites WHERE token_hash = $1 AND withdrawn_at IS NULL`, inviteTokenHash(used)).Scan(&usedBy); err != nil || usedBy != "502" {
		t.Errorf("the used link: used by %q, %v; want 502 and not withdrawn", usedBy, err)
	}
	if _, _, err := db.AcceptInvite(ctx, others, testAccept(503, "3", at)); err != nil {
		t.Errorf("hubot's open link: %v, want accepted", err)
	}
	audit := auditOf(t, db, levels.Ref{Kind: levels.Org, ID: org, Name: "acme"})
	var withdrawn []string
	for _, a := range audit {
		if strings.HasPrefix(a, "invite withdrawn: ") {
			withdrawn = append(withdrawn, a)
		}
	}
	if want := []string{"invite withdrawn: Withdrew an invite link for the Admin role: whoever made it deleted their account. (server)"}; !slices.Equal(withdrawn, want) {
		t.Errorf("withdrawn in the audit:\n got %q\nwant %q", withdrawn, want)
	}
	// Again: nothing more to do.
	if got, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil || got.Invites != 0 || got.Renamed != 0 {
		t.Errorf("again: %+v %v", got, err)
	}
	if n := len(auditOf(t, db, levels.Ref{Kind: levels.Org, ID: org, Name: "acme"})); n != len(audit) {
		t.Errorf("again added audit lines: %d, want %d", n, len(audit))
	}
}

// An invite link whose maker's account is gone by the time it would be
// saved (deleted after the request was signed in) is refused, with no
// link saved and nothing in the audit; so is one by a code host account
// that never signed in (#4772).
func TestMakeInviteMakerGone(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	org := OrgKey("github.com", "100")
	testIdentity(t, db, 0, "1", "octo")
	octo := Who{ID: "1", Login: "octo"}
	if _, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"}); err != nil {
		t.Fatal(err)
	}
	for _, by := range []Who{octo, {ID: "77", Login: "never"}} {
		if inv, token, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, by, now); !errors.Is(err, ErrInviteMakerGone) || token != "" || inv.ID != 0 {
			t.Errorf("made by %s: %+v %q %v, want ErrInviteMakerGone", by.Login, inv, token, err)
		}
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM invites) + (SELECT count(*) FROM audit)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("invites and audit lines saved: %d %v, want none", n, err)
	}
}

// Delete my account and Make an invite link by the same person at the same
// time never leave an open link made by them, whichever goes first
// (#4772): one made first is committed before the delete looks, and
// withdrawn by it; one made while the delete runs waits for it and is
// refused. Each order is forced with a lock the test holds, not sleeps.
func TestMakeInviteWhileAccountDeleted(t *testing.T) {
	t.Parallel()
	for _, makeFirst := range []bool{true, false} {
		t.Run(map[bool]string{true: "make first", false: "delete first"}[makeFirst], func(t *testing.T) {
			t.Parallel()
			db := testDB(t)
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			now := time.Now().UTC().Truncate(time.Second)
			org := OrgKey("github.com", "100")
			testIdentity(t, db, 0, "1", "octo")
			octo := Who{ID: "1", Login: "octo"}
			old, _, err := db.MakeInvite(ctx, levels.Org, org, GrantViewer, octo, now)
			if err != nil {
				t.Fatal(err)
			}
			// The test's lock stops the first one part-way, holding the
			// maker's account: MakeInvite on its level's invites lock,
			// DeleteAccount on the link octo made before.
			hold, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer hold.Rollback(ctx)
			if makeFirst {
				_, err = hold.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", invitesLockKey(levels.Org, org))
			} else {
				_, err = hold.Exec(ctx, "SELECT id FROM invites WHERE id = $1 FOR UPDATE", old.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			type made struct {
				inv Invite
				err error
			}
			makeDone, deleteDone := make(chan made, 1), make(chan error, 1)
			var finished atomic.Int32 // before the test lets them go: no lock held them
			mk := func() {
				inv, _, err := db.MakeInvite(ctx, levels.Org, org, GrantMember, octo, now)
				finished.Add(1)
				makeDone <- made{inv, err}
			}
			del := func() {
				_, err := db.DeleteAccount(ctx, Account{ID: 1, Login: "octo"})
				finished.Add(1)
				deleteDone <- err
			}
			first, second := del, mk
			if makeFirst {
				first, second = mk, del
			}
			go first()
			waitForLockWaits(ctx, t, db, 1, &finished)
			go second()
			waitForLockWaits(ctx, t, db, 2, &finished)
			if err := hold.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			m := <-makeDone
			if err := <-deleteDone; err != nil {
				t.Fatal(err)
			}
			if makeFirst {
				if m.err != nil {
					t.Fatalf("made first: %v, want made (and withdrawn)", m.err)
				}
				var withdrawn bool
				if err := db.pool.QueryRow(ctx, `SELECT withdrawn_at IS NOT NULL FROM invites WHERE id = $1`, m.inv.ID).Scan(&withdrawn); err != nil || !withdrawn {
					t.Errorf("the link made first: withdrawn %v %v, want withdrawn", withdrawn, err)
				}
			} else if !errors.Is(m.err, ErrInviteMakerGone) {
				t.Errorf("made while deleting: %+v %v, want ErrInviteMakerGone", m.inv, m.err)
			}
			var open int
			if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE by = '1' AND used_at IS NULL AND withdrawn_at IS NULL`).Scan(&open); err != nil || open != 0 {
				t.Errorf("open links by the deleted account: %d %v, want none", open, err)
			}
		})
	}
}

// waitForLockWaits waits, without sleeping, until n of the test
// database's connections wait for a lock. It stops the test at ctx's end,
// or once finished counts a call that ended without waiting.
func waitForLockWaits(ctx context.Context, t *testing.T, db *DB, n int, finished *atomic.Int32) {
	t.Helper()
	for {
		if finished.Load() > 0 {
			t.Fatalf("a call ended before %d lock waits: nothing held it", n)
		}
		var waiting int
		err := db.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiting)
		if err != nil {
			t.Fatalf("waiting for %d lock waits: %v", n, err)
		}
		if waiting >= n {
			return
		}
	}
}

// Invites sent by email are made all or none, each with its own link and
// its sealed address, which is gone once the invite is used, withdrawn or
// expired, or its maker's account is deleted; past each limit none is made
// (#655).
func TestEmailInvites(t *testing.T) {
	t.Parallel()
	db := inviteDB(t)
	ctx := context.Background()
	t0 := time.Now().UTC().Truncate(time.Second)
	ws, other, third := OrgKey("github.com", "100"), OrgKey("github.com", "200"), OrgKey("github.com", "300")
	sealed := func(n int) (out [][]byte) {
		for range n {
			out = append(out, []byte("sealed"))
		}
		return out
	}
	mk := func(level, workspace string, n int, by Who, at time.Time) ([]MadeInvite, error) {
		return db.MakeEmailInvites(ctx, levels.Org, level, GrantViewer, workspace, sealed(n), by, at)
	}
	addresses := func() (n int) {
		t.Helper()
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM invites WHERE address IS NOT NULL`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	withdrawAll := func(level string, at time.Time) {
		t.Helper()
		open, err := db.OpenInvites(ctx, levels.Org, level, at)
		if err != nil {
			t.Fatal(err)
		}
		for _, inv := range open {
			if string(inv.SealedAddress) != "sealed" {
				t.Errorf("an open invite's address is %q", inv.SealedAddress)
			}
			if _, ok, err := db.WithdrawInvite(ctx, levels.Org, level, inv.ID, inviteOwner, at); err != nil || !ok {
				t.Fatal(ok, err)
			}
		}
	}

	if _, err := mk(ws, ws, 0, inviteOwner, t0); err != invitemail.ErrNone {
		t.Errorf("none: %v", err)
	}
	if _, err := mk(ws, ws, invitemail.AtOnce+1, inviteOwner, t0); err != invitemail.ErrMany {
		t.Errorf("too many at once: %v", err)
	}
	made, err := mk(ws, ws, 3, inviteOwner, t0)
	if err != nil || len(made) != 3 || made[0].Token == made[1].Token {
		t.Fatalf("made %d, %v", len(made), err)
	}
	if _, _, err := db.AcceptInvite(ctx, made[0].Token, testAccept(502, "2", t0)); err != nil {
		t.Fatal(err)
	}
	if n := addresses(); n != 2 {
		t.Errorf("%d addresses after one joined, want 2", n)
	}
	if _, err := mk(ws, ws, 19, inviteOwner, t0); err != invitemail.NoRoom(18, MaxOpenInvites) {
		t.Errorf("no room: %v", err)
	}
	withdrawAll(ws, t0)
	if n := addresses(); n != 0 {
		t.Errorf("%d addresses after withdrawing", n)
	}

	// 3 went out, and withdrawing gives none back: 47 more fit in the day,
	// whichever level of the workspace they are for.
	for _, n := range []int{20, 20} {
		if _, err := mk(ws, ws, n, inviteOwner, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		withdrawAll(ws, t0.Add(time.Hour))
	}
	testIdentity(t, db, 0, "7", "seven")
	seven := Who{ID: "7", Login: "seven"}
	if _, err := mk(other, ws, 8, seven, t0.Add(2*time.Hour)); err != invitemail.ErrWorkspace {
		t.Errorf("past the workspace's day: %v", err)
	}
	if open, _ := db.OpenInvites(ctx, levels.Org, other, t0.Add(2*time.Hour)); len(open) != 0 {
		t.Errorf("%d were made anyway", len(open))
	}
	if _, err := mk(other, other, 8, inviteOwner, t0.Add(2*time.Hour)); err != invitemail.ErrPerson {
		t.Errorf("past the person's day: %v", err)
	}
	if _, err := mk(other, ws, 7, seven, t0.Add(2*time.Hour)); err != nil {
		t.Errorf("the last places: %v", err)
	}
	if _, err := mk(ws, ws, 1, seven, t0.Add(3*time.Hour)); err != invitemail.ErrWorkspace {
		t.Errorf("one past the last place: %v", err)
	}

	// Deleting the account clears its addresses, and its sends still count.
	if _, err := db.DeleteAccount(ctx, Account{ID: 7, Login: "seven"}); err != nil {
		t.Fatal(err)
	}
	if n := addresses(); n != 0 {
		t.Errorf("%d addresses after the account was deleted", n)
	}
	testIdentity(t, db, 0, "8", "eight")
	eight := Who{ID: "8", Login: "eight"}
	if _, err := mk(ws, ws, 1, eight, t0.Add(3*time.Hour)); err != invitemail.ErrWorkspace {
		t.Errorf("after the account was deleted: %v", err)
	}
	// A day later there is room again, and the clean-up clears what expired.
	later := t0.Add(27 * time.Hour)
	if _, err := mk(third, ws, 1, eight, later); err != nil {
		t.Errorf("a day later: %v", err)
	}
	if n, err := db.CleanInviteAddresses(ctx, later.Add(InviteLifetime-time.Second)); err != nil || n != 0 || addresses() != 1 {
		t.Errorf("while open: cleared %d, %v", n, err)
	}
	if n, err := db.CleanInviteAddresses(ctx, later.Add(InviteLifetime)); err != nil || n != 1 || addresses() != 0 {
		t.Errorf("once expired: cleared %d, %v", n, err)
	}
	var sends int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM invite_sends`).Scan(&sends); err != nil || sends != 0 {
		t.Errorf("%d old sends kept, %v", sends, err)
	}
}

// Two sends at the same time can't both take the day's last places.
func TestEmailInvitesAtTheSameTime(t *testing.T) {
	t.Parallel()
	// Six sends of 15 at once, each for its own level, race for the 50
	// places of a day: three fit. One workspace and one person; one
	// workspace and six people (the workspace's lock); one person and six
	// workspaces (the person's lock).
	for _, c := range []struct {
		name               string
		people, workspaces bool
		want               invitemail.Refusal
	}{
		{"one workspace, one person", false, false, invitemail.ErrWorkspace},
		{"one workspace, six people", true, false, invitemail.ErrWorkspace},
		{"one person, six workspaces", false, true, invitemail.ErrPerson},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			db := inviteDB(t)
			ctx := context.Background()
			now := time.Now().UTC()
			var made atomic.Int64
			var wg sync.WaitGroup
			for i := range 6 {
				by, ws := inviteOwner, OrgKey("github.com", "100")
				if c.people {
					by = Who{ID: strconv.Itoa(20 + i), Login: "p" + strconv.Itoa(i)}
					testIdentity(t, db, 0, by.ID, by.Login)
				}
				if c.workspaces {
					ws = OrgKey("github.com", strconv.Itoa(100+i))
				}
				wg.Go(func() {
					got, err := db.MakeEmailInvites(ctx, levels.Org, OrgKey("github.com", strconv.Itoa(500+i)), GrantViewer, ws,
						slices.Repeat([][]byte{[]byte("sealed")}, 15), by, now)
					if err != nil && err != c.want {
						t.Error(err)
					}
					made.Add(int64(len(got)))
				})
			}
			wg.Wait()
			if n := made.Load(); n != 45 {
				t.Errorf("%d invites made, want 45", n)
			}
		})
	}
}
