package github

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// away is a repository on another host, in memory.
type away struct {
	noRepo // what a test doesn't need answers an error
	detail codehost.ChangeDetail
	files  codehost.Patches
	runs   []codehost.Run
	reads  int
}

func (a *away) Change(_ context.Context, n int) (codehost.ChangeDetail, error) {
	if n != a.detail.Number {
		return codehost.ChangeDetail{}, codehost.ErrNotFound
	}
	return a.detail, nil
}

func (a *away) Patches(context.Context, int) (codehost.Patches, error) {
	a.reads++
	return a.files, nil
}

func (a *away) Runs(_ context.Context, n int, sha string) ([]codehost.Run, error) {
	if n != a.detail.Number || sha != a.detail.HeadSHA {
		return nil, errors.New("the runs of another change")
	}
	return a.runs, nil
}

func (a *away) Reviews(context.Context, int) ([]codehost.Review, error) {
	return []codehost.Review{{AccountID: "77", Login: "ana"}}, nil
}

func (a *away) Notes(context.Context, int) ([]codehost.Note, error) {
	return []codehost.Note{{AccountID: "77", Login: "ana"}}, nil
}

func (a *away) RoleOf(context.Context, string) (codehost.Role, error) {
	return codehost.RoleMember, nil
}
func (a *away) Writers(context.Context) ([]string, error) { return []string{"ana", "Ben"}, nil }

func (a *away) Makers(_ context.Context, n int) ([]string, error) {
	if n != a.detail.Number {
		return []string{"ana"}, codehost.ErrMakersUnknown
	}
	return []string{"ana", "ben"}, nil
}

func (a *away) AheadOf(_ context.Context, base, head string) (codehost.Ahead, error) {
	if base == head {
		return codehost.Ahead{Complete: true}, nil
	}
	return codehost.Ahead{Commits: []string{"c"}, Files: []string{"a.go"}, Complete: true}, nil
}

// withAlerts is away on a host with a list of security alerts.
type withAlerts struct {
	away
	open int
	err  error
}

func (a *withAlerts) OpenAlerts(context.Context) (int, error) { return a.open, a.err }

// A host that lists security alerts says how many are open; one that has no list
// isn't one without alerts.
func TestAlertsOfAnotherHost(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		repo withAlerts
		want error
	}{
		"none": {repo: withAlerts{}}, "one": {repo: withAlerts{open: 1}},
		"no list": {withAlerts{err: codehost.ErrUnsupported}, ErrNoAccess}, "not found": {withAlerts{err: codehost.ErrNotFound}, ErrNoAccess},
	} {
		if n, err := NewHostPulls(&c.repo).OpenSecurityAlerts(context.Background(), "", ""); n != c.repo.open || !errors.Is(err, c.want) {
			t.Errorf("%s: %d, %v", name, n, err)
		}
	}
}

