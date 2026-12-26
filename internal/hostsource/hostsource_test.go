package hostsource

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/integration/oauthclient"
	"github.com/mergepace/mergepace/internal/lease"
)

var now = time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)

// forge is the made-up host as an adapter: every read needs the token of the
// call's group, and files are read by path.
type forge struct {
	*codehosttest.Fake
	token func(context.Context) (string, error)
	asked []string // the tokens the reads came with
}

func (f *forge) auth(ctx context.Context) error {
	tok, err := f.token(ctx)
	f.asked = append(f.asked, tok)
	return err
}

func (f *forge) Repo(ctx context.Context, path string) (codehost.Repo, error) {
	if err := f.auth(ctx); err != nil {
		return codehost.Repo{}, err
	}
	return f.Fake.Repo(ctx, path)
}

func (f *forge) OpenChanges(ctx context.Context, id string) ([]codehost.Change, error) {
	if err := f.auth(ctx); err != nil {
		return nil, err
	}
	return f.Fake.OpenChanges(ctx, id)
}

func (f *forge) DefaultBranch(context.Context, string, string) (string, error) {
	return "", errors.New("read by path without a check")
}

func (f *forge) BranchHead(_ context.Context, owner, name, branch string) (string, error) {
	return owner + "|" + name + "|" + branch, nil
}

func (f *forge) TreePaths(_ context.Context, owner, name, commit string) ([]string, bool, error) {
	return []string{owner + "|" + name + "|" + commit}, true, nil
}

func (f *forge) ReadFile(_ context.Context, owner, name, ref, path string) ([]byte, bool, error) {
	return []byte(owner + "|" + name + "|" + ref + "|" + path), true, nil
}

// kept is connections in memory, by path, and their groups' tokens.
type kept struct {
	repos  map[string]Found
	lost   bool
	reads  int
	linked map[string][]string // "1 on forge.example": accounts there
	away   bool                // linked can't be read
}

func (k *kept) ConnectedRepo(_ context.Context, host, path string) (Found, bool, error) {
	k.reads++
	f, ok := k.repos[host+":"+path]
	return f, ok, nil
}

func (k *kept) LinkedAccounts(_ context.Context, user int64, host string) ([]string, error) {
	if k.away {
		return nil, errors.New("away")
	}
	return k.linked[fmt.Sprintf("%d on %s", user, host)], nil
}

func (k *kept) LinkedUsers(_ context.Context, host string, accounts []string) (users []int64, err error) {
	for who, linked := range k.linked {
		var user int64
		var at string
		if _, err := fmt.Sscanf(who, "%d on %s", &user, &at); err != nil {
			return nil, err
		}
		if at == host && slices.ContainsFunc(linked, func(a string) bool { return slices.Contains(accounts, a) }) {
			users = append(users, user)
		}
	}
	return users, nil
}

