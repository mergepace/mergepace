package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/scim"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// testGrant is an account grant of role at the organization org, made to
// the code host account uid (account ID account).
func testGrant(org string, account int64, uid, role string, at time.Time) Grant {
	return Grant{Level: levels.Org, LevelID: org, GranteeKind: GranteeAccount, Grantee: fmt.Sprint(account),
		CodeHost: "github.com", CodeHostUserID: uid, Role: role,
		By: Who{ID: "1", Login: "owner"}, At: at}
}

// keepGrant puts g's row in db as it is, beside a role the grantee has under
// another key of the workspace: AddGrant leaves one, but roles given before
// it did may still be kept twice.
func keepGrant(t *testing.T, db *DB, g Grant) {
	t.Helper()
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO grants (`+grantCols+`) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		string(g.Level), g.LevelID, g.GranteeKind, g.Grantee, g.CodeHost, g.CodeHostUserID,
		g.ProviderConfig, g.Tenant, g.Role, g.By.ID, g.By.Login, g.At); err != nil {
		t.Fatal(err)
	}
}

// A grant is added, its role changed (one per grantee and level, the new
// role replacing the old), listed for its level and for its account, and
// removed; each write returns what the audit needs (#4361).
func TestGrantsAddChangeRemoveList(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")

	g := testGrant(org, 7, "4242", GrantMember, t0)
	ch, err := db.AddGrant(ctx, g, GrantOwner)
	if err != nil {
		t.Fatal(err)
	}
	want := GrantChange{By: g.By, Level: levels.Org, LevelID: org, GranteeKind: GranteeAccount, Grantee: "7",
		CodeHost: "github.com", CodeHostUserID: "4242", NewRole: GrantMember, At: t0}
	if ch != want {
		t.Fatalf("add: %+v, want %+v", ch, want)
	}

	// A new role replaces the old one: still one grant, the old role in
	// the change.
	g2 := g
	g2.Role, g2.By, g2.At = GrantAdmin, Who{ID: "2", Login: "other"}, t0.Add(time.Hour)
	ch, err = db.AddGrant(ctx, g2, GrantOwner)
	if err != nil {
		t.Fatal(err)
	}
	if ch.OldRole != GrantMember || ch.NewRole != GrantAdmin || ch.By != g2.By {
		t.Fatalf("change role: %+v", ch)
	}
	// A role change passed other identifiers: the row keeps its own, and
	// the change reports those stored (#4372).
	g3 := g2
	g3.Role, g3.CodeHost, g3.CodeHostUserID = GrantOwner, "gitlab.example", "9999"
	ch, err = db.AddGrant(ctx, g3, GrantOwner)
	if err != nil {
		t.Fatal(err)
	}
	if ch.CodeHost != "github.com" || ch.CodeHostUserID != "4242" || ch.OldRole != GrantAdmin || ch.NewRole != GrantOwner {
		t.Fatalf("change with other identifiers: %+v, want the stored github.com 4242", ch)
	}
	if ch, err = db.AddGrant(ctx, g2, GrantOwner); err != nil || ch.OldRole != GrantOwner || ch.NewRole != GrantAdmin {
		t.Fatalf("back to admin: %+v %v", ch, err)
	}
	list, err := db.LevelGrants(ctx, levels.Org, org)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Role != GrantAdmin || list[0].By != g2.By || !list[0].At.Equal(g2.At) ||
		list[0].CodeHostUserID != "4242" || list[0].CodeHost != "github.com" {
		t.Fatalf("level grants after the change: %+v", list)
	}
	// The same role again changes nothing.
	ch, err = db.AddGrant(ctx, g2, GrantOwner)
	if err != nil || ch.OldRole != GrantAdmin || ch.NewRole != GrantAdmin {
		t.Fatalf("same role again: %+v %v", ch, err)
	}

	// Another level and another account, for the lists.
	other := OrgKey("github.com", "101")
	pg := g
	pg.LevelID, pg.Role = other, GrantViewer
	if _, err := db.AddGrant(ctx, pg, GrantOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddGrant(ctx, testGrant(org, 8, "5000", GrantOwner, t0), GrantOwner); err != nil {
		t.Fatal(err)
	}
	group := Grant{Level: levels.Org, LevelID: org, GranteeKind: GranteeGroup, Grantee: "g-team",
		ProviderConfig: "entra", Tenant: "t1", Role: GrantMember, By: g.By, At: t0}
	if _, err := db.AddGrant(ctx, group, GrantOwner); err != nil {
		t.Fatal(err)
	}
	// A group's role change reports its stored provider and tenant too.
	group2 := group
	group2.Role, group2.ProviderConfig, group2.Tenant = GrantAdmin, "okta", "t2"
	if ch, err := db.AddGrant(ctx, group2, GrantOwner); err != nil || ch.ProviderConfig != "entra" || ch.Tenant != "t1" {
		t.Fatalf("group change with another provider: %+v %v, want the stored entra t1", ch, err)
	}
	if _, err := db.AddGrant(ctx, group, GrantOwner); err != nil {
		t.Fatal(err)
	}
	list, err = db.LevelGrants(ctx, levels.Org, org)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Grantee != "7" || list[1].Grantee != "8" || list[2].Grantee != "g-team" ||
		list[2].ProviderConfig != "entra" || list[2].Tenant != "t1" {
		t.Fatalf("level grants: %+v", list)
	}

	// An account's grants on several levels; another level of the same
	// kind isn't read.
	refs := []levels.Ref{{Kind: levels.Org, ID: org}, {Kind: levels.Org, ID: other}, {Kind: levels.Org, ID: OrgKey("github.com", "102")}}
	mine, err := db.AccountGrants(ctx, 7, refs)
	if err != nil {
		t.Fatal(err)
	}
	if len(mine) != 2 || mine[0].LevelID != org || mine[0].Role != GrantAdmin ||
		mine[1].LevelID != other || mine[1].Role != GrantViewer {
		t.Fatalf("account grants: %+v", mine)
	}
	if mine, err := db.AccountGrants(ctx, 7, refs[2:]); err != nil || len(mine) != 0 {
		t.Fatalf("account grants on a level without one: %+v %v", mine, err)
	}
	if mine, err := db.AccountGrants(ctx, 9, refs); err != nil || len(mine) != 0 {
		t.Fatalf("another account's grants: %+v %v", mine, err)
	}

	// Remove: the change says the role it had.
	by := Who{ID: "3", Login: "remover"}
	ch, ok, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, "7", by, t0.Add(2*time.Hour), GrantOwner)
	if err != nil || !ok {
		t.Fatalf("remove: %v %v", ok, err)
	}
	if ch.OldRole != GrantAdmin || ch.NewRole != "" || ch.By != by || ch.Grantee != "7" || ch.CodeHostUserID != "4242" {
		t.Fatalf("remove change: %+v", ch)
	}
	if _, ok, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, "7", by, t0, GrantOwner); err != nil || ok {
		t.Fatalf("removing it again: %v %v", ok, err)
	}
	mine, err = db.AccountGrants(ctx, 7, refs)
	if err != nil || len(mine) != 1 || mine[0].LevelID != other {
		t.Fatalf("account grants after the remove: %+v %v", mine, err)
	}
}

