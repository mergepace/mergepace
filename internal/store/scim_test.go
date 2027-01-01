package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/scim"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// syncSite is workspace FABRIKAM with a company sign-in, kept in sync, and
// workspace Acme, without.
type syncSite struct {
	t       *testing.T
	db      *DB
	ws      string
	name    string
	other   string
	key     string
	now     time.Time
	sign    CompanySignIn
	account map[string]int64
}

var syncOwner = Who{ID: "7", Login: "owner"}

func newSyncSite(t *testing.T) *syncSite {
	t.Helper()
	s := &syncSite{t: t, db: testDB(t), now: time.Now().UTC().Truncate(time.Millisecond), account: map[string]int64{}}
	for _, name := range []string{"FABRIKAM", "Acme"} {
		o, err := s.db.MakeWorkspace(t.Context(), name, strings.ToLower(name), workspaces.Person{ID: "7", Login: "owner"})
		if err != nil {
			t.Fatal(err)
		}
		if name == "Acme" {
			s.other = o.ID
		} else {
			s.ws, s.name = o.ID, o.Name
		}
	}
	s.sign = companySignIn(t, companySealer(t), s.ws, "p1", "https://login.example.com", "t1")
	if _, err := s.db.SaveCompanySignIn(t.Context(), s.sign); err != nil {
		t.Fatal(err)
	}
	var err error
	if s.key, err = s.db.StartCompanySync(t.Context(), s.ws, syncOwner, s.now); err != nil {
		t.Fatal(err)
	}
	return s
}

// signIn signs subject in with the company, its token naming groups.
func (s *syncSite) signIn(subject string, groups ...string) error {
	s.t.Helper()
	id, err := s.db.SaveSignIn(s.t.Context(), auth.SavedSession{ID: "session-" + subject, Created: s.now, Expires: s.now.Add(time.Hour),
		Identity: auth.Identity{Provider: "p1", Issuer: "t1", Subject: subject, Display: subject},
		SignIns:  []access.SignIn{{Provider: "p1", Org: access.Org(s.ws, s.name), Tenant: "t1", At: s.now, Groups: groups}}}, 20)
	if err == nil {
		s.account[subject] = id
	}
	return err
}

// groups is what subject's session says their groups are; false: signed out.
func (s *syncSite) groups(subject string) ([]string, bool) {
	s.t.Helper()
	saved, ok, err := s.db.LoadSignIn(s.t.Context(), "session-"+subject, s.now)
	if err != nil {
		s.t.Fatal(err)
	}
	if !ok || len(saved.SignIns) == 0 {
		return nil, false
	}
	return saved.SignIns[0].Groups, true
}

func (s *syncSite) person(externalID string) scim.Person {
	s.t.Helper()
	p, err := s.db.SaveSyncPerson(s.t.Context(), s.ws, scim.Person{ExternalID: externalID, UserName: externalID + "@example.com", Name: strings.ToUpper(externalID), Active: true}, s.now)
	if err != nil {
		s.t.Fatal(err)
	}
	return p
}

func (s *syncSite) group(name string, members ...string) scim.Group {
	s.t.Helper()
	g, err := s.db.SaveSyncGroup(s.t.Context(), s.ws, scim.Group{Name: name}, scim.Members{Replace: true, Add: members}, s.now)
	if err != nil {
		s.t.Fatal(err)
	}
	return g
}

func (s *syncSite) give(account int64, role string) {
	s.t.Helper()
	g := testGrant(s.ws, account, "", role, s.now)
	g.CodeHostUserID = "9" + g.Grantee
	if _, err := s.db.AddGrant(s.t.Context(), g, GrantOwner); err != nil {
		s.t.Fatal(err)
	}
}

func (s *syncSite) audited(what string) int {
	return len(rolesRows(s.t, s.db, `SELECT summary FROM audit WHERE by_login = 'company sync' AND what = '`+what+`'`))
}

