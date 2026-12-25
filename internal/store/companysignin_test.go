package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// companySealer seals the test client secrets.
func companySealer(t *testing.T) *secret.Sealer {
	t.Helper()
	s, err := secret.NewSealer("company sign-in test key: thirty-two characters or more")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// companySignIn is an OIDC sign-in for org through provider, with the
// tenants given, its client secret sealed.
func companySignIn(t *testing.T, sealer *secret.Sealer, org, provider, issuer string, tenants ...string) CompanySignIn {
	t.Helper()
	return CompanySignIn{Org: org, Provider: provider, Kind: CompanySignInKind,
		Options:      map[string]string{"issuer": issuer, "client_id": "mergepace-app", "tenants": strings.Join(tenants, "\n"), "group_claim": "groups"},
		SealedSecret: sealer.Seal(provider, "s3cret-client"), SetBy: Who{ID: "7", Login: "owner"}, SetAt: time.Now().UTC().Truncate(time.Millisecond)}
}

// An organization's sign-in is saved, read by its ID and by its name
// (any letter case) and removed; one per organization; the secret is
// only the sealed bytes it was given; a new issuer, tenant or provider is
// reported as a change, the same ones in another order are not.
func TestCompanySignInSaveReadRemove(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	sealer := companySealer(t)
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.MakeWorkspace(ctx, "Acme", "acme", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}

	if _, ok, err := db.CompanySignInOf(ctx, o.ID); err != nil || ok {
		t.Fatalf("before any: %v %v", ok, err)
	}
	c := companySignIn(t, sealer, o.ID, "p-fabrikam", "https://login.example.com/t1/v2.0", "t1", "t2")
	c.Required = true
	if changed, err := db.SaveCompanySignIn(ctx, c); err != nil || changed {
		t.Fatalf("first save: changed %v, %v; want no change", changed, err)
	}
	for _, read := range []func() (CompanySignIn, bool, error){
		func() (CompanySignIn, bool, error) { return db.CompanySignInOf(ctx, o.ID) },
		func() (CompanySignIn, bool, error) { return db.CompanySignInOf(ctx, strings.ToUpper(o.ID)) },
		func() (CompanySignIn, bool, error) { return db.CompanySignInByName(ctx, "fabrikam") },
		func() (CompanySignIn, bool, error) { return db.CompanySignInByName(ctx, " FABRIKAM ") },
	} {
		got, ok, err := read()
		if err != nil || !ok {
			t.Fatalf("read: %v %v", ok, err)
		}
		if got.Org != o.ID || got.OrgName != "FABRIKAM" || got.Provider != "p-fabrikam" || got.Kind != "oidc" || !got.Required ||
			got.Options["issuer"] != c.Options["issuer"] || got.Options["tenants"] != "t1\nt2" || got.SetBy != c.SetBy || !got.SetAt.Equal(c.SetAt) {
			t.Errorf("read back %+v", got)
		}
		if !slices.Equal(got.SealedSecret, c.SealedSecret) {
			t.Error("the sealed secret didn't come back as it was given")
		}
		if plain, err := sealer.Open("p-fabrikam", got.SealedSecret); err != nil || plain != "s3cret-client" {
			t.Errorf("open: %v", err)
		}
	}
	if _, ok, err := db.CompanySignInByName(ctx, "Acme"); err != nil || ok {
		t.Errorf("an organization with none: %v %v", ok, err)
	}
	var raw string
	if err := db.pool.QueryRow(ctx, `SELECT encode(sealed_secret, 'escape') || options::text FROM company_signins`).Scan(&raw); err != nil || strings.Contains(raw, "s3cret") {
		t.Errorf("the secret is stored in the clear: %v", err)
	}

	for _, step := range []struct {
		name    string
		edit    func(*CompanySignIn)
		changed bool
	}{
		{"the same again", func(*CompanySignIn) {}, false},
		{"the tenants in another order, a new client ID", func(c *CompanySignIn) {
			c.Options["tenants"] = "t2\nt1"
			c.Options["client_id"] = "new-app"
			c.Required = false
		}, false},
		{"a tenant less", func(c *CompanySignIn) { c.Options["tenants"] = "t2" }, true},
		{"a new issuer", func(c *CompanySignIn) { c.Options["issuer"] = "https://other.example.com" }, true},
		{"a new provider config", func(c *CompanySignIn) {
			c.Provider = "p-fabrikam-2"
			c.SealedSecret = sealer.Seal("p-fabrikam-2", "s3cret-client")
		}, true},
	} {
		step.edit(&c)
		if changed, err := db.SaveCompanySignIn(ctx, c); err != nil || changed != step.changed {
			t.Errorf("%s: changed %v, %v; want %v", step.name, changed, err, step.changed)
		}
	}
	if got, _, err := db.CompanySignInOf(ctx, o.ID); err != nil || got.Required || got.Options["client_id"] != "new-app" || got.Provider != "p-fabrikam-2" {
		t.Errorf("after the saves: %+v %v", got, err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM company_signins`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d rows, want one per organization: %v", n, err)
	}

	// Refused, nothing saved.
	unsealed := companySignIn(t, sealer, other.ID, "p-acme", "https://acme.example.com")
	unsealed.SealedSecret = []byte("s3cret-client")
	badKind := companySignIn(t, sealer, other.ID, "p-acme", "https://acme.example.com")
	badKind.Kind = "saml"
	noIssuer := companySignIn(t, sealer, other.ID, "p-acme", "")
	for name, bad := range map[string]CompanySignIn{
		"another organization's provider": companySignIn(t, sealer, other.ID, "p-fabrikam-2", "https://acme.example.com"),
		"a secret not sealed":             unsealed,
		"another kind":                    badKind,
		"no issuer":                       noIssuer,
		"no provider":                     companySignIn(t, sealer, other.ID, "", "https://acme.example.com"),
		"no such organization":            companySignIn(t, sealer, "0190a000-0000-7000-8000-000000000000", "p-x", "https://acme.example.com"),
		"not an organization ID":          companySignIn(t, sealer, "github.com:41", "p-x", "https://acme.example.com"),
	} {
		if _, err := db.SaveCompanySignIn(ctx, bad); err == nil {
			t.Errorf("%s: saved", name)
		} else if strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: the error shows the secret: %v", name, err)
		}
	}
	if _, err := db.SaveCompanySignIn(ctx, companySignIn(t, sealer, other.ID, "p-fabrikam-2", "https://acme.example.com")); !errors.Is(err, ErrCompanyProviderTaken) {
		t.Errorf("another organization's provider: %v, want ErrCompanyProviderTaken", err)
	}
	if _, ok, _ := db.CompanySignInOf(ctx, other.ID); ok {
		t.Error("a refused sign-in was saved")
	}

	if removed, err := db.RemoveCompanySignIn(ctx, o.ID, Who{ID: "7", Login: "owner"}, time.Now()); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if _, ok, err := db.CompanySignInOf(ctx, o.ID); err != nil || ok {
		t.Errorf("after removing: %v %v", ok, err)
	}
	if removed, err := db.RemoveCompanySignIn(ctx, o.ID, Who{ID: "7", Login: "owner"}, time.Now()); err != nil || removed {
		t.Errorf("removing again: %v %v", removed, err)
	}

	// It goes with its organization.
	if _, err := db.SaveCompanySignIn(ctx, companySignIn(t, sealer, other.ID, "p-acme", "https://acme.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteWorkspace(ctx, other.ID, workspaces.Person{ID: "7", Login: "owner"}); err != nil {
		t.Fatal(err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM company_signins WHERE org_id = $1`, other.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d sign-ins outlived their organization: %v", n, err)
	}

	got := auditOf(t, db, levels.Ref{Kind: levels.Org, ID: o.ID, Name: "FABRIKAM"})
	var signIn []string
	for _, a := range got {
		if strings.Contains(a, "s3cret") {
			t.Errorf("the audit shows the secret: %q", a)
		}
		if strings.HasPrefix(a, "company sign-in") {
			signIn = append(signIn, a)
		}
	}
	if len(signIn) != 7 || signIn[0] != "company sign-in removed: Removed the company sign-in of FABRIKAM. (owner)" ||
		signIn[len(signIn)-1] != "company sign-in set: Set the company sign-in of FABRIKAM to https://login.example.com/t1/v2.0; the organization requires it. (owner)" {
		t.Errorf("audit: %q", signIn)
	}
}

// companySession is a web session with id for a new person, and n more
// identities of that person (for sign-ins through other providers).
func companySession(t *testing.T, db *DB, id string, user int64, n int) []int64 {
	t.Helper()
	ctx := context.Background()
	account, err := db.SaveSignIn(ctx, session(id, user, fmt.Sprint("user", user), time.Now().UTC()), 20)
	if err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, n)
	for i := range ids {
		if err := db.pool.QueryRow(ctx, `INSERT INTO identities (account_id, provider_config, issuer, subject, display, linked_at)
			VALUES ($1, $2, 'https://login.example.com', $3, 'ana', now()) RETURNING id`,
			account, fmt.Sprint("p-", i), fmt.Sprint(id, "-", i)).Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

// A session's sign-ins are saved and loaded as access.SignIn, newest
// first, capped at access.MaxSignIns and access.MaxGroups (more are
// dropped, never an error); one through an organization is saved only
// through its own sign-in; they go with the session, and with the
// organization's sign-in when it is removed or its issuer changes.
func TestSessionSignInsSavedAndCapped(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	sealer := companySealer(t)
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	bare, err := db.MakeWorkspace(ctx, "Acme", "acme", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	c := companySignIn(t, sealer, o.ID, "p-fabrikam", "https://login.example.com/t1/v2.0", "t1")
	if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
		t.Fatal(err)
	}
	ids := companySession(t, db, "sess", 1, access.MaxSignIns+3)
	// Later than the code host's own sign-in, which companySession saves
	// at the real time, however long this test lives.
	at := time.Date(2100, 1, 1, 9, 0, 0, 0, time.UTC)
	org := access.Org(o.ID, "FABRIKAM")

	groups := []string{"", "g0", "g0", strings.Repeat("x", maxGrantField+1)}
	for i := range access.MaxGroups + 10 {
		groups = append(groups, fmt.Sprint("g", i))
	}
	if err := db.SaveSessionSignIn(ctx, "sess", ids[0], access.SignIn{Provider: "p-fabrikam", Org: org, Tenant: "t1", At: at, Groups: groups}); err != nil {
		t.Fatal(err)
	}
	got, err := db.SessionSignIns(ctx, "sess")
	if err != nil {
		t.Fatal(err)
	}
	// The code host's own sign-in (SaveSignIn) is there too, with no
	// organization.
	if len(got) != 2 {
		t.Fatalf("%d sign-ins, want 2: %+v", len(got), got)
	}
	i := slices.IndexFunc(got, func(s access.SignIn) bool { return s.Provider == "p-fabrikam" })
	if i < 0 {
		t.Fatalf("no sign-in through the organization: %+v", got)
	}
	s := got[i]
	if s.Provider != "p-fabrikam" || s.Org.Kind != access.Organization || s.Org.ID != o.ID || s.Org.Name != "FABRIKAM" || s.Tenant != "t1" || !s.At.Equal(at) {
		t.Errorf("the company sign-in: %+v", s)
	}
	if len(s.Groups) != access.MaxGroups || s.Groups[0] != "g0" || s.Groups[1] != "g1" || slices.Contains(s.Groups, "") {
		t.Errorf("groups: %d %q", len(s.Groups), s.Groups)
	}
	for _, g := range got {
		if g.Provider == "github" && (g.Org.Kind != 0 || g.Org.ID != "") {
			t.Errorf("the code host sign-in names an organization: %+v", g)
		}
	}

	// Refused, nothing saved.
	for name, bad := range map[string]access.SignIn{
		"another provider than the organization's": {Provider: "p-other", Org: org, Tenant: "t1", At: at},
		"an organization with no sign-in":          {Provider: "p-fabrikam", Org: access.Org(bare.ID, "Acme"), At: at},
		"a code account linked to no organization": {Provider: "p-fabrikam", Org: access.Org("github.com:99", "loose"), At: at},
		"a project, not an organization":           {Provider: "p-fabrikam", Org: access.ProjectIn("p1", "web", org), At: at},
		"no provider":                              {Org: org, At: at},
	} {
		if err := db.SaveSessionSignIn(ctx, "sess", ids[1], bad); err == nil {
			t.Errorf("%s: saved", name)
		}
	}
	if err := db.SaveSessionSignIn(ctx, "sess", ids[1], access.SignIn{Provider: "p-other", Org: org, At: at}); !errors.Is(err, ErrNotCompanyProvider) {
		t.Errorf("another provider: %v, want ErrNotCompanyProvider", err)
	}
	if err := db.SaveSessionSignIn(ctx, "gone", ids[1], access.SignIn{Provider: "p-server", At: at}); err == nil {
		t.Error("a sign-in was saved for a session that doesn't exist")
	}

	// More than MaxSignIns: the oldest are dropped.
	for i, id := range ids[1:] {
		if err := db.SaveSessionSignIn(ctx, "sess", id, access.SignIn{Provider: "p-server", At: at.Add(time.Duration(i+1) * time.Minute)}); err != nil {
			t.Fatalf("sign-in %d: %v", i, err)
		}
	}
	got, err = db.SessionSignIns(ctx, "sess")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != access.MaxSignIns || !got[0].At.Equal(at.Add(time.Duration(len(ids)-1)*time.Minute)) {
		t.Fatalf("%d sign-ins, newest %v; want %d, newest first", len(got), got[0].At, access.MaxSignIns)
	}
	var rows int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM session_signins WHERE session_hash = 'sess'`).Scan(&rows); err != nil || rows != access.MaxSignIns {
		t.Errorf("%d rows kept, want %d: %v", rows, access.MaxSignIns, err)
	}
	if slices.ContainsFunc(got, func(s access.SignIn) bool { return s.Provider == "p-fabrikam" }) {
		t.Error("the oldest sign-in wasn't dropped")
	}

	// A new sign-in through the organization replaces the identity's
	// older one; a change of issuer ends it; so does removing the sign-in.
	if err := db.SaveSessionSignIn(ctx, "sess", ids[0], access.SignIn{Provider: "p-fabrikam", Org: org, Tenant: "t1", At: at.Add(time.Hour), Groups: []string{"g1"}}); err != nil {
		t.Fatal(err)
	}
	through := func() int {
		t.Helper()
		got, err := db.SessionSignIns(ctx, "sess")
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, s := range got {
			if s.Org.ID == o.ID {
				n++
			}
		}
		return n
	}
	if n := through(); n != 1 {
		t.Fatalf("%d sign-ins through the organization, want 1", n)
	}
	c.Options["issuer"] = "https://other.example.com"
	if changed, err := db.SaveCompanySignIn(ctx, c); err != nil || !changed {
		t.Fatalf("new issuer: %v %v", changed, err)
	}
	if n := through(); n != 0 {
		t.Errorf("%d sign-ins through the old issuer outlived the change", n)
	}
	if err := db.SaveSessionSignIn(ctx, "sess", ids[0], access.SignIn{Provider: "p-fabrikam", Org: org, Tenant: "t1", At: at.Add(2 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.RemoveCompanySignIn(ctx, o.ID, Who{ID: "7", Login: "owner"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if n := through(); n != 0 {
		t.Errorf("%d sign-ins outlived the organization's sign-in", n)
	}

	db.DeleteSignIn(ctx, "sess")
	if got, err := db.SessionSignIns(ctx, "sess"); err != nil || len(got) != 0 {
		t.Errorf("after the session ended: %d sign-ins, %v", len(got), err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM session_signins WHERE session_hash = 'sess'`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d rows outlived the session: %v", rows, err)
	}
}

// The Requires source answers from the saved flag, by organization ID or
// by a code account linked to it; an organization with no sign-in doesn't
// require one; an answer that can't be read counts as required.
func TestCompanyRequires(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	sealer := companySealer(t)
	by := workspaces.Person{ID: "7", Login: "owner"}
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", by)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: "41", Login: "fabrikam"}, by); err != nil {
		t.Fatal(err)
	}
	loose, err := db.MakeWorkspace(ctx, "Acme", "acme", by)
	if err != nil {
		t.Fatal(err)
	}
	req := db.CompanyRequires()
	ask := func(org access.Level) (bool, error) { return req.Required(ctx, org) }

	if r, err := ask(access.Org(o.ID, "fabrikam")); err != nil || r {
		t.Errorf("no sign-in: %v %v, want not required", r, err)
	}
	c := companySignIn(t, sealer, o.ID, "p-fabrikam", "https://login.example.com")
	if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
		t.Fatal(err)
	}
	if r, err := ask(access.Org(o.ID, "fabrikam")); err != nil || r {
		t.Errorf("not required: %v %v", r, err)
	}
	c.Required = true
	if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
		t.Fatal(err)
	}
	for _, org := range []access.Level{access.Org(o.ID, "fabrikam"), access.Org(OrgKey("github.com", "41"), "fabrikam")} {
		if r, err := ask(org); err != nil || !r {
			t.Errorf("%s: %v %v, want required", org.ID, r, err)
		}
	}
	for _, org := range []access.Level{access.Org(loose.ID, "acme"), access.Org(OrgKey("github.com", "99"), "nobody")} {
		if r, err := ask(org); err != nil || r {
			t.Errorf("%s with no sign-in: %v %v", org.ID, r, err)
		}
	}

	// Can't tell: required, with the error.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if r, err := req.Required(canceled, access.Org(loose.ID, "acme")); err == nil || !r {
		t.Errorf("a read that fails: %v %v, want required with an error", r, err)
	}
	if r, err := req.Required(canceled, access.Org(OrgKey("github.com", "99"), "nobody")); err == nil || !r {
		t.Errorf("a link that can't be read: %v %v, want required with an error", r, err)
	}
	for _, org := range []access.Level{{}, access.Org("", "fabrikam"), access.ProjectIn("p1", "web", access.Org(o.ID, "fabrikam"))} {
		if r, err := ask(org); err == nil || !r {
			t.Errorf("%+v: %v %v, want required with an error", org, r, err)
		}
	}
	if r, err := (*DB)(nil).CompanyRequires().Required(ctx, access.Org(o.ID, "fabrikam")); err == nil || !r {
		t.Errorf("no database: %v %v", r, err)
	}
}