// A project takes no role and no invite (#808): every read and write of
// one there is refused with the design's sentence, and nothing is saved;
// a value the database holds at a project is refused too.
func TestProjectTakesNoRole(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	const proj = "0190a1b2-0000-7000-8000-000000000001"
	g := testGrant(OrgKey("github.com", "100"), 7, "4242", GrantViewer, t0)
	g.Level, g.LevelID = levels.Group, proj
	by := Who{ID: "1", Login: "owner"}
	for what, err := range map[string]error{
		"add": func() error { _, err := db.AddGrant(ctx, g, GrantOwner); return err }(),
		"remove": func() error {
			_, _, err := db.RemoveGrant(ctx, levels.Group, proj, GranteeAccount, "7", by, t0, GrantOwner)
			return err
		}(),
		"list": func() error { _, err := db.LevelGrants(ctx, levels.Group, proj); return err }(),
		"account": func() error {
			_, err := db.AccountGrants(ctx, 7, []levels.Ref{{Kind: levels.Group, ID: proj}})
			return err
		}(),
		"invite":       func() error { _, _, err := db.MakeInvite(ctx, levels.Group, proj, GrantViewer, by, t0); return err }(),
		"open invites": func() error { _, err := db.OpenInvites(ctx, levels.Group, proj, t0); return err }(),
		"withdraw":     func() error { _, _, err := db.WithdrawInvite(ctx, levels.Group, proj, 1, by, t0); return err }(),
		"email invites": func() error {
			_, err := db.MakeEmailInvites(ctx, levels.Group, proj, GrantViewer, "w", [][]byte{{1}}, by, t0, nil)
			return err
		}(),
	} {
		if !errors.Is(err, ErrProjectNoRoles) {
			t.Errorf("%s at a project: %v, want %v", what, err, ErrProjectNoRoles)
		}
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
		VALUES ('project', $1, 'account', '7', 'github.com', '4242', 'viewer', '1', now())`, proj); err == nil {
		t.Error("the database took a grant at a project")
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO invites (level, level_id, role, token_hash, by, created, expires)
		VALUES ('project', $1, 'viewer', 'h', '1', now(), now())`, proj); err == nil {
		t.Error("the database took an invite at a project")
	}
}

