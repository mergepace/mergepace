package workspaces_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/workspaces"
)

func TestCheckName(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"  FABRIKAM ", "FABRIKAM", true},
		{"Acme Corp.", "Acme Corp.", true},
		{"Équipe 7", "Équipe 7", true},
		{"", "", false},
		{"   ", "", false},
		{"---", "", false},
		{"two\nlines", "", false},
		{"in​visible", "", false},
		{strings.Repeat("a", workspaces.MaxName), strings.Repeat("a", workspaces.MaxName), true},
		{strings.Repeat("a", workspaces.MaxName+1), "", false},
	} {
		got, err := workspaces.CheckName(c.in)
		if (err == nil) != c.ok || got != c.want {
			t.Errorf("CheckName(%q) = %q, %v; want %q, ok %v", c.in, got, err, c.want, c.ok)
		}
	}
}

func TestSlugFrom(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"FABRIKAM":                "fabrikam",
		"Acme Corp.":              "acme-corp",
		"  my--team  ":            "my-team",
		"Équipe 7":                "quipe-7",
		"日本":                      "org",
		"octo-owner":              "octo-owner",
		strings.Repeat("ab ", 40): strings.TrimRight(strings.Repeat("ab-", 20), "-"),
	} {
		got := workspaces.SlugFrom(in)
		if got != want {
			t.Errorf("SlugFrom(%q) = %q, want %q", in, got, want)
		}
		if err := workspaces.CheckSlug(got); err != nil {
			t.Errorf("SlugFrom(%q) = %q, which CheckSlug refuses: %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "-a", "a-", "a--b", "A", "a b", "a_b", strings.Repeat("a", workspaces.MaxSlug+1)} {
		if workspaces.CheckSlug(bad) == nil {
			t.Errorf("CheckSlug(%q) passed", bad)
		}
	}
	if got := workspaces.WithSuffix(strings.Repeat("a", workspaces.MaxSlug), 12); len(got) != workspaces.MaxSlug || !strings.HasSuffix(got, "-12") || workspaces.CheckSlug(got) != nil {
		t.Errorf("WithSuffix of a full slug = %q", got)
	}
}

// service is a Service on a fresh database, with a clock the test moves.
func service(t *testing.T) (workspaces.Service, *store.DB, *time.Time) {
	t.Helper()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err != nil {
			return err
		}
		db.Close()
		return nil
	})
	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	now := time.Now()
	return workspaces.Service{Store: db, Now: func() time.Time { return now }}, db, &now
}

var alice = workspaces.Person{ID: "1001", Login: "alice"}

