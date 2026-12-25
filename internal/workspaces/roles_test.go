package workspaces_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// hostRoles is workspaces.HostRoles over code host adapters by host: each
// repository's role from its host's Role (codehost.Host), each code
// account's owners from owners. It counts the reads and can fail one
// host's.
type hostRoles struct {
	hosts  map[string]codehost.Host
	owners map[workspaces.Account][]string // logins
	down   string                          // a host whose reads fail
	reads  int
	fresh  []bool
}

var errDown = errors.New("the host is down")

func (h *hostRoles) AccountRole(_ context.Context, a workspaces.Account, who workspaces.Person, fresh bool) (codehost.Role, error) {
	h.reads++
	h.fresh = append(h.fresh, fresh)
	if a.Host == h.down {
		return codehost.RoleNone, errDown
	}
	for owner, logins := range h.owners {
		if owner.Host == a.Host && owner.OwnerID == a.OwnerID {
			for _, l := range logins {
				if l == who.Login {
					return codehost.RoleOwner, nil
				}
			}
		}
	}
	return codehost.RoleNone, nil
}

func (h *hostRoles) RepoRole(ctx context.Context, r workspaces.Repo, who workspaces.Person, fresh bool) (codehost.Role, error) {
	h.reads++
	h.fresh = append(h.fresh, fresh)
	if r.Account.Host == h.down {
		return codehost.RoleNone, errDown
	}
	host, ok := h.hosts[r.Account.Host]
	if !ok {
		return codehost.RoleNone, nil
	}
	return host.Role(ctx, r.ID, who.Login)
}

// adminHost is a code host where admins are admin on every repository
// and members are members: the made-up host (codehosttest.Fake) gives
// write only.
type adminHost struct {
	*codehosttest.Fake
	admins map[string]bool
}

func (a adminHost) Role(ctx context.Context, id, login string) (codehost.Role, error) {
	if a.admins[login] {
		return codehost.RoleAdmin, nil
	}
	return a.Fake.Role(ctx, id, login)
}

// An organization FABRIKAM with three code accounts on three hosts: a
// host-a one, a host-b one and the made-up host.
func threeHosts() (*hostRoles, []workspaces.Account, []workspaces.Repo) {
	gh := codehosttest.NewFake("mia")
	gh.AddRepo("1", "fabrikam/app")
	gl := codehosttest.NewFake()
	gl.AddRepo("2", "fabrikam-group/api")
	fk := codehosttest.NewFake("mia")
	fk.AddRepo("3", "made-up/tool")
	accounts := []workspaces.Account{
		{Host: "host-a.example", OwnerID: "100", Login: "fabrikam"},
		{Host: "host-b.example", OwnerID: "7", Login: "fabrikam-group"},
		{Host: codehosttest.FakeKind, OwnerID: "o-made-up", Login: "made-up"},
	}
	repos := []workspaces.Repo{
		{Account: accounts[0], ID: "1", Path: "fabrikam/app"},
		{Account: accounts[1], ID: "2", Path: "fabrikam-group/api"},
		{Account: accounts[2], ID: "3", Path: "made-up/tool"},
	}
	h := &hostRoles{
		hosts: map[string]codehost.Host{
			"host-a.example":      adminHost{Fake: gh, admins: map[string]bool{"ada": true}},
			"host-b.example":      adminHost{Fake: gl, admins: map[string]bool{"ada": true, "bo": true}},
			codehosttest.FakeKind: fk,
		},
		owners: map[workspaces.Account][]string{
			{Host: "host-a.example", OwnerID: "100"}: {"olga"},
			{Host: "host-b.example", OwnerID: "7"}:   {"olga", "gil"},
		},
	}
	return h, accounts, repos
}

func TestRoleFrom(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		f    workspaces.Facts
		want access.Role
	}{
		{workspaces.Facts{}, access.None},
		{workspaces.Facts{Maker: true}, access.Owner},
		{workspaces.Facts{OwnsLinked: true}, access.Owner},
		{workspaces.Facts{Best: codehost.RoleOwner}, access.Member},
		{workspaces.Facts{Best: codehost.RoleAdmin}, access.Member},
		{workspaces.Facts{Best: codehost.RoleMember}, access.Member},
		{workspaces.Facts{Best: codehost.RoleViewer}, access.Viewer},
		{workspaces.Facts{Best: "something new"}, access.None},
	} {
		if got := workspaces.RoleFrom(c.f); got != c.want {
			t.Errorf("RoleFrom(%+v) = %v, want %v", c.f, got, c.want)
		}
	}
}