// The 201st grant at a level is refused in plain words; changing the role
// of one already there, and a grant at another level, still work.
func TestGrantsLevelLimit(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	for i := 1; i <= MaxLevelGrants; i++ {
		if _, err := db.AddGrant(ctx, testGrant(org, int64(i), fmt.Sprint(1000+i), GrantViewer, t0), GrantOwner); err != nil {
			t.Fatalf("grant %d: %v", i, err)
		}
	}
	_, err := db.AddGrant(ctx, testGrant(org, MaxLevelGrants+1, "9999", GrantViewer, t0), GrantOwner)
	if !errors.Is(err, ErrGrantsFull) {
		t.Fatalf("the %dth grant: %v, want ErrGrantsFull", MaxLevelGrants+1, err)
	}
	if !strings.Contains(err.Error(), "200") || !strings.Contains(err.Error(), "Remove someone first") {
		t.Fatalf("the refusal doesn't say what to do: %q", err)
	}
	if ch, err := db.AddGrant(ctx, testGrant(org, 1, "1001", GrantMember, t0), GrantOwner); err != nil || ch.OldRole != GrantViewer {
		t.Fatalf("changing a role at a full level: %+v %v", ch, err)
	}
	if _, err := db.AddGrant(ctx, testGrant(OrgKey("github.com", "200"), MaxLevelGrants+1, "9999", GrantViewer, t0), GrantOwner); err != nil {
		t.Fatalf("a grant at another level: %v", err)
	}
	list, err := db.LevelGrants(ctx, levels.Org, org)
	if err != nil || len(list) != MaxLevelGrants {
		t.Fatalf("level grants: %d %v", len(list), err)
	}
}