func TestSaveCompanySignInNeedsSetAt(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	sealer := companySealer(t)
	org, err := db.MakeWorkspace(ctx, "SetAt Co", "setat-co", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	c := companySignIn(t, sealer, org.ID, "p-setat", "https://setat.example.com")
	c.SetAt = time.Time{}
	if _, err := db.SaveCompanySignIn(ctx, c); err == nil || !strings.Contains(err.Error(), "SetAt") {
		t.Fatalf("a sign-in without a time saved or failed unclearly: %v", err)
	}
}

// Changing a sign-in's issuer or tenants ends the group grants naming its
// provider config, at the organization and its projects, each in the
// audit log; a change of client ID keeps them; removing the sign-in ends
// the rest. Another provider's group grants and account grants stay.
func TestCompanySignInChangeEndsGroupGrants(t *testing.T) {
	t.Parallel()
	db, ctx := testDB(t), context.Background()
	sealer := companySealer(t)
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{ID: "7", Login: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	c := companySignIn(t, sealer, o.ID, "p-fabrikam", "https://login.example.com/t1/v2.0", "t1")
	if _, err := db.SaveCompanySignIn(ctx, c); err != nil {
		t.Fatal(err)
	}
	t0 := time.Now().UTC().Truncate(time.Millisecond)
	by := Who{ID: "7", Login: "owner"}
	group := func(level levels.Kind, id, g, provider string) Grant {
		return Grant{Level: level, LevelID: id, GranteeKind: GranteeGroup, Grantee: g, ProviderConfig: provider, Tenant: "t1", Role: GrantMember, By: by, At: t0}
	}
	for _, g := range []Grant{
		group(levels.Org, o.ID, "g-eng", "p-fabrikam"),
		group(levels.Org, "github.com:77", "g-ops", "p-fabrikam"),
		group(levels.Org, o.ID, "g-other", "p-elsewhere"),
		testGrant(o.ID, 8, "5000", GrantAdmin, t0),
	} {
		if _, err := db.AddGrant(ctx, g, GrantOwner); err != nil {
			t.Fatal(err)
		}
	}
	list, n, err := db.CompanyGroupGrants(ctx, "p-fabrikam")
	if err != nil || n != 2 || len(list) != 2 || list[0].Grantee != "g-eng" || list[1].Grantee != "g-ops" {
		t.Fatalf("listed %+v %d %v", list, n, err)
	}

	// A new client ID keeps them.
	c.Options["client_id"] = "new-app"
	if changed, err := db.SaveCompanySignIn(ctx, c); err != nil || changed {
		t.Fatalf("new client: %v %v", changed, err)
	}
	if _, n, _ := db.CompanyGroupGrants(ctx, "p-fabrikam"); n != 2 {
		t.Fatalf("a new client ID ended %d grants", 2-n)
	}

	// A new tenant under a new provider config ends them.
	c.Options["tenants"] = "t2"
	c.Provider, c.SealedSecret = "p-fabrikam-2", sealer.Seal("p-fabrikam-2", "s3cret-client")
	if changed, err := db.SaveCompanySignIn(ctx, c); err != nil || !changed {
		t.Fatalf("new tenant: %v %v", changed, err)
	}
	if _, n, _ := db.CompanyGroupGrants(ctx, "p-fabrikam"); n != 0 {
		t.Errorf("%d group grants through the old tenant outlived the change", n)
	}
	if _, n, _ := db.CompanyGroupGrants(ctx, "p-elsewhere"); n != 1 {
		t.Error("another provider's group grant ended")
	}
	if g, err := db.LevelGrants(ctx, levels.Org, o.ID); err != nil || !slices.ContainsFunc(g, func(g Grant) bool { return g.GranteeKind == GranteeAccount }) {
		t.Errorf("the account grant ended: %+v %v", g, err)
	}
	audit, err := db.AuditFor(ctx, levels.Ref{Kind: levels.Org, ID: o.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	removed := 0
	for _, a := range audit {
		if a.What == "role removed" && a.Summary == "Removed group g-eng's Member role." && a.By.Login == "owner" {
			removed++
		}
	}
	if removed != 1 {
		t.Errorf("the organization's audit has %d removals of g-eng, want 1: %+v", removed, audit)
	}

	// Removing the sign-in ends the group grants of the one it has now.
	if _, err := db.AddGrant(ctx, group(levels.Org, o.ID, "g-new", "p-fabrikam-2"), GrantOwner); err != nil {
		t.Fatal(err)
	}
	if removed, err := db.RemoveCompanySignIn(ctx, o.ID, by, time.Now()); err != nil || !removed {
		t.Fatalf("remove: %v %v", removed, err)
	}
	if _, n, _ := db.CompanyGroupGrants(ctx, "p-fabrikam-2"); n != 0 {
		t.Errorf("%d group grants outlived the sign-in", n)
	}
}