func TestMakeRenameAndSlugs(t *testing.T) {
	t.Parallel()
	s, _, now := service(t)
	ctx := context.Background()

	a, err := s.Make(ctx, "FABRIKAM", alice)
	if err != nil {
		t.Fatal(err)
	}
	if a.Slug != "fabrikam" || a.Name != "FABRIKAM" || len(a.ID) != 36 || a.MadeBy != alice {
		t.Fatalf("made %+v", a)
	}
	// Names are unique whatever the letter case; a refused one changes nothing.
	if _, err := s.Make(ctx, "fabrikam", alice); !errors.Is(err, workspaces.ErrNameTaken) {
		t.Fatalf("same name in another case: %v, want ErrNameTaken", err)
	}
	if _, err := s.Make(ctx, "", alice); err == nil {
		t.Fatal("an empty name was taken")
	}
	// Another name with the same slug gets the next free one.
	b, err := s.Make(ctx, "S.J.N.C", alice)
	if err != nil {
		t.Fatal(err)
	}
	if b.Slug != "s-j-n-c" {
		t.Fatalf("slug = %q", b.Slug)
	}
	c, err := s.Make(ctx, "s j n c", alice)
	if err != nil || c.Slug != "s-j-n-c-2" {
		t.Fatalf("third slug = %q, %v; want s-j-n-c-2", c.Slug, err)
	}

	// A rename moves the slug; the old one redirects for 90 days.
	a, err = s.Rename(ctx, a.ID, "Fabrikam Solutions", alice)
	if err != nil {
		t.Fatal(err)
	}
	if a.Slug != "fabrikam-solutions" {
		t.Fatalf("renamed slug = %q", a.Slug)
	}
	got, moved, err := s.BySlug(ctx, "fabrikam")
	if err != nil || !moved || got.ID != a.ID {
		t.Fatalf("old slug = %+v, moved %v, %v; want a redirect to %s", got, moved, err, a.ID)
	}
	if _, err := s.Rename(ctx, b.ID, "Fabrikam Solutions", alice); !errors.Is(err, workspaces.ErrNameTaken) {
		t.Fatalf("rename to a taken name: %v", err)
	}
	// Nobody else takes the old slug meanwhile.
	d, err := s.Make(ctx, "fabrikam", alice)
	if err != nil || d.Slug != "fabrikam-2" {
		t.Fatalf("a new organization named fabrikam got %q, %v; want fabrikam-2 while the old slug redirects", d.Slug, err)
	}
	// Its own old slug can be taken back.
	if a, err = s.Rename(ctx, a.ID, "FABRIKAM!", alice); err != nil || a.Slug != "fabrikam" {
		t.Fatalf("back to the old slug: %q, %v", a.Slug, err)
	}
	if got, moved, err := s.BySlug(ctx, "fabrikam"); err != nil || moved || got.ID != a.ID {
		t.Fatalf("slug taken back = %+v, moved %v, %v", got, moved, err)
	}
	// After 90 days an old slug no longer redirects, and is free again.
	*now = now.Add(workspaces.OldSlugKeep + time.Hour)
	if _, _, err := s.BySlug(ctx, "fabrikam-solutions"); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("old slug after 90 days: %v, want ErrNotFound", err)
	}
	if e, err := s.Rename(ctx, d.ID, "Fabrikam Solutions", alice); err != nil || e.Slug != "fabrikam-solutions" {
		t.Fatalf("slug free after 90 days: %q, %v", e.Slug, err)
	}
	if _, err := s.Rename(ctx, "00000000-0000-7000-8000-000000000000", "x", alice); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("rename of no organization: %v", err)
	}
}