// An unknown role, level kind or grantee kind, a login without its code
// host ID, or no one who made it is refused, and nothing is saved (fail
// closed). Reading or removing at a level kind grants can't be at is
// refused too.
func TestGrantsRefused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	ok := testGrant(org, 7, "4242", GrantMember, t0)
	cases := map[string]func(g *Grant){
		"unknown role":          func(g *Grant) { g.Role = "superuser" },
		"role in capitals":      func(g *Grant) { g.Role = "Admin" },
		"no role":               func(g *Grant) { g.Role = "" },
		"repository level":      func(g *Grant) { g.Level = levels.Repo },
		"server level":          func(g *Grant) { g.Level, g.LevelID = levels.Server, "server" },
		"unknown level":         func(g *Grant) { g.Level = "team" },
		"no level key":          func(g *Grant) { g.LevelID = "" },
		"unknown grantee kind":  func(g *Grant) { g.GranteeKind = "login" },
		"account not an ID":     func(g *Grant) { g.Grantee = "octocat" },
		"account zero":          func(g *Grant) { g.Grantee = "0" },
		"account padded":        func(g *Grant) { g.Grantee = "007" },
		"login without host ID": func(g *Grant) { g.CodeHostUserID = "" },
		"no code host":          func(g *Grant) { g.CodeHost = "" },
		"account with provider": func(g *Grant) { g.ProviderConfig = "entra" },
		"group without provider": func(g *Grant) {
			g.GranteeKind, g.Grantee, g.CodeHost, g.CodeHostUserID = GranteeGroup, "g1", "", ""
		},
		"group with code host account": func(g *Grant) {
			g.GranteeKind, g.Grantee, g.ProviderConfig = GranteeGroup, "g1", "entra"
		},
		"no one made it":    func(g *Grant) { g.By = Who{} },
		"login only by":     func(g *Grant) { g.By = Who{Login: "owner"} },
		"made as server":    func(g *Grant) { g.By = ServerWho },
		"no time":           func(g *Grant) { g.At = time.Time{} },
		"long code host ID": func(g *Grant) { g.CodeHostUserID = strings.Repeat("1", maxGrantField+1) },
	}
	for name, change := range cases {
		g := ok
		change(&g)
		if _, err := db.AddGrant(ctx, g, GrantOwner); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	list, err := db.LevelGrants(ctx, levels.Org, org)
	if err != nil || len(list) != 0 {
		t.Fatalf("refused grants were saved: %+v %v", list, err)
	}

	// The table refuses them too, should a write skip the checks.
	if _, err := db.pool.Exec(ctx, `INSERT INTO grants (`+grantCols+`) VALUES ('org', $1, 'account', '7', 'github.com', '4242', '', '', 'superuser', '1', 'owner', $2)`, org, t0); err == nil {
		t.Error("the table took an unknown role")
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO grants (`+grantCols+`) VALUES ('repo', $1, 'account', '7', 'github.com', '4242', '', '', 'member', '1', 'owner', $2)`, org, t0); err == nil {
		t.Error("the table took a repository level")
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO grants (`+grantCols+`) VALUES ('org', $1, 'account', '7', '', '', '', '', 'member', '1', 'owner', $2)`, org, t0); err == nil {
		t.Error("the table took an account grant without its code host ID")
	}

	if _, err := db.AddGrant(ctx, ok, GrantOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.LevelGrants(ctx, levels.Repo, org); err == nil {
		t.Error("listed grants at a repository level")
	}
	if _, err := db.AccountGrants(ctx, 7, []levels.Ref{{Kind: levels.Org, ID: org}, {Kind: "team", ID: org}}); err == nil {
		t.Error("read an account's grants with an unknown level kind")
	}
	if _, err := db.AccountGrants(ctx, 0, []levels.Ref{{Kind: levels.Org, ID: org}}); err == nil {
		t.Error("read grants for no account")
	}
	if _, err := db.AccountGrants(ctx, 7, make([]levels.Ref, MaxGrantLevels+1)); err == nil {
		t.Error("read grants on too many levels")
	}
	for name, remove := range map[string]func() error{
		"unknown level": func() error {
			_, _, err := db.RemoveGrant(ctx, "team", org, GranteeAccount, "7", ok.By, t0, GrantOwner)
			return err
		},
		"unknown grantee kind": func() error {
			_, _, err := db.RemoveGrant(ctx, levels.Org, org, "login", "7", ok.By, t0, GrantOwner)
			return err
		},
		"no one": func() error {
			_, _, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, "7", Who{}, t0, GrantOwner)
			return err
		},
		"server": func() error {
			_, _, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, "7", ServerWho, t0, GrantOwner)
			return err
		},
	} {
		if remove() == nil {
			t.Errorf("remove with %s: no error", name)
		}
	}
	if list, err := db.LevelGrants(ctx, levels.Org, org); err != nil || len(list) != 1 {
		t.Fatalf("a refused remove removed: %+v %v", list, err)
	}
}