func (k *kept) ConnectedPaths(_ context.Context, host string, ids []string) (paths []string, err error) {
	for name, f := range k.repos {
		if at, path, _ := strings.Cut(name, ":"); at == host && slices.Contains(ids, f.RepoID) {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func (k *kept) Token(_ context.Context, group, host string) (string, error) {
	if k.lost {
		return "", oauthclient.ErrSignInAgain
	}
	return "token of " + group + " on " + host, nil
}

// Info is what the host calls itself; one this server doesn't list has none.
func TestInfo(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	if got, ok := s.Of("forge.example:acme/web").Info(); !ok || got.Title != f.Info().Title || got.Title == "" {
		t.Errorf("a listed host: %+v, %v", got, ok)
	}
	if got, ok := s.Of("other.example:acme/web").Info(); ok {
		t.Errorf("one that isn't listed: %+v", got)
	}
}

func newForge(t *testing.T) (*Sources, *forge, *kept) {
	t.Helper()
	k := &kept{repos: map[string]Found{"forge.example:acme/apps/web": {RepoID: "r-1", GroupID: "5", OwnerID: "4"}, "forge.example:other/web": {RepoID: "r-2", GroupID: "6"}}}
	s := New(func() Store { return k }, k)
	s.Now = func() time.Time { return now }
	f := &forge{Fake: codehosttest.NewFake(), token: s.Token("forge.example")}
	f.AddRepo("r-1", "acme/apps/web")
	f.AddRepo("r-2", "other/web")
	s.Hosts["forge.example"] = f
	return s, f, k
}

// Each repository is read from its host by its ID, with its own group's token.
func TestReadsWithItsGroupsConnection(t *testing.T) {
	t.Parallel()
	s, f, k := newForge(t)
	f.AddChange("r-1", 3, "h3", codehost.Files{Paths: []string{"a.go"}})
	f.AddChange("r-2", 4, "h4", codehost.Files{TooMany: true})
	ctx := context.Background()
	for _, c := range []struct {
		repo string
		pr   int
		want string
	}{{"forge.example:acme/apps:web", 3, "a.go"}, {"forge.example:other/web", 4, "**"}} {
		r := s.Of(c.repo)
		open, err := r.OpenChanges(ctx, "", "")
		if err != nil || len(open) != 1 || open[0].Number != c.pr {
			t.Errorf("%s: %+v, %v; want change %d", c.repo, open, err, c.pr)
		}
		if files, err := r.PullFiles(ctx, "", "", c.pr); err != nil || !slices.Equal(files, []string{c.want}) {
			t.Errorf("%s: files %v, %v; want %s", c.repo, files, err, c.want)
		}
	}
	if want := []string{"token of 5 on forge.example", "token of 6 on forge.example"}; !slices.Equal(f.asked, want) {
		t.Errorf("read with %q, want %q", f.asked, want)
	}
	if k.reads != 2 {
		t.Errorf("the database was read %d times for 2 repositories", k.reads)
	}
	if !lease.Overlap("**", "deep/in/it.go") {
		t.Error("a change with too many files doesn't hold every file")
	}
}

func TestReadsHistoryAndFiles(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	f.AddMerged("r-1", 1, now.Add(-72*time.Hour), now.Add(-48*time.Hour))
	f.Put("r-1", codehost.Change{Number: 2, HeadSHA: "h2", MergeSHA: "abc", State: codehost.ChangeMerged, Created: now.Add(-3 * time.Hour), Closed: now, Merged: now}, codehost.Files{})
	f.AddRun("r-1", codehost.Run{ID: "9", Branch: "main"})
	ctx, r := context.Background(), s.Of("forge.example:acme/apps:web")
	recent, err := r.ChangesActiveSince(ctx, "", "", now.Add(-24*time.Hour))
	if err != nil || len(recent) != 1 || recent[0].Number != 2 {
		t.Errorf("since yesterday: %+v, %v; want change 2", recent, err)
	}
	if runs, err := r.CIRuns(ctx, "", "", "main", 5); err != nil || len(runs) != 1 {
		t.Errorf("runs: %+v, %v", runs, err)
	}
	if head, err := r.BranchHead(ctx, "", "", "main"); err != nil || head != "acme/apps|web|main" {
		t.Errorf("head: %s, %v", head, err)
	}
	if paths, _, err := r.TreePaths(ctx, "", "", "c1"); err != nil || paths[0] != "acme/apps|web|c1" {
		t.Errorf("tree: %v, %v", paths, err)
	}
	if b, _, err := r.ReadFile(ctx, "", "", "main", "x.yml"); err != nil || string(b) != "acme/apps|web|main|x.yml" {
		t.Errorf("file: %s, %v", b, err)
	}
}

// A commit names the change whose merge made it, and only that one.
func TestMergedPullForCommit(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	f.Put("r-1", codehost.Change{Number: 2, HeadSHA: "h2", MergeSHA: "abc", State: codehost.ChangeMerged}, codehost.Files{})
	f.Put("r-1", codehost.Change{Number: 3, HeadSHA: "h3", State: codehost.ChangeOpen}, codehost.Files{})
	r := s.Of("forge.example:acme/apps:web")
	for sha, want := range map[string]int{"abc": 2, "h2": 0, "h3": 0, "zzz": 0} {
		if n, err := r.MergedPullForCommit(context.Background(), "", "", sha); err != nil || n != want {
			t.Errorf("%s: %d, %v; want %d", sha, n, err, want)
		}
	}
}

// What can't be read says why, and is never read some other way.
func TestRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, f, k := newForge(t)
	if r := s.Of("acme/web"); r != nil {
		t.Error("a repository on the main host has a reader here")
	}
	for repo, want := range map[string]error{
		"gone.example:acme/web":       errNotListed,
		"forge.example:acme/a//b":     errNotListed,
		":acme/web":                   errNotListed,
		"forge.example:acme/unpicked": ErrNotConnected,
	} {
		if _, err := s.Of(repo).DefaultBranch(ctx, "", ""); !errors.Is(err, want) {
			t.Errorf("%s: %v, want %v", repo, err, want)
		}
	}
	web := s.Of("forge.example:acme/apps:web")
	if b, err := web.DefaultBranch(ctx, "", ""); err != nil || b == "" {
		t.Errorf("default branch: %q, %v", b, err)
	}
	// Another repository took its path.
	f.Rename("r-1", "acme/moved")
	f.AddRepo("r-3", "acme/apps/web")
	if _, err := web.DefaultBranch(ctx, "", ""); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("another repository's branch was read: %v", err)
	}
	k.lost = true
	if _, err := web.OpenChanges(ctx, "", ""); !errors.Is(err, ErrAccessLost) {
		t.Errorf("a lost connection: %v", err)
	}
	if _, err := s.Token("forge.example")(ctx); !errors.Is(err, errNoGroup) {
		t.Errorf("a call for no group: %v", err)
	}
	s.Store = func() Store { return nil }
	if _, err := s.Of("forge.example:other/web").OpenChanges(ctx, "", ""); !errors.Is(err, errNoDatabase) {
		t.Errorf("no database: %v", err)
	}
}

// linkForge is the made-up host with pages for changes and issues.
type linkForge struct{ *forge }

func (linkForge) ChangeLink(repo string, n int) (string, bool) {
	return fmt.Sprintf("https://forge.example/%s/changes/%d", repo, n), n > 0
}

func (linkForge) IssueLink(repo string, n int) (string, bool) {
	return fmt.Sprintf("https://forge.example/%s/tickets/%d", repo, n), n > 0
}

func TestChangeAndIssueLinks(t *testing.T) {
	t.Parallel()
	s, f, _ := newForge(t)
	s.Hosts["linked.example"] = linkForge{f}
	r := s.Of("linked.example:acme/web")
	if got, ok := r.ChangeLink(7); !ok || got != "https://forge.example/acme/web/changes/7" {
		t.Errorf("ChangeLink = %q, %v", got, ok)
	}
	if got, ok := r.IssueLink(3); !ok || got != "https://forge.example/acme/web/tickets/3" {
		t.Errorf("IssueLink = %q, %v", got, ok)
	}
	// A host that isn't listed, and one whose adapter has no such pages, give
	// false, so the link goes to Mergepace's own page.
	for _, repo := range []string{"other.example:acme/web", "forge.example:acme/apps/web"} {
		o := s.Of(repo)
		if got, ok := o.ChangeLink(7); ok {
			t.Errorf("%s ChangeLink = %q, want none", repo, got)
		}
		if got, ok := o.IssueLink(3); ok {
			t.Errorf("%s IssueLink = %q, want none", repo, got)
		}
	}
}