func TestLinkUnlinkAndForRepo(t *testing.T) {
	t.Parallel()
	s, db, _ := service(t)
	ctx := context.Background()
	a, err := s.Make(ctx, "FABRIKAM", alice)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Make(ctx, "Acme", alice)
	if err != nil {
		t.Fatal(err)
	}
	gh := workspaces.Account{Host: "host-a.example", OwnerID: "100", Login: "fabrikam"}
	gl := workspaces.Account{Host: "host-b.example", OwnerID: "7", Login: "fabrikam-group"}

	if _, ok, err := s.ForRepo(ctx, gh.Host, gh.OwnerID); err != nil || ok {
		t.Fatalf("before any link: %v, %v", ok, err)
	}
	for _, acc := range []workspaces.Account{gh, gl} {
		if err := s.Link(ctx, a.ID, acc, alice); err != nil {
			t.Fatal(err)
		}
	}
	// Linking again to the same organization is nothing; to another, refused.
	if err := s.Link(ctx, a.ID, gh, alice); err != nil {
		t.Fatalf("link again: %v", err)
	}
	if err := s.Link(ctx, b.ID, gh, alice); !errors.Is(err, workspaces.ErrLinkedElsewhere) {
		t.Fatalf("link to a second organization: %v, want ErrLinkedElsewhere", err)
	}
	if strings.Contains(workspaces.ErrLinkedElsewhere.Error(), a.Name) {
		t.Fatal("the refusal names the organization holding the code account")
	}
	if err := s.Link(ctx, a.ID, workspaces.Account{Host: "host-a.example"}, alice); !errors.Is(err, workspaces.ErrNoAccount) {
		t.Fatalf("a code account with no ID: %v", err)
	}
	for _, acc := range []workspaces.Account{gh, gl} {
		got, ok, err := s.ForRepo(ctx, acc.Host, acc.OwnerID)
		if err != nil || !ok || got.ID != a.ID {
			t.Fatalf("ForRepo(%s) = %+v, %v, %v; want %s", acc.Host, got, ok, err, a.ID)
		}
	}
	list, err := s.Accounts(ctx, a.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("accounts = %+v, %v", list, err)
	}

	// Settings saved at the code account's level are the organization's:
	// both code accounts read them.
	ghLevel := levels.Ref{Kind: levels.Org, ID: store.OrgKey(gh.Host, gh.OwnerID), Name: gh.Login}
	if _, err := db.SetSetting(ctx, ghLevel, store.Who{ID: alice.ID, Login: alice.Login}, levels.Label, "ready", 0, "Task label: ready."); err != nil {
		t.Fatal(err)
	}
	c, err := db.ReadOrgChain(ctx, gl.Host, gl.OwnerID, gl.Login)
	if err != nil {
		t.Fatal(err)
	}
	if e := c.Org.Level.Settings[levels.Label]; e.Value != "ready" {
		t.Fatalf("the second host's account reads label %+v, want the one saved through the first", e)
	}

	// Unlinking: the code account no longer reads them; the other still does.
	if err := s.Unlink(ctx, b.ID, gh, alice); !errors.Is(err, workspaces.ErrNotLinked) {
		t.Fatalf("unlink from the wrong organization: %v", err)
	}
	if err := s.Unlink(ctx, a.ID, gl, alice); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.ForRepo(ctx, gl.Host, gl.OwnerID); ok {
		t.Fatal("unlinked code account still has its organization")
	}
	c, err = db.ReadOrgChain(ctx, gl.Host, gl.OwnerID, gl.Login)
	if err != nil {
		t.Fatal(err)
	}
	if _, set := c.Org.Level.Settings[levels.Label]; set {
		t.Fatal("an unlinked code account still reads the organization's settings")
	}
	// Free again: another organization may link it now.
	if err := s.Link(ctx, b.ID, gl, alice); err != nil {
		t.Fatalf("link after unlink: %v", err)
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	s, db, _ := service(t)
	ctx := context.Background()
	gh := workspaces.Account{Host: "host-a.example", OwnerID: "100", Login: "fabrikam"}
	// The code account's organization is made with its first project.
	p, err := db.MakeProject(ctx, gh.Host, gh.OwnerID, gh.Login, "Web", store.Who{ID: alice.ID, Login: alice.Login})
	if err != nil {
		t.Fatal(err)
	}
	o, ok, err := s.ForRepo(ctx, gh.Host, gh.OwnerID)
	if err != nil || !ok || o.Name != "fabrikam" || o.Slug != "fabrikam" {
		t.Fatalf("organization made with the project = %+v, %v, %v", o, ok, err)
	}
	if err := s.Delete(ctx, o.ID, alice); !errors.Is(err, workspaces.ErrHasProjects) {
		t.Fatalf("delete with a project: %v, want ErrHasProjects", err)
	}
	if err := db.DeleteProject(ctx, p.ID, store.Who{ID: alice.ID, Login: alice.Login}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, o.ID, alice); !errors.Is(err, workspaces.ErrHasProjects) {
		t.Fatalf("delete with a deleted project waiting for its 30 days: %v, want ErrHasProjects", err)
	}
	q, err := s.Make(ctx, "Empty", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Link(ctx, q.ID, workspaces.Account{Host: "host-a.example", OwnerID: "300", Login: "zeta"}, alice); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, q.ID, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ByID(ctx, q.ID); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("deleted organization: %v", err)
	}
	if _, ok, _ := s.ForRepo(ctx, "host-a.example", "300"); ok {
		t.Fatal("a deleted organization's code account is still linked")
	}
	if err := s.Delete(ctx, q.ID, alice); !errors.Is(err, workspaces.ErrNotFound) {
		t.Fatalf("delete again: %v", err)
	}
}

// #5096: a Store that doesn't keep the unlinked list says so rather than
// answering an empty list.
func TestUnlinkedNeedsItsStore(t *testing.T) {
	t.Parallel()
	svc := workspaces.Service{Store: plainStore{}}
	if list, err := svc.Unlinked(context.Background(), "x"); !errors.Is(err, workspaces.ErrNoUnlinkedList) || list != nil {
		t.Errorf("Unlinked = %v, %v", list, err)
	}
}

// plainStore is an workspaces.Store with nothing else.
type plainStore struct{ workspaces.Store }

// The server file's organizations are checked before anything is
// applied: tidied when valid, refused with a sentence when not, and a
// Store that can't keep them says so.
func TestCleanFileAndApply(t *testing.T) {
	t.Parallel()
	list, err := workspaces.CleanFile([]workspaces.FileWorkspace{{
		Name:     "  FABRIKAM ",
		Accounts: []workspaces.FileAccount{{Host: "Git.Example.com", Owner: " Mergepace "}},
		Projects: []workspaces.FileProject{{Name: "Web", Repos: []string{"Mergepace/App/", "mergepace/team/api"}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	o := list[0]
	if o.Name != "FABRIKAM" || o.Slug != "fabrikam" || o.Accounts[0] != (workspaces.FileAccount{Host: "git.example.com", Owner: "mergepace"}) ||
		strings.Join(o.Projects[0].Repos, ",") != "mergepace/app,mergepace/team/api" {
		t.Fatalf("%+v", o)
	}
	two := []workspaces.FileWorkspace{
		{Name: "A", Accounts: []workspaces.FileAccount{{Host: "git.example.com", Owner: "acme"}}},
		{Name: "B", Accounts: []workspaces.FileAccount{{Host: "git.example.com", Owner: "ACME"}}},
	}
	if _, err := workspaces.CleanFile(two); err == nil || !strings.Contains(err.Error(), "code account acme on git.example.com is listed under A and B") {
		t.Fatalf("an account in two organizations: %v", err)
	}
	if _, err := workspaces.CleanFile([]workspaces.FileWorkspace{{Name: "A", Slug: "Not ok!"}}); err == nil || !strings.Contains(err.Error(), `slug "Not ok!"`) {
		t.Fatalf("a bad slug: %v", err)
	}
	if _, err := workspaces.CleanFile([]workspaces.FileWorkspace{{Name: "A", Accounts: []workspaces.FileAccount{{Host: "git.example.com", Owner: "a/b"}}}}); err == nil {
		t.Fatal("an owner with a slash was taken")
	}
	mixed := []workspaces.FileWorkspace{{Name: "A",
		Accounts: []workspaces.FileAccount{{Host: "git.example.com", Owner: "acme"}, {Host: "git.example.com", Owner: "beta"}},
		Projects: []workspaces.FileProject{{Name: "Web", Repos: []string{"acme/app", "beta/site"}}}}}
	if _, err := workspaces.CleanFile(mixed); err == nil || !strings.Contains(err.Error(), "A, project Web: repositories from code accounts acme and beta") ||
		!strings.Contains(err.Error(), "list each code account's repositories in its own project") {
		t.Fatalf("a project with two code accounts' repositories: %v", err)
	}
	mixed[0].Projects = []workspaces.FileProject{{Name: "Web", Repos: []string{"acme/app"}}, {Name: "Site", Repos: []string{"beta/site"}}}
	if _, err := workspaces.CleanFile(mixed); err != nil {
		t.Fatalf("one project per code account: %v", err)
	}
	svc := workspaces.Service{Store: plainStore{}}
	if err := svc.ApplyFile(context.Background(), list); !errors.Is(err, workspaces.ErrNoFileStore) {
		t.Fatalf("a Store without the file's: %v", err)
	}
}
