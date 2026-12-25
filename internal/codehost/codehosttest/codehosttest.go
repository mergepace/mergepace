// Package codehosttest is the conformance kit every code host adapter
// runs, and Fake, a made-up host with no events in, no approvals and no
// check: the core's tests use it to prove nothing in the core needs a
// particular vendor (docs/design/hosts, "Proof in tests").
package codehosttest

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Fixture is the data an adapter's test sets up behind its Host (an
// httptest server, a fake client) for the kit to read.
type Fixture struct {
	Host codehost.Host
	// RepoPath is a repository the host can read; it has a default branch
	// and the open change Change.
	RepoPath string
	Change   int
	// Head is the change's current head commit.
	Head string
	// Member is a login with write access to RepoPath; Stranger has none.
	Member, Stranger string
	// Missing is a repository path the host doesn't have.
	Missing string
	// Many is an open change whose files are over the host's listing limit;
	// 0 when the fixture has none (the check is then skipped).
	Many int
	// Rename renames RepoPath on the host, when the fixture can; nil skips
	// the stable-ID check.
	Rename func(newPath string)
}

// Run checks h's adapter against the kit. newFixture builds a fresh
// fixture for each check.
func Run(t *testing.T, newFixture func(t *testing.T) Fixture) {
	t.Helper()
	ctx := context.Background()

	t.Run("describes itself", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		if err := f.Host.Spec().Check(); err != nil {
			t.Fatalf("the Spec is not valid: %v", err)
		}
		if f.Host.Name() != f.Host.Spec().Name {
			t.Errorf("Name %q is not the Spec's name %q", f.Host.Name(), f.Host.Spec().Name)
		}
		in := f.Host.Info()
		if in.Title == "" || in.Nouns.Change == "" || in.Nouns.ChangePrefix == "" {
			t.Errorf("Info must give the host's title and nouns, got %+v", in)
		}
		if in.Nouns.ChangeRef(7) != in.Nouns.ChangePrefix+"7" {
			t.Errorf("ChangeRef(7) = %q", in.Nouns.ChangeRef(7))
		}
	})

	t.Run("a repository it can't read fails closed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		if _, err := f.Host.Repo(ctx, f.Missing); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Repo(%q) error = %v, want ErrNotFound", f.Missing, err)
		}
	})

	t.Run("stable IDs survive a rename", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		r, err := f.Host.Repo(ctx, f.RepoPath)
		if err != nil || r.ID == "" || r.OwnerID == "" || r.DefaultBranch == "" {
			t.Fatalf("Repo = %+v, %v: want an ID, an owner ID and a default branch", r, err)
		}
		if f.Rename == nil {
			t.Skip("this fixture can't rename")
		}
		f.Rename(f.RepoPath + "-renamed")
		again, err := f.Host.Repo(ctx, f.RepoPath+"-renamed")
		if err != nil || again.ID != r.ID {
			t.Errorf("after a rename ID = %q (%v), want %q", again.ID, err, r.ID)
		}
	})

	t.Run("reads changes and their files", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		r, err := f.Host.Repo(ctx, f.RepoPath)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := f.Host.OpenChanges(ctx, r.ID)
		if err != nil {
			t.Fatal(err)
		}
		var found bool
		for _, c := range changes {
			if c.Number == f.Change {
				found = true
				if c.HeadSHA != f.Head || c.State != codehost.ChangeOpen || c.Ref == "" {
					t.Errorf("change = %+v, want head %q, open, with a ref", c, f.Head)
				}
				if c.Created.IsZero() || c.Updated.IsZero() || c.AuthorLogin == "" {
					t.Errorf("change = %+v, want created and updated times and an author login", c)
				}
			}
		}
		if !found {
			t.Fatalf("OpenChanges lacks change %d: %+v", f.Change, changes)
		}
		files, err := f.Host.ChangeFiles(ctx, r.ID, f.Change)
		if err != nil || len(files.Paths) == 0 || files.TooMany {
			t.Errorf("ChangeFiles = %+v, %v: want a short list", files, err)
		}
		if f.Many == 0 {
			return
		}
		many, err := f.Host.ChangeFiles(ctx, r.ID, f.Many)
		if err != nil || !many.TooMany {
			t.Errorf("ChangeFiles over the limit = %+v, %v: want TooMany", many, err)
		}
	})

	t.Run("runs say what they are", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		r, err := f.Host.Repo(ctx, f.RepoPath)
		if err != nil {
			t.Fatal(err)
		}
		runs, err := f.Host.BranchRuns(ctx, r.ID, r.DefaultBranch, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range runs {
			switch run.Kind {
			case codehost.KindCI, codehost.KindCheck, codehost.KindStatus:
			default:
				t.Errorf("run %q has kind %q, want ci, check or status", run.ID, run.Kind)
			}
		}
	})

	t.Run("roles fail closed", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		r, err := f.Host.Repo(ctx, f.RepoPath)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := f.Host.Role(ctx, r.ID, f.Member); err != nil || got != codehost.RoleMember && got != codehost.RoleAdmin && got != codehost.RoleOwner {
			t.Errorf("Role(member) = %q, %v: want write or more", got, err)
		}
		if got, _ := f.Host.Role(ctx, r.ID, f.Stranger); got != codehost.RoleNone && got != codehost.RoleViewer {
			t.Errorf("Role(stranger) = %q: want none or viewer", got)
		}
		if got, _ := f.Host.Role(ctx, "no-such-repo", f.Member); got != codehost.RoleNone {
			t.Errorf("Role in an unreadable repository = %q: want none", got)
		}
	})

	t.Run("merge with a stale commit is refused", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		r, err := f.Host.Repo(ctx, f.RepoPath)
		if err != nil {
			t.Fatal(err)
		}
		err = f.Host.Merge(ctx, r.ID, f.Change, "0000000000000000000000000000000000000000")
		want := codehost.ErrStale
		if !f.Host.Caps().Has(codehost.CapMerge) {
			want = codehost.ErrUnsupported
		}
		if !errors.Is(err, want) {
			t.Errorf("Merge with a stale SHA = %v, want %v", err, want)
		}
		if changes, _ := f.Host.OpenChanges(ctx, r.ID); len(changes) == 0 {
			t.Errorf("the stale merge closed the change")
		}
	})
	t.Run("a host that can't build a train says so", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		if f.Host.Caps().Has(codehost.CapTrain) {
			t.Skip("this host builds trains: its own tests cover the calls")
		}
		r, err := f.Host.Repo(ctx, f.RepoPath)
		if err != nil {
			t.Fatal(err)
		}
		const branch = "mergepace/train/1"
		errs := map[string]error{"CreateBranch": f.Host.CreateBranch(ctx, r.ID, branch, f.Head)}
		_, errs["MergeInto"] = f.Host.MergeInto(ctx, r.ID, branch, f.Head)
		_, errs["StartCI"] = f.Host.StartCI(ctx, r.ID, branch, f.Head)
		same, err := f.Host.SameTree(ctx, r.ID, f.Head, f.Head)
		errs["SameTree"] = err
		errs["DeleteBranch"] = f.Host.DeleteBranch(ctx, r.ID, branch)
		for call, err := range errs {
			if !errors.Is(err, codehost.ErrUnsupported) {
				t.Errorf("%s = %v, want ErrUnsupported", call, err)
			}
		}
		if same {
			t.Error("SameTree said the same without being able to read it")
		}
	})
}