// auditOf is the level's audit entries, newest first, as "what: summary
// (by login)".
func auditOf(t *testing.T, db *DB, ref levels.Ref) []string {
	t.Helper()
	list, err := db.AuditFor(context.Background(), ref, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, a := range list {
		if a.Level.Name != ref.Name {
			t.Errorf("entry %q names the level %q, want %q", a.Summary, a.Level.Name, ref.Name)
		}
		out = append(out, a.What+": "+a.Summary+" ("+a.By.Login+")")
	}
	return out
}

// Each role given, changed and removed is in the level's audit log, with
// who did it and the person's name; giving the role someone already has
// adds nothing (#4364).
func TestGrantsAudited(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme')`); err != nil {
		t.Fatal(err)
	}
	ana, err := db.SaveSignIn(ctx, session("ana", 42, "ana", t0), 20)
	if err != nil {
		t.Fatal(err)
	}
	g := testGrant(org, ana, "42", GrantMember, t0)
	steps := []func() error{
		func() error { _, err := db.AddGrant(ctx, g, GrantOwner); return err },
		func() error { _, err := db.AddGrant(ctx, g, GrantOwner); return err }, // the same role: nothing new
		func() error { g.Role = GrantAdmin; _, err := db.AddGrant(ctx, g, GrantOwner); return err },
		func() error {
			_, ok, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, g.Grantee, Who{ID: "2", Login: "alex"}, t0, GrantOwner)
			if err == nil && !ok {
				err = errors.New("nothing removed")
			}
			return err
		},
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}
	got := auditOf(t, db, levels.Ref{Kind: levels.Org, ID: org, Name: "acme"})
	want := []string{
		"role removed: Removed ana's Admin role. (alex)",
		"role changed: Changed ana's role from Member to Admin. (owner)",
		"role given: Gave ana the Member role. (owner)",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("audit:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// A writer who may change only Member and Viewer can't give Admin, nor
// change or remove an Owner's grant: refused with ErrGrantAbove, the grant
// left as it was and nothing in the audit log (#4364).
func TestGrantsMayChangeUpTo(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)
	org := OrgKey("github.com", "100")
	if _, err := db.AddGrant(ctx, testGrant(org, 7, "4242", GrantAdmin, t0), GrantMember); !errors.Is(err, ErrGrantAbove) {
		t.Fatalf("an Admin role by someone who may give Member: %v", err)
	}
	if _, err := db.AddGrant(ctx, testGrant(org, 7, "4242", GrantViewer, t0), ""); !errors.Is(err, ErrGrantAbove) {
		t.Fatalf("no highest role: %v", err)
	}
	if _, err := db.AddGrant(ctx, testGrant(org, 8, "4343", GrantOwner, t0), GrantOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddGrant(ctx, testGrant(org, 8, "4343", GrantViewer, t0), GrantMember); !errors.Is(err, ErrGrantAbove) {
		t.Fatalf("lowering an Owner: %v", err)
	}
	if _, ok, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, "8", Who{ID: "2", Login: "alex"}, t0, GrantMember); !errors.Is(err, ErrGrantAbove) || ok {
		t.Fatalf("removing an Owner: %v %v", ok, err)
	}
	if _, ok, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, "8", Who{ID: "2", Login: "alex"}, t0, "boss"); err == nil || ok {
		t.Fatalf("removing with an unknown highest role: %v %v", ok, err)
	}
	list, err := db.LevelGrants(ctx, levels.Org, org)
	if err != nil || len(list) != 1 || list[0].Role != GrantOwner {
		t.Fatalf("grants after refusals: %+v %v", list, err)
	}
	if got := auditOf(t, db, levels.Ref{Kind: levels.Org, ID: org}); len(got) != 1 {
		t.Fatalf("audit after refusals: %q, want only the Owner given", got)
	}
}