// Roles at the organization: its maker and the owners of its linked
// code accounts are Owner; write on one of its repositories is Member;
// nothing else is a role. A host that can't answer gives nothing.
func TestRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h, accounts, repos := threeHosts()
	o := workspaces.Workspace{ID: "0190f000-0000-7000-8000-000000000001", Name: "FABRIKAM", MadeBy: workspaces.Person{ID: "42", Login: "alex"}}
	for _, c := range []struct {
		who  workspaces.Person
		want access.Role
	}{
		{workspaces.Person{ID: "42", Login: "alex"}, access.Owner},
		// The maker by account ID: a renamed login is still the maker,
		// another account under the maker's old login isn't.
		{workspaces.Person{ID: "42", Login: "alex-renamed"}, access.Owner},
		{workspaces.Person{ID: "43", Login: "alex"}, access.None},
		{workspaces.Person{ID: "5", Login: "olga"}, access.Owner}, // owner of two linked accounts
		{workspaces.Person{ID: "6", Login: "gil"}, access.Owner},  // owner of the host-b one only
		{workspaces.Person{ID: "7", Login: "ada"}, access.Member}, // admin of repositories, not owner
		{workspaces.Person{ID: "8", Login: "mia"}, access.Member}, // write on the made-up host
		{workspaces.Person{ID: "9", Login: "nobody"}, access.None},
	} {
		if got := workspaces.Role(ctx, o, accounts, repos, c.who, h, true); got != c.want {
			t.Errorf("Role(%s) = %v, want %v", c.who.Login, got, c.want)
		}
	}
	// An organization Mergepace made (no maker) has no maker role.
	if got := workspaces.Role(ctx, workspaces.Workspace{ID: o.ID}, nil, nil, workspaces.Person{}, h, true); got != access.None {
		t.Errorf("no maker: %v, want none", got)
	}
	if got := workspaces.Role(ctx, o, accounts, repos, workspaces.Person{ID: "5", Login: "olga"}, nil, true); got != access.None {
		t.Errorf("no host roles: %v, want none", got)
	}
	h.down = "host-b.example"
	if got := workspaces.Role(ctx, o, accounts, repos, workspaces.Person{ID: "6", Login: "gil"}, h, true); got != access.None {
		t.Errorf("owner of a host that is down: %v, want none", got)
	}
}