func TestPullsOfAnotherHost(t *testing.T) {
	t.Parallel()
	ctx, conflicts := context.Background(), true
	a := &away{detail: codehost.ChangeDetail{Change: codehost.Change{Number: 7, Head: "feat", HeadSHA: "h", Base: "main", AuthorID: "77", AuthorLogin: "ana",
		State: codehost.ChangeOpen, Labels: []string{"x"}}, Body: "Fixes mp-1", BaseSHA: "b", Conflicts: &conflicts},
		files: codehost.Patches{Complete: true, Files: []codehost.FilePatch{{Path: "a.go", Additions: 2, Deletions: 1}, {Path: "new", Previous: "old", Link: true}}}}
	h := NewHostPulls(a)

	p, err := h.GetPull(ctx, "forge.example:acme", "web", 7)
	if err != nil || p.State != "open" || p.Head.SHA != "h" || p.Base.SHA != "b" || p.Additions != 2 || p.Deletions != 1 || p.ChangedFiles != 2 ||
		p.Mergeable == nil || *p.Mergeable || p.User.Login != "ana" || p.Author().FromFork || p.Labels[0].Name != "x" {
		t.Errorf("the pull request: %+v, %v", p, err)
	}
	if p.User.ID != 0 {
		t.Error("it gives an account number of another host")
	}
	c, err := h.PullChangesAt(ctx, "", "", 7, "h", "b")
	if err != nil || !slices.Equal(c.Files, []string{"a.go", "new", "old"}) || !slices.Equal(c.Submodules, []string{"new", "old"}) || c.Entries != 2 {
		t.Errorf("its files: %+v, %v", c, err)
	}
	if a.reads != 1 {
		t.Errorf("the files were read %d times", a.reads)
	}

	if c, err := h.CompareCommits(ctx, "", "", "h", "main"); err != nil || c.Status != "diverged" || c.AheadBy != 1 || !c.FilesComplete || len(c.Files) != 1 {
		t.Errorf("with main ahead: %+v, %v", c, err)
	}
	if c, err := h.CompareCommits(ctx, "", "", "main", "main"); err != nil || c.Status != "behind" || c.AheadBy != 0 {
		t.Errorf("with main where it was: %+v, %v", c, err)
	}

	// What it can't tell.
	if who, err := h.PullCommitPeople(ctx, "", "", 7); err != nil || !slices.Equal(who, []CommitPerson{{Login: "ana"}, {Login: "ben"}}) {
		t.Errorf("who made it: %v, %v", who, err)
	}
	if who, err := h.PullCommitPeople(ctx, "", "", 8); !errors.Is(err, ErrTooManyCommits) || len(who) != 1 {
		t.Errorf("who made one that not everyone is told of: %v, %v", who, err)
	}
	if _, err := NewHostPulls("no reader").PullCommitPeople(ctx, "", "", 7); err == nil || errors.Is(err, ErrTooManyCommits) {
		t.Errorf("a reader that can't read it answers: %v", err)
	}
	if _, err := h.OpenSecurityAlerts(ctx, "", ""); !errors.Is(err, ErrNoAccess) {
		t.Errorf("its alerts: %v", err)
	}
	reviews, _ := h.ChangeReviews(ctx, "", "", 7)
	notes, _ := h.ChangeNotes(ctx, "", "", 7)
	if reviews[0].AccountID != "" || notes[0].AccountID != "" {
		t.Error("a review or comment gives an account number of another host")
	}
	if perm, id, err := h.Permission(ctx, "", "", "ana"); perm != "write" || id != 0 || err != nil {
		t.Errorf("ana may %q there, number %d, %v", perm, id, err)
	}
	if who, err := h.Approvers(ctx, "", "", "ben"); err != nil || !slices.Equal(who, []string{"ana"}) {
		t.Errorf("who can approve: %v, %v", who, err)
	}
	if _, err := h.GetPull(ctx, "", "", 8); !errors.Is(err, ErrNotFound) {
		t.Errorf("one that isn't there: %v", err)
	}
	if _, err := NewHostPulls("no reader").GetPull(ctx, "", "", 7); err == nil {
		t.Error("a reader that can't read it answers")
	}

	// Lines and files left out.
	a.files = codehost.Patches{Files: []codehost.FilePatch{{Path: "a.go", Cut: true}}}
	p, err = NewHostPulls(a).GetPull(ctx, "", "", 7)
	if err != nil || p.Additions < 1<<20 || p.ChangedFiles != 2 {
		t.Errorf("with a file left out: %d lines, %d files, %v", p.Additions, p.ChangedFiles, err)
	}
}

func TestChecksOfAnotherHost(t *testing.T) {
	t.Parallel()
	at := time.Unix(100, 0)
	pass := codehost.Run{Status: codehost.RunFinished, Result: codehost.RunPassed}
	fail := codehost.Run{Name: "Pipeline", Status: codehost.RunFinished, Result: codehost.RunFailed}
	stop := codehost.Run{Status: codehost.RunFinished, Result: codehost.RunCancelled, Finished: at}
	wait := codehost.Run{Status: codehost.RunQueued, Created: at}
	for want, runs := range map[string][][]codehost.Run{
		ChecksNone:    {nil},
		ChecksPassing: {{pass}, {pass, pass}},
		ChecksPending: {{pass, wait}, {stop, wait}},
		ChecksFailing: {{fail}, {pass, fail}, {fail, wait}},
		ChecksStopped: {{pass, stop}},
	} {
		for _, list := range runs {
			if ci := ciOf(list); ci.State != want {
				t.Errorf("%v: %s, want %s", list, ci.State, want)
			}
		}
	}
	if ci := ciOf([]codehost.Run{wait}); !ci.QueuedSince.Equal(at) {
		t.Errorf("waits since %v", ci.QueuedSince)
	}
}