// Groups come from what the company sent, as it is now, never from what a
// sign-in carried.
func TestSyncedGroups(t *testing.T) {
	t.Parallel()
	s, ctx := newSyncSite(t), context.Background()
	ana := s.person("ana")
	eng := s.group("Engineering")
	s.group("Payroll", ana.ID)
	if _, err := s.db.GrantGroup(ctx, s.ws, "Engineering", GrantMember, syncOwner, s.now); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"ana", "stranger"} {
		if err := s.signIn(who, "Engineering"); err != nil {
			t.Fatal(err)
		}
		if got, ok := s.groups(who); !ok || len(got) != 0 {
			t.Errorf("%s has the token's groups %v (signed in %v)", who, got, ok)
		}
	}
	change := func(m scim.Members, want ...string) {
		t.Helper()
		if _, err := s.db.SaveSyncGroup(ctx, s.ws, eng, m, s.now); err != nil {
			t.Fatal(err)
		}
		// Payroll has no role, so it is nobody's to know.
		if got, _ := s.groups("ana"); !slices.Equal(got, want) {
			t.Errorf("after %+v: groups %v, want %v", m, got, want)
		}
	}
	change(scim.Members{Add: []string{ana.ID}}, "Engineering")
	change(scim.Members{Remove: []string{ana.ID}})
	change(scim.Members{Replace: true, Add: []string{ana.ID, ana.ID}}, "Engineering")
	if _, err := s.db.SaveSyncGroup(ctx, s.ws, eng, scim.Members{Add: []string{"01a2b2ef-86fd-7a0b-aa80-b54fcbc394df"}}, s.now); !errors.Is(err, scim.ErrNoSuchMember) {
		t.Errorf("an unknown member: %v", err)
	}

	// Renamed, it keeps its role; a new group with the old name gets none.
	eng.Name = "Builders"
	change(scim.Members{}, "Engineering")
	bob := s.person("bob")
	s.group("Engineering", bob.ID)
	if err := s.signIn("bob"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.groups("bob"); len(got) != 0 {
		t.Errorf("a new group took the old one's role: %v", got)
	}
	// Removed, its role goes, and one made again starts with none.
	if err := s.db.RemoveSyncGroup(ctx, s.ws, eng.ID, s.now); err != nil {
		t.Fatal(err)
	}
	if n := s.audited("role removed"); n != 1 {
		t.Errorf("%d audit rows for the group's role, want 1", n)
	}
	s.group("Builders", ana.ID)
	if got, _ := s.groups("ana"); len(got) != 0 {
		t.Errorf("a removed group's role lives on: %v", got)
	}

	// Sync off: groups come from sign-ins again.
	if off, err := s.db.StopCompanySync(ctx, s.ws, syncOwner); err != nil || !off {
		t.Fatalf("off: %v, %v", off, err)
	}
	if err := s.signIn("ana", "Engineering"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.groups("ana"); !slices.Equal(got, []string{"Engineering"}) {
		t.Errorf("sync off: %v", got)
	}
}

// Someone the company turns off is signed out, can't sign in and loses the
// role given here, but the last Owner's; turned on again, only groups are back.
func TestSyncedPersonLeaves(t *testing.T) {
	t.Parallel()
	s, ctx := newSyncSite(t), context.Background()
	ana, bob, cy := s.person("ana"), s.person("bob"), s.person("cy")
	s.group("Engineering", ana.ID, bob.ID)
	if _, err := s.db.GrantGroup(ctx, s.ws, "Engineering", GrantMember, syncOwner, s.now); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"ana", "bob", "cy"} {
		if err := s.signIn(who); err != nil {
			t.Fatal(err)
		}
	}
	s.give(s.account["ana"], GrantAdmin)
	s.give(s.account["bob"], GrantOwner)
	s.give(s.account["cy"], GrantOwner)
	if _, err := s.db.pool.Exec(ctx, `INSERT INTO oauth_grants (id, user_id, gen, created, expires, account_id, identity_id)
		SELECT 'app-' || subject, 0, 1, now(), now() + interval '1 day', account_id, id FROM identities WHERE provider_config = 'p1'`); err != nil {
		t.Fatal(err)
	}

	ana.Active = false
	if _, err := s.db.SaveSyncPerson(ctx, s.ws, ana, s.now); err != nil {
		t.Fatal(err)
	}
	if _, in := s.groups("ana"); in {
		t.Error("ana is still signed in")
	}
	if got := roleOf(t, s.db, s.account["ana"], s.ws); got != "" {
		t.Errorf("ana still has %q", got)
	}
	if got := rolesRows(t, s.db, `SELECT id FROM oauth_grants WHERE NOT ended ORDER BY id`); !slices.Equal(got, []string{"app-bob", "app-cy"}) {
		t.Errorf("agent apps still signed in: %v", got)
	}
	if err := s.signIn("ana"); !errors.Is(err, auth.ErrLeftCompany) {
		t.Errorf("ana signs in again: %v", err)
	}
	if _, in := s.groups("bob"); !in {
		t.Error("bob was signed out too")
	}
	ana.Active = true
	if _, err := s.db.SaveSyncPerson(ctx, s.ws, ana, s.now); err != nil {
		t.Fatal(err)
	}
	if err := s.signIn("ana"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.groups("ana"); !slices.Equal(got, []string{"Engineering"}) || roleOf(t, s.db, s.account["ana"], s.ws) != "" {
		t.Errorf("ana is back with groups %v and role %q", got, roleOf(t, s.db, s.account["ana"], s.ws))
	}

	// Turned off while another Owner is given too: the company never removes
	// an Owner, so both keep the role.
	cy.Active = false
	if _, err := s.db.SaveSyncPerson(ctx, s.ws, cy, s.now); err != nil {
		t.Fatal(err)
	}
	for _, who := range []string{"bob", "cy"} {
		if got := roleOf(t, s.db, s.account[who], s.ws); got != GrantOwner {
			t.Errorf("Owner %s has %q after cy was turned off", who, got)
		}
	}
	if n := s.audited("role kept"); n != 1 {
		t.Errorf("%d role kept entries after cy was turned off, want 1", n)
	}

	// Removed: an Owner keeps the role, never the sign-in.
	if err := s.db.RemoveSyncPerson(ctx, s.ws, bob.ID, s.now); err != nil {
		t.Fatal(err)
	}
	if got := roleOf(t, s.db, s.account["bob"], s.ws); got != GrantOwner || s.audited("role kept") != 2 {
		t.Errorf("the removed Owner has %q", got)
	}
	if _, err := s.db.SyncPerson(ctx, s.ws, bob.ID); !errors.Is(err, scim.ErrNotFound) {
		t.Errorf("a removed person: %v", err)
	}
	if kept := rolesRows(t, s.db, `SELECT coalesce(user_name, '') || name FROM company_people WHERE external_id = 'bob'`); !slices.Equal(kept, []string{""}) {
		t.Errorf("their name is kept: %q", kept)
	}
	if err := s.signIn("bob"); !errors.Is(err, auth.ErrLeftCompany) {
		t.Errorf("bob signs in again: %v", err)
	}
	if again := s.person("bob"); again.ID != bob.ID || !again.Active {
		t.Errorf("bob comes back as %+v", again)
	}
	if n := s.audited("left the company"); n != 3 {
		t.Errorf("%d left the company, want 3", n)
	}
}

// Another ID for a person is another sign-in: the old one's ends.
func TestSyncedPersonNewID(t *testing.T) {
	t.Parallel()
	s := newSyncSite(t)
	ana := s.person("ana")
	if err := s.signIn("ana"); err != nil {
		t.Fatal(err)
	}
	ana.ExternalID = "ana-2"
	if _, err := s.db.SaveSyncPerson(t.Context(), s.ws, ana, s.now); err != nil {
		t.Fatal(err)
	}
	if _, in := s.groups("ana"); in {
		t.Error("the old ID is still signed in")
	}
}

// A key reaches its own workspace, once: the one before it stops, and what
// belongs to another workspace can't be read or changed with it.
func TestCompanySyncKeys(t *testing.T) {
	t.Parallel()
	s, ctx := newSyncSite(t), context.Background()
	found := func(key string) string {
		t.Helper()
		ws, ok, err := s.db.SyncWorkspace(ctx, key, s.now)
		if err != nil || ok != (ws != "") {
			t.Fatal(ws, ok, err)
		}
		return ws
	}
	if got := found(s.key); got != s.ws {
		t.Errorf("the key's workspace %q", got)
	}
	if rows := rolesRows(t, s.db, `SELECT key_hash FROM company_sync`); len(rows) != 1 || strings.Contains(s.key, rows[0]) || rows[0] == s.key {
		t.Errorf("the key is kept as it is: %v", rows)
	}
	next, err := s.db.StartCompanySync(ctx, s.ws, syncOwner, s.now)
	if err != nil || found(s.key) != "" || found(next) != s.ws || found("") != "" || found("mpc_") != "" {
		t.Errorf("replaced: old %q, new %q, %v", found(s.key), found(next), err)
	}
	if _, err := s.db.StartCompanySync(ctx, s.other, syncOwner, s.now); !errors.Is(err, ErrSyncNeedsSignIn) {
		t.Errorf("no company sign-in: %v", err)
	}
	ana, eng := s.person("ana"), s.group("Engineering")
	if _, err := s.db.SyncPerson(ctx, s.other, ana.ID); !errors.Is(err, scim.ErrNotFound) {
		t.Errorf("another workspace reads ana: %v", err)
	}
	for what, err := range map[string]error{
		"removes ana":         s.db.RemoveSyncPerson(ctx, s.other, ana.ID, s.now),
		"removes Engineering": s.db.RemoveSyncGroup(ctx, s.other, eng.ID, s.now),
	} {
		if !errors.Is(err, scim.ErrNotFound) {
			t.Errorf("another workspace %s: %v", what, err)
		}
	}
	if _, err := s.db.SaveSyncPerson(ctx, s.ws, scim.Person{ExternalID: "x", UserName: "ANA@example.com", Active: true}, s.now); !errors.Is(err, scim.ErrTaken) {
		t.Errorf("a user name twice: %v", err)
	}
	c, on, err := s.db.CompanySyncOf(ctx, s.ws)
	if err != nil || !on || c.People != 1 || c.Groups != 1 || c.UsedAt.IsZero() || c.SetBy != syncOwner {
		t.Errorf("sync: %+v, %v, %v", c, on, err)
	}
	list, n, err := s.db.SyncPeople(ctx, s.ws, scim.Find{Attr: scim.ByUserName, Value: "Ana@Example.com"}, 0, 10)
	if err != nil || n != 1 || len(list) != 1 || list[0].ID != ana.ID {
		t.Errorf("found %v of %d, %v", list, n, err)
	}

	// Two tenants: which one a person is of can't be told.
	s.sign.Options["tenants"] = "t1\nt2"
	if _, err := s.db.SaveCompanySignIn(ctx, s.sign); err != nil {
		t.Fatal(err)
	}
	if _, on, _ := s.db.CompanySyncOf(ctx, s.ws); on || found(next) != "" {
		t.Error("another company's settings keep the old sync")
	}
	if _, err := s.db.StartCompanySync(ctx, s.ws, syncOwner, s.now); !errors.Is(err, ErrSyncTenants) {
		t.Errorf("two tenants: %v", err)
	}
	if got, err := s.db.LevelGrants(ctx, levels.Org, s.ws); err != nil || len(got) != 0 {
		t.Errorf("roles %v, %v", got, err)
	}
}

// Whom company sync's changes reach comes from what is saved (#1681): the
// code host accounts linked to each person's company sign-in, removed or
// not, and the workspace's code accounts; a person with none reaches
// nothing, and another workspace's people are never found.
func TestSyncLeaving(t *testing.T) {
	t.Parallel()
	s, ctx := newSyncSite(t), context.Background()
	ana, bo := s.person("ana"), s.person("bo")
	codeHostAndCompany(t, s.db, "s-ana", 501, "p1", "ana")
	for _, owner := range []string{"100", "200"} {
		if err := s.db.LinkWorkspaceSource(ctx, s.ws, workspaces.Account{Host: "github.com", OwnerID: owner}, workspaces.Person{ID: "7", Login: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'Acme')`); err != nil {
		t.Fatal(err)
	}
	want := SyncLeaving{Accounts: []int64{501}, Sources: []CodeAccount{{Key: "github.com:100", Login: "acme"}, {Key: "github.com:200"}}}
	check := func(what, workspace string, people []string, want SyncLeaving) {
		t.Helper()
		got, err := s.db.SyncLeaving(ctx, workspace, people)
		if err != nil || !slices.Equal(got.Accounts, want.Accounts) || !slices.Equal(got.Sources, want.Sources) {
			t.Errorf("%s: %+v %v, want %+v", what, got, err, want)
		}
	}
	check("ana", s.ws, []string{ana.ID, "not-an-id"}, want)
	check("bo, with no code host account", s.ws, []string{bo.ID}, SyncLeaving{})
	check("both", s.ws, []string{bo.ID, ana.ID}, want)
	check("another workspace", s.other, []string{ana.ID}, SyncLeaving{})
	check("no workspace", "nope", []string{ana.ID}, SyncLeaving{})
	if err := s.db.RemoveSyncPerson(ctx, s.ws, ana.ID, s.now); err != nil {
		t.Fatal(err)
	}
	check("ana removed", s.ws, []string{ana.ID}, want)
}

// A person given another externalId lost what the old one gave (#1749):
// the accounts that signed in with the old one are found by its FormerID,
// in this workspace only, and not by the person, whose new ID has none.
func TestSyncLeavingFormerID(t *testing.T) {
	t.Parallel()
	s, ctx := newSyncSite(t), context.Background()
	ana := s.person("ana")
	codeHostAndCompany(t, s.db, "s-ana", 501, "p1", "ana")
	if err := s.db.LinkWorkspaceSource(ctx, s.ws, workspaces.Account{Host: "github.com", OwnerID: "100"}, workspaces.Person{ID: "7", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	ana.ExternalID = "ana-2"
	if _, err := s.db.SaveSyncPerson(ctx, s.ws, ana, s.now); err != nil {
		t.Fatal(err)
	}
	check := func(what, workspace string, people []string, want ...int64) {
		t.Helper()
		got, err := s.db.SyncLeaving(ctx, workspace, people)
		if err != nil || !slices.Equal(got.Accounts, want) || (len(want) > 0) != (len(got.Sources) > 0) {
			t.Errorf("%s: %+v %v, want accounts %v", what, got, err, want)
		}
	}
	check("the person, by their new ID", s.ws, []string{ana.ID})
	check("the old ID", s.ws, []string{scim.FormerID("ana")}, 501)
	check("both", s.ws, []string{ana.ID, scim.FormerID("ana")}, 501)
	check("an ID nobody signed in with", s.ws, []string{scim.FormerID("nobody")})
	check("the old ID, in another workspace", s.other, []string{scim.FormerID("ana")})
}