// A change that can make rules looser at an organization needs admin on
// every repository it applies to, read fresh; the refusal names those
// where the person isn't. At an organization with no repository its
// Owner may save, nobody else.
func TestMayLoosen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h, _, repos := threeHosts()
	may := func(login string, rs []workspaces.Repo, role access.Role) error {
		return workspaces.MayLoosen(ctx, rs, role, workspaces.Person{Login: login}, h)
	}
	if err := may("olga", repos[:2], access.Owner); err != nil {
		t.Errorf("owner of both code accounts: %v", err)
	}
	// Owner of both the host-a and host-b accounts, but not admin on
	// the made-up host's repository: refused, naming only that one, even
	// as the organization's Owner.
	var na *workspaces.NotAdminError
	err := may("olga", repos, access.Owner)
	if !errors.As(err, &na) || na.Total != 1 || strings.Join(na.Repos, ",") != "made-up/tool" {
		t.Fatalf("not admin on one: %v", err)
	}
	if !strings.Contains(err.Error(), "made-up/tool") || strings.Contains(err.Error(), "fabrikam/app") {
		t.Errorf("refusal: %q", err)
	}
	// Admin of the repositories without owning their accounts.
	if err := may("ada", repos[:2], access.Member); err != nil {
		t.Errorf("admin on each: %v", err)
	}
	err = may("bo", repos, access.Member)
	if !errors.As(err, &na) || na.Total != 2 || strings.Join(na.Repos, ",") != "fabrikam/app,made-up/tool" {
		t.Fatalf("admin on one of three: %v", err)
	}
	// Write access is not admin.
	if err := may("mia", repos[2:], access.Member); !errors.As(err, &na) {
		t.Errorf("write on the repository: %v, want refused", err)
	}
	// Every read is fresh.
	for i, f := range h.fresh {
		if !f {
			t.Fatalf("read %d was not fresh", i)
		}
	}
	// A host that can't answer is not admin.
	h.down = "host-b.example"
	if err := may("ada", repos[:2], access.Member); !errors.As(err, &na) || strings.Join(na.Repos, ",") != "fabrikam-group/api" {
		t.Errorf("a host that is down: %v", err)
	}
	if err := workspaces.MayLoosen(ctx, repos, access.Owner, workspaces.Person{Login: "olga"}, nil); !errors.As(err, &na) || na.Total != 3 {
		t.Errorf("no host roles: %v", err)
	}

	// No repository yet: its Owner may, nobody else.
	if err := may("anyone", nil, access.Owner); err != nil {
		t.Errorf("empty, Owner: %v", err)
	}
	for _, role := range []access.Role{access.Admin, access.Member, access.None} {
		if err := may("anyone", nil, role); !errors.Is(err, workspaces.ErrEmptyNeedsOwner) {
			t.Errorf("empty, %v: %v", role, err)
		}
	}

	// One read per code account the person owns, however many
	// repositories it has; at most MaxLoosenRepos of the others.
	h.down = ""
	many := make([]workspaces.Repo, workspaces.MaxLoosenRepos+1)
	for i := range many {
		many[i] = workspaces.Repo{Account: repos[0].Account, ID: "1", Path: "fabrikam/app"}
	}
	h.reads = 0
	if err := may("olga", many, access.Owner); err != nil || h.reads != 1 {
		t.Errorf("owner, %d repositories: %v, %d reads", len(many), err, h.reads)
	}
	if err := may("ada", many, access.Member); !errors.Is(err, workspaces.ErrTooManyRepos) {
		t.Errorf("not owner, %d repositories: %v", len(many), err)
	}
	// The refusal names at most five.
	six := make([]workspaces.Repo, 6)
	for i := range six {
		six[i] = workspaces.Repo{Account: repos[2].Account, ID: "3", Path: "made-up/t" + string(rune('a'+i))}
	}
	err = may("nobody", six, access.Member)
	if !errors.As(err, &na) || len(na.Repos) != 5 || na.Total != 6 || !strings.Contains(err.Error(), "and 1 more") {
		t.Errorf("six: %v", err)
	}
}

// Linking needs both roles: owner of the code account on its host and
// Admin of the organization; unlinking either.
func TestMayLinkAndUnlink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h, accounts, _ := threeHosts()
	gl := accounts[1]
	name := "group fabrikam-group on host-b"
	link := func(login string, role access.Role) error {
		return workspaces.MayLink(ctx, gl, name, role, workspaces.Person{Login: login}, h)
	}
	if err := link("gil", access.Admin); err != nil {
		t.Errorf("owner and Admin: %v", err)
	}
	var owner *workspaces.NeedsAccountOwnerError
	if err := link("ada", access.Owner); !errors.As(err, &owner) || !strings.Contains(err.Error(), "Ask an owner of "+name) {
		t.Errorf("organization Owner, not owner of the code account: %v", err)
	}
	if err := link("gil", access.Member); !errors.Is(err, workspaces.ErrLinkNeedsAdmin) {
		t.Errorf("owner of the code account, Member of the organization: %v", err)
	}
	h.down = gl.Host
	if err := link("gil", access.Owner); !errors.As(err, &owner) {
		t.Errorf("a host that is down: %v", err)
	}
	h.down = ""
	if err := workspaces.MayLink(ctx, workspaces.Account{Host: gl.Host}, name, access.Owner, workspaces.Person{Login: "gil"}, h); !errors.Is(err, workspaces.ErrNoAccount) {
		t.Errorf("no owner ID: %v", err)
	}

	unlink := func(login string, role access.Role) error {
		return workspaces.MayUnlink(ctx, gl, role, workspaces.Person{Login: login}, h)
	}
	if err := unlink("gil", access.None); err != nil {
		t.Errorf("owner of the code account: %v", err)
	}
	if err := unlink("ada", access.Admin); err != nil {
		t.Errorf("Admin of the organization: %v", err)
	}
	if err := unlink("ada", access.Member); !errors.Is(err, workspaces.ErrUnlinkNeedsRole) {
		t.Errorf("neither: %v", err)
	}

	// Linked elsewhere: the other organization is named to the code
	// account's owners only.
	if got := workspaces.LinkedElsewhereText("Acme", true); !strings.Contains(got, "Acme") {
		t.Errorf("to an owner: %q", got)
	}
	if got := workspaces.LinkedElsewhereText("Acme", false); strings.Contains(got, "Acme") {
		t.Errorf("to anyone else: %q", got)
	}
}