// An organization is one level for grants however many code accounts are
// linked to it: a grant kept under one code account's key counts when the
// organization is asked about through another's, or by its ID, returned
// under the key asked, the highest role once; a code account linked to
// another organization, or to none, doesn't get it.
func TestAccountGrantsThroughTheOrganization(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: "1", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.MakeWorkspace(ctx, "Acme", "acme", workspaces.Person{ID: "1", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	gh, gl, acme := OrgKey("github.com", "100"), OrgKey("gitlab.example", "7"), OrgKey("github.com", "300")
	for _, l := range []struct {
		org, host, id string
	}{{o.ID, "github.com", "100"}, {o.ID, "gitlab.example", "7"}, {other.ID, "github.com", "300"}} {
		if err := db.LinkWorkspaceSource(ctx, l.org, workspaces.Account{Host: l.host, OwnerID: l.id}, workspaces.Person{ID: "1", Login: "owner"}); err != nil {
			t.Fatal(err)
		}
	}
	keepGrant(t, db, testGrant(gh, 7, "4242", GrantMember, t0))
	keepGrant(t, db, testGrant(gl, 7, "4242", GrantAdmin, t0))
	for _, key := range []string{gh, gl, o.ID} {
		got, err := db.AccountGrants(ctx, 7, []levels.Ref{{Kind: levels.Org, ID: key}})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].LevelID != key || got[0].Role != GrantAdmin {
			t.Errorf("asked by %s: %+v, want one Admin grant under %s", key, got, key)
		}
	}
	for _, key := range []string{acme, OrgKey("github.com", "999")} {
		if got, err := db.AccountGrants(ctx, 7, []levels.Ref{{Kind: levels.Org, ID: key}}); err != nil || len(got) != 0 {
			t.Errorf("asked by %s: %+v, %v; want none", key, got, err)
		}
	}
	// Disconnecting a code account takes no one's role (#1432): they stay on
	// the workspace, and none goes with the account.
	if err := db.UnlinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "gitlab.example", OwnerID: "7"}, workspaces.Person{ID: "1", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := db.AccountGrants(ctx, 7, []levels.Ref{{Kind: levels.Org, ID: gh}}); len(got) != 1 || got[0].Role != GrantAdmin {
		t.Errorf("after disconnecting the other code account: %+v, want the Admin role kept", got)
	}
	if got, _ := db.AccountGrants(ctx, 7, []levels.Ref{{Kind: levels.Org, ID: gl}}); len(got) != 0 {
		t.Errorf("on the disconnected code account: %+v, want no role", got)
	}
}

// CodeHostGrants says whether a code host account has an account grant at
// a workspace, of any role, and what the workspace's group roles say of it
// (#1366, #1639: with no company sign-in, nothing can be told); a grant elsewhere, or to another account, doesn't count,
// and a removed one no longer does.
func TestCodeHostGrants(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	org, other := OrgKey("github.com", "100"), OrgKey("github.com", "200")
	if _, err := db.AddGrant(ctx, testGrant(org, 7, "4242", GrantViewer, t0), GrantOwner); err != nil {
		t.Fatal(err)
	}
	if _, err := db.AddGrant(ctx, testGrant(other, 8, "5000", GrantAdmin, t0), GrantOwner); err != nil {
		t.Fatal(err)
	}
	check := func(key string, uid int64, wantAccount bool, wantGroups GroupRole) {
		t.Helper()
		account, groups, err := db.CodeHostGrants(ctx, key, "github.com", uid)
		if err != nil || account != wantAccount || groups != wantGroups {
			t.Errorf("%s %d: account %v groups %v (%v), want %v %v", key, uid, account, groups, err, wantAccount, wantGroups)
		}
	}
	check(org, 4242, true, NoGroupRoles)
	check(org, 5000, false, NoGroupRoles) // a grant at another workspace
	check(other, 5000, true, NoGroupRoles)
	if a, _, err := db.CodeHostGrants(ctx, org, "gitlab.example", 4242); err != nil || a {
		t.Errorf("another code host's account counted: %v %v", a, err)
	}
	group := Grant{Level: levels.Org, LevelID: org, GranteeKind: GranteeGroup, Grantee: "g-team",
		ProviderConfig: "entra", Tenant: "t1", Role: GrantMember, By: Who{ID: "1", Login: "owner"}, At: t0}
	if _, err := db.AddGrant(ctx, group, GrantOwner); err != nil {
		t.Fatal(err)
	}
	check(org, 5000, false, GroupsUnknown)
	if _, ok, err := db.RemoveGrant(ctx, levels.Org, org, GranteeAccount, "7", Who{ID: "1", Login: "owner"}, t0, GrantOwner); err != nil || !ok {
		t.Fatal(ok, err)
	}
	check(org, 4242, false, GroupsUnknown)
	if _, _, err := db.CodeHostGrants(ctx, org, "github.com", 0); err == nil {
		t.Error("no account ID: no error")
	}
}

// codeHostAndCompany is a person signed in with the code host as uid (a
// session sess of their own), whose account also has an identity through
// the company sign-in provider with subject: that identity's ID.
func codeHostAndCompany(t *testing.T, db *DB, sess string, uid int64, provider, subject string) int64 {
	t.Helper()
	ctx := context.Background()
	account, err := db.SaveSignIn(ctx, session(sess, uid, fmt.Sprint("user", uid), time.Now().UTC()), 20)
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO identities (account_id, provider_config, issuer, subject, display, linked_at)
		VALUES ($1, $2, 'https://login.example.com', $3, $3, now()) RETURNING id`, account, provider, subject).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// checkGroupRole fails unless CodeHostGrants says want of uid's groups at
// the workspace whose code account's key is key, with no account grant.
func checkGroupRole(t *testing.T, db *DB, key string, uid int64, want GroupRole, what string) {
	t.Helper()
	account, groups, err := db.CodeHostGrants(context.Background(), key, "github.com", uid)
	if err != nil || account || groups != want {
		t.Errorf("%s: account %v, groups %v (%v), want %v", what, account, groups, err, want)
	}
}

// In a workspace that gives a company group a role (#1639), a person counts
// as in it only when the group is among the groups their newest company
// sign-in carried, kept beyond the session; a later sign-in without it, or
// one in another tenant, says they aren't; nothing kept for them (no
// company sign-in, no account) can't be told. A workspace with no group
// roles says so for everyone.
func TestCodeHostGrantsGroupRoles(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	owner := Who{ID: "7", Login: "owner"}
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: "100"}, workspaces.Person{ID: "7", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	key := OrgKey("github.com", "100")
	if _, err := db.SaveCompanySignIn(ctx, companySignIn(t, companySealer(t), o.ID, "p-fab", "https://login.example.com", "t1")); err != nil {
		t.Fatal(err)
	}
	checkGroupRole(t, db, key, 501, NoGroupRoles, "no group roles")
	ana := codeHostAndCompany(t, db, "s-ana", 501, "p-fab", "ana")
	at := time.Date(2100, 1, 1, 9, 0, 0, 0, time.UTC)
	signIn := func(sess string, identity int64, at time.Time, tenant string, groups ...string) {
		t.Helper()
		if err := db.SaveSessionSignIn(ctx, sess, identity, access.SignIn{Provider: "p-fab", Org: access.Org(o.ID, o.Name), Tenant: tenant, At: at, Groups: groups}); err != nil {
			t.Fatal(err)
		}
	}
	signIn("s-ana", ana, at, "t1", "g-team", "g-other")
	if _, err := db.GrantGroup(ctx, o.ID, "g-team", GrantMember, owner, at); err != nil {
		t.Fatal(err)
	}
	checkGroupRole(t, db, key, 501, InRoleGroup, "in the group")
	checkGroupRole(t, db, o.ID, 501, InRoleGroup, "asked by the workspace's ID")
	checkGroupRole(t, db, key, 502, GroupsUnknown, "no account")
	codeHostAndCompany(t, db, "s-bo", 503, "p-other", "bo")
	checkGroupRole(t, db, key, 503, GroupsUnknown, "never signed in with the company")

	db.DeleteSignIn(ctx, "s-ana")
	checkGroupRole(t, db, key, 501, InRoleGroup, "after the session ended")
	if _, err := db.SaveSignIn(ctx, session("s-ana2", 501, "user501", time.Now().UTC()), 20); err != nil {
		t.Fatal(err)
	}
	signIn("s-ana2", ana, at.Add(time.Hour), "t1", "g-other")
	checkGroupRole(t, db, key, 501, NotInRoleGroup, "a sign-in without the group")
	signIn("s-ana2", ana, at.Add(time.Minute), "t1", "g-team")
	checkGroupRole(t, db, key, 501, NotInRoleGroup, "an older sign-in came late")
	signIn("s-ana2", ana, at.Add(2*time.Hour), "t2", "g-team")
	checkGroupRole(t, db, key, 501, NotInRoleGroup, "the group of another tenant")
	signIn("s-ana2", ana, at.Add(3*time.Hour), "t1", "g-team")
	checkGroupRole(t, db, key, 501, InRoleGroup, "in it again")

	if _, err := db.RemoveGroupGrant(ctx, o.ID, "g-team", owner, at); err != nil {
		t.Fatal(err)
	}
	checkGroupRole(t, db, key, 501, NoGroupRoles, "the group's role removed")
}

// While the company keeps its people in sync, a person's groups are the
// ones it sent, whatever a sign-in carried: in a group with a role, in
// none, turned off, or never sent (signs in with no group) (#1639).
func TestCodeHostGrantsSyncedGroupRoles(t *testing.T) {
	t.Parallel()
	s, ctx := newSyncSite(t), context.Background()
	if err := s.db.LinkWorkspaceSource(ctx, s.ws, workspaces.Account{Host: "github.com", OwnerID: "100"}, workspaces.Person{ID: "7", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	key := OrgKey("github.com", "100")
	ana := s.person("ana")
	eng := s.group("Engineering", ana.ID)
	if _, err := s.db.GrantGroup(ctx, s.ws, "Engineering", GrantMember, syncOwner, s.now); err != nil {
		t.Fatal(err)
	}
	codeHostAndCompany(t, s.db, "s-ana", 601, "p1", "ana")
	checkGroupRole(t, s.db, key, 601, InRoleGroup, "in the group the company sent")
	codeHostAndCompany(t, s.db, "s-cy", 602, "p1", "cy")
	checkGroupRole(t, s.db, key, 602, NotInRoleGroup, "never sent by the company")
	if _, err := s.db.SaveSyncGroup(ctx, s.ws, eng, scim.Members{Remove: []string{ana.ID}}, s.now); err != nil {
		t.Fatal(err)
	}
	checkGroupRole(t, s.db, key, 601, NotInRoleGroup, "taken out of the group")
	if _, err := s.db.SaveSyncGroup(ctx, s.ws, eng, scim.Members{Add: []string{ana.ID}}, s.now); err != nil {
		t.Fatal(err)
	}
	ana.Active = false
	if _, err := s.db.SaveSyncPerson(ctx, s.ws, ana, s.now); err != nil {
		t.Fatal(err)
	}
	checkGroupRole(t, s.db, key, 601, NotInRoleGroup, "turned off by the company")
	if _, err := s.db.SaveSignIn(ctx, session("s-dee", 603, "dee", time.Now().UTC()), 20); err != nil {
		t.Fatal(err)
	}
	checkGroupRole(t, s.db, key, 603, GroupsUnknown, "never signed in with the company")
}