// A project holds only repositories of its organization's linked code
// accounts.
func TestHolds(t *testing.T) {
	t.Parallel()
	s, _, _ := service(t)
	ctx := context.Background()
	a, err := s.Make(ctx, "FABRIKAM", alice)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Make(ctx, "Acme", alice)
	if err != nil {
		t.Fatal(err)
	}
	_, accounts, _ := threeHosts()
	if err := s.Link(ctx, a.ID, accounts[0], alice); err != nil {
		t.Fatal(err)
	}
	if err := s.Link(ctx, a.ID, accounts[1], alice); err != nil {
		t.Fatal(err)
	}
	if err := s.Link(ctx, b.ID, accounts[2], alice); err != nil {
		t.Fatal(err)
	}
	for _, acc := range accounts[:2] {
		if err := s.Holds(ctx, a.ID, acc); err != nil {
			t.Errorf("%s in its own organization: %v", acc.Login, err)
		}
	}
	if err := s.Holds(ctx, a.ID, accounts[2]); !errors.Is(err, workspaces.ErrNotInWorkspace) {
		t.Errorf("another organization's code account: %v", err)
	}
	unlinked := workspaces.Account{Host: "host-c.example", OwnerID: "9"}
	if err := s.Holds(ctx, a.ID, unlinked); !errors.Is(err, workspaces.ErrNotInWorkspace) {
		t.Errorf("an unlinked code account: %v", err)
	}
	if err := s.Unlink(ctx, a.ID, accounts[1], alice); err != nil {
		t.Fatal(err)
	}
	if err := s.Holds(ctx, a.ID, accounts[1]); !errors.Is(err, workspaces.ErrNotInWorkspace) {
		t.Errorf("after unlinking: %v", err)
	}
	if err := s.Holds(ctx, "", accounts[0]); !errors.Is(err, workspaces.ErrNotInWorkspace) {
		t.Errorf("no organization: %v", err)
	}
}

// Moving a code account needs Admin on both workspaces, and its owner on its
// host when anything gets looser (#1199); a read that fails is no.
func TestMayMove(t *testing.T) {
	t.Parallel()
	a := workspaces.Account{Host: "host-a.example", OwnerID: "1", Login: "fabrikam"}
	h := &moveRoles{owner: "ada"}
	for _, c := range []struct {
		name     string
		from, to access.Role
		looser   bool
		who      string
		want     error
	}{
		{"admin of both", access.Admin, access.Admin, false, "bob", nil},
		{"admin here only", access.Admin, access.Member, false, "ada", workspaces.ErrMoveNeedsAdmin},
		{"admin there only", access.Viewer, access.Owner, false, "ada", workspaces.ErrMoveNeedsAdmin},
		{"no role", access.None, access.None, false, "ada", workspaces.ErrMoveNeedsAdmin},
		{"looser, not its owner", access.Admin, access.Admin, true, "bob", workspaces.ErrMoveLooserNeedsOwner},
		{"looser, its owner", access.Admin, access.Admin, true, "ada", nil},
		{"looser, the host doesn't answer", access.Owner, access.Owner, true, "down", workspaces.ErrMoveLooserNeedsOwner},
	} {
		if got := workspaces.MayMove(context.Background(), a, c.from, c.to, c.looser, workspaces.Person{Login: c.who}, h); !errors.Is(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	if err := workspaces.MayMove(context.Background(), workspaces.Account{}, access.Owner, access.Owner, false, workspaces.Person{}, h); !errors.Is(err, workspaces.ErrNoAccount) {
		t.Errorf("no account: %v", err)
	}
	if err := workspaces.MayMove(context.Background(), a, access.Owner, access.Owner, true, workspaces.Person{Login: "ada"}, nil); !errors.Is(err, workspaces.ErrMoveLooserNeedsOwner) {
		t.Errorf("no host to ask: %v", err)
	}
}

type moveRoles struct{ owner string }

func (m *moveRoles) AccountRole(_ context.Context, _ workspaces.Account, who workspaces.Person, _ bool) (codehost.Role, error) {
	switch who.Login {
	case m.owner:
		return codehost.RoleOwner, nil
	case "down":
		return codehost.RoleOwner, errors.New("no answer")
	}
	return codehost.RoleMember, nil
}

func (m *moveRoles) RepoRole(context.Context, workspaces.Repo, workspaces.Person, bool) (codehost.Role, error) {
	return codehost.RoleNone, errors.New("not asked")
}
