package githubhost

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

// fakeAPI is a made-up GitHub with one repository.
type fakeAPI struct {
	full    string
	head    string
	merged  bool
	revert  string
	runs    []github.CheckRun
	appID   int64
	perm    map[string]string
	repoErr error // GetRepo fails with this, when set
	putErr  error // PutCheckRun and CreateCheckRun fail with this, when set
	created []github.CheckRun
	prevSt  string // PutCheckRun says this was the old status
	prevCon string // and this the old conclusion
	// The train's branch calls: what was asked, and what to answer.
	calls    []string
	mergeErr error
	trees    map[string]string
}

func (f *fakeAPI) path(owner, name string) bool { return owner+"/"+name == f.full }

func notFound() error { return &github.Error{Status: http.StatusNotFound, Path: "x"} }

func (f *fakeAPI) GetRepo(_ context.Context, owner, name string) (github.Repo, error) {
	if f.repoErr != nil {
		return github.Repo{}, f.repoErr
	}
	if !f.path(owner, name) {
		return github.Repo{}, notFound()
	}
	r := github.Repo{ID: 42, FullName: f.full, DefaultBranch: "main", Private: true}
	r.Owner = github.RepoOwner{Login: owner, ID: 7, Type: "Organization"}
	return r, nil
}

func (f *fakeAPI) OpenPulls(_ context.Context, owner, name string) ([]github.PullRequest, error) {
	if !f.path(owner, name) {
		return nil, notFound()
	}
	var p github.PullRequest
	p.Number, p.State, p.Title = 1, "open", "t"
	p.Head.SHA, p.Head.Ref = f.head, "b"
	p.CreatedAt, p.UpdatedAt = time.Unix(1, 0), time.Unix(2, 0)
	p.User.Login, p.User.Type = "dev", "User"
	p.Head.Repo = &github.Repo{FullName: f.full}
	p.Base.Repo = &github.Repo{FullName: f.full}
	return []github.PullRequest{p}, nil
}

func (f *fakeAPI) PullFileList(_ context.Context, _, _ string, number int) ([]string, int, error) {
	if number == 2 {
		return []string{"a"}, 1, nil
	}
	return []string{"a.go"}, 1, nil
}

func (f *fakeAPI) GetPull(_ context.Context, _, _ string, number int) (github.PullDetail, error) {
	if number == 2 {
		return github.PullDetail{ChangedFiles: 3001}, nil
	}
	return github.PullDetail{ChangedFiles: 1}, nil
}

func (f *fakeAPI) BranchRuns(context.Context, string, string, string, int) ([]github.Run, error) {
	t := time.Unix(100, 0)
	return []github.Run{
		{ID: 1, Status: "completed", Conclusion: "success", UpdatedAt: t, Event: "push", Path: ".github/workflows/ci.yml", RunAttempt: 2, HTMLURL: "https://github.com/acme/app/actions/runs/1"},
		{ID: 2, Status: "completed", Conclusion: "startup_failure"},
		{ID: 3, Status: "in_progress"},
		{ID: 4, Status: "queued"},
	}, nil
}

func (f *fakeAPI) PullsActiveSince(context.Context, string, string, time.Time) ([]github.PullRequest, error) {
	var in, before, after github.PullRequest
	in.Number, in.BaseRef, in.CreatedAt = 1, "main", time.Unix(150, 0)
	in.User.Login, in.User.Type = "dev", "User"
	before = in
	before.Number = 2
	closed := time.Unix(50, 0)
	before.ClosedAt = &closed // closed before the window
	after = in
	after.Number, after.CreatedAt = 3, time.Unix(500, 0) // created after it
	return []github.PullRequest{in, before, after}, nil
}

func (f *fakeAPI) RunsBetween(context.Context, string, string, time.Time, time.Time) ([]github.Run, error) {
	return []github.Run{
		{ID: 1, HeadBranch: "main", Status: "completed", Conclusion: "timed_out", CreatedAt: time.Unix(120, 0)},
		{ID: 2, HeadBranch: "dev", Status: "completed", Conclusion: "startup_failure", CreatedAt: time.Unix(130, 0)},
		{ID: 3, HeadBranch: "main", Status: "completed", Conclusion: "failure"},
		{ID: 4, HeadBranch: "main", Status: "completed", Conclusion: "stale"},
		{ID: 5, HeadBranch: "main", Status: "completed", Conclusion: "success"},
	}, nil
}

func (f *fakeAPI) QueuedRuns(context.Context, string, string) (int, error) { return 3, nil }
func (f *fakeAPI) PullsForCommit(context.Context, string, string, string) ([]int, error) {
	return []int{1}, nil
}

func (f *fakeAPI) Permission(_ context.Context, _, _, login string) (string, int64, error) {
	if p, ok := f.perm[login]; ok {
		return p, 1, nil
	}
	return "none", 0, nil
}

func (f *fakeAPI) PullReviews(context.Context, string, string, int) ([]github.Review, error) {
	r := github.Review{State: "APPROVED", CommitID: "abc"}
	r.User.ID, r.User.Login = 5, "rev"
	c := github.Review{State: "CHANGES_REQUESTED"}
	d := github.Review{State: "COMMENTED"}
	return []github.Review{r, c, d}, nil
}

func (f *fakeAPI) PullComments(context.Context, string, string, int) ([]github.Comment, error) {
	var c github.Comment
	c.Body, c.User.Login = "Review on abc: Approve", "bot"
	c.CreatedAt = time.Unix(10, 0)
	c.UpdatedAt = time.Unix(20, 0)
	return []github.Comment{c}, nil
}

func (f *fakeAPI) MergePull(_ context.Context, _, _ string, _ int, sha, method string) error {
	if sha != f.head {
		return &github.Error{Status: http.StatusConflict, Path: "merge"}
	}
	if method != "squash" {
		return errors.New("unexpected method " + method)
	}
	f.merged = true
	return nil
}

func (f *fakeAPI) CreateCheckRun(_ context.Context, owner, name string, run github.CheckRun) error {
	if !f.path(owner, name) {
		return notFound()
	}
	if f.putErr != nil {
		return f.putErr
	}
	f.created = append(f.created, run)
	return nil
}

func (f *fakeAPI) PutCheckRun(_ context.Context, owner, name string, appID int64, run github.CheckRun) (string, string, error) {
	if !f.path(owner, name) {
		return "", "", notFound()
	}
	if f.putErr != nil {
		return "", "", f.putErr
	}
	f.appID = appID
	f.runs = append(f.runs, run)
	return f.prevSt, f.prevCon, nil
}

func (f *fakeAPI) RevertPullRequest(_ context.Context, owner, name string, number int, title, body string) (github.PullRequest, error) {
	if !f.path(owner, name) {
		return github.PullRequest{}, notFound()
	}
	if number != 1 {
		return github.PullRequest{}, github.ErrNotMerged
	}
	f.revert = title + "|" + body
	p := github.PullRequest{Number: 9, Title: title, State: "open", BaseRef: "main"}
	p.Head.Ref = "revert-1"
	p.Base.Repo = &github.Repo{FullName: f.full}
	return p, nil
}

func (f *fakeAPI) CommitParents(context.Context, string, string, string) ([]string, error) {
	return nil, notFound()
}

func (f *fakeAPI) CompareCommits(context.Context, string, string, string, string) (github.Compare, error) {
	return github.Compare{}, notFound()
}

func (f *fakeAPI) CreateBranch(_ context.Context, owner, name, branch, sha string) error {
	f.calls = append(f.calls, "create "+owner+"/"+name+" "+branch+" "+sha)
	return nil
}

func (f *fakeAPI) MergeIntoBranch(_ context.Context, owner, name, branch, head, _ string) (string, error) {
	f.calls = append(f.calls, "merge "+branch+" "+head)
	if f.mergeErr != nil {
		return "", f.mergeErr
	}
	return "new-" + head, nil
}

func (f *fakeAPI) CommitTree(_ context.Context, _, _, sha string) (string, error) {
	t, ok := f.trees[sha]
	if !ok {
		return "", notFound()
	}
	return t, nil
}

func (f *fakeAPI) DeleteBranch(_ context.Context, _, _, branch string) error {
	f.calls = append(f.calls, "delete "+branch)
	return nil
}

func newFixture(t *testing.T) codehosttest.Fixture {
	api := &fakeAPI{full: "acme/app", head: "abc123", perm: map[string]string{"dev": "write", "boss": "admin"}}
	return codehosttest.Fixture{
		Host: NewAdapter(api, "gh", "", ""), RepoPath: "acme/app", Change: 1, Head: "abc123",
		Member: "dev", Stranger: "eve", Missing: "acme/none", Many: 2,
		Rename: func(p string) { api.full = p },
	}
}

func TestAdapterPassesTheCodeHostKit(t *testing.T) { t.Parallel(); codehosttest.Run(t, newFixture) }

func TestAdapterWords(t *testing.T) {
	t.Parallel()
	in := NewAdapter(&fakeAPI{}, "gh", "https://ghe.example/", "").Info()
	if in.BaseURL != "https://ghe.example" || in.Title != "GitHub" || in.Nouns.ChangeRef(12) != "#12" || in.Nouns.Change != "pull request" {
		t.Errorf("Info = %+v", in)
	}
	if in.BillingHint != "on GitHub-hosted runners check Settings → Billing (payments and the spending limit)" {
		t.Errorf("BillingHint = %q", in.BillingHint)
	}
}

func TestAdapterMapsRunsReviewsAndRoles(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	h := f.Host
	r, _ := h.Repo(ctx, "acme/app")
	if r.Visibility != codehost.Private || r.WebURL != "https://github.com/acme/app" || r.OwnerID != "7" {
		t.Errorf("Repo = %+v", r)
	}
	runs, _ := h.BranchRuns(ctx, r.ID, "main", 4)
	want := []struct {
		s codehost.RunStatus
		r codehost.RunResult
	}{{codehost.RunFinished, codehost.RunPassed}, {codehost.RunFinished, codehost.RunFailed}, {codehost.RunRunning, ""}, {codehost.RunQueued, ""}}
	for i, w := range want {
		if runs[i].Status != w.s || runs[i].Result != w.r {
			t.Errorf("run %d = %s/%s, want %s/%s", i, runs[i].Status, runs[i].Result, w.s, w.r)
		}
	}
	revs, _ := h.Reviews(ctx, r.ID, 1)
	if revs[0].Verdict != codehost.Approve || revs[0].AccountID != "5" || revs[0].Login != "rev" || revs[0].SHA != "abc" ||
		revs[1].Verdict != codehost.RequestChanges || revs[1].AccountID != "" || revs[2].Verdict != codehost.Comment {
		t.Errorf("Reviews = %+v", revs)
	}
	notes, _ := h.Notes(ctx, r.ID, 1)
	if len(notes) != 1 || notes[0].AccountID != "" || notes[0].Login != "bot" || !notes[0].At.Equal(time.Unix(10, 0)) || notes[0].Unedited || !strings.HasPrefix(notes[0].Body, "Review on") {
		t.Errorf("Notes = %+v", notes)
	}
	if got, _ := h.Role(ctx, r.ID, "boss"); got != codehost.RoleAdmin {
		t.Errorf("admin = %q", got)
	}
	if n, _ := h.QueuedRuns(ctx, r.ID); n != 3 {
		t.Errorf("QueuedRuns = %d", n)
	}
	if c, err := h.ChangeForCommit(ctx, r.ID, "abc123"); err != nil || c.Number != 1 {
		t.Errorf("ChangeForCommit = %+v, %v", c, err)
	}
}

func TestAdapterFillsWhatTheCoreReadsOfAChange(t *testing.T) {
	t.Parallel()
	closed, merged := time.Unix(5, 0), time.Unix(6, 0)
	var own, fork, bot, gone, done github.PullRequest
	own.Head.Repo, own.Base.Repo = &github.Repo{FullName: "Acme/App"}, &github.Repo{FullName: "acme/app"}
	own.User.Login, own.User.Type = "dev", "User"
	own.CreatedAt, own.UpdatedAt = time.Unix(1, 0), time.Unix(2, 0)
	fork = own
	fork.Head.Repo = &github.Repo{FullName: "eve/app"}
	bot = own
	bot.User.Type = "Bot"
	gone = own
	gone.Head.Repo = nil
	done = own
	done.ClosedAt, done.MergedAt = &closed, &merged
	unknown := own
	unknown.User.Type = ""
	a := NewAdapter(&fakeAPI{}, "gh", "", "")
	tests := []struct {
		name          string
		p             github.PullRequest
		bot, fork     bool
		closed, merge time.Time
	}{
		{"own branch by a person", own, false, false, time.Time{}, time.Time{}},
		{"from a fork", fork, false, true, time.Time{}, time.Time{}},
		{"by a bot", bot, true, false, time.Time{}, time.Time{}},
		{"fork deleted: unknown reads as a fork", gone, false, true, time.Time{}, time.Time{}},
		{"author type unknown reads as a bot", unknown, true, false, time.Time{}, time.Time{}},
		{"merged", done, false, false, closed, merged},
	}
	for _, tc := range tests {
		c := a.change(tc.p)
		if c.AuthorLogin != "dev" || c.AuthorIsBot != tc.bot || c.FromFork != tc.fork ||
			!c.Created.Equal(time.Unix(1, 0)) || !c.Updated.Equal(time.Unix(2, 0)) || !c.Closed.Equal(tc.closed) || !c.Merged.Equal(tc.merge) {
			t.Errorf("%s: change = %+v", tc.name, c)
		}
	}
}

func TestAdapterFillsWhatTheCoreReadsOfARun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newFixture(t).Host
	r, _ := h.Repo(ctx, "acme/app")
	runs, _ := h.BranchRuns(ctx, r.ID, "main", 4)
	got := runs[0]
	if got.Kind != codehost.KindCI || got.Event != "push" || got.WorkflowPath != ".github/workflows/ci.yml" || got.Attempt != 2 ||
		got.WebURL != "https://github.com/acme/app/actions/runs/1" || !got.Updated.Equal(time.Unix(100, 0)) {
		t.Errorf("run = %+v", got)
	}
	for in, want := range map[string]codehost.RunKind{"": codehost.KindCI, github.RunCheck: codehost.KindCheck, github.RunStatus: codehost.KindStatus, "other": codehost.KindCheck} {
		if k := (github.Run{Kind: in}).Neutral().Kind; k != want {
			t.Errorf("kind %q = %q, want %q", in, k, want)
		}
	}
}

// manyNotes is a client whose pull requests have as many comments as it
// reads, so the newest may be missing.
type manyNotes struct{ *fakeAPI }

func (manyNotes) PullComments(context.Context, string, string, int) ([]github.Comment, error) {
	return make([]github.Comment, maxNotes), nil
}

func TestAdapterGivesNoShortListOfNotes(t *testing.T) {
	t.Parallel()
	h := NewAdapter(manyNotes{&fakeAPI{full: "acme/app"}}, "gh", "", "")
	r, err := h.Repo(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := h.Notes(context.Background(), r.ID, 1); !errors.Is(err, errTooManyNotes) || got != nil {
		t.Errorf("a full list of notes = %d, %v: want an error", len(got), err)
	}
}

func TestAdapterMergesOnlyTheNamedCommit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t)
	r, _ := f.Host.Repo(ctx, "acme/app")
	if err := f.Host.Merge(ctx, r.ID, 1, "old"); !errors.Is(err, codehost.ErrStale) {
		t.Errorf("stale merge = %v, want ErrStale", err)
	}
	if err := f.Host.Merge(ctx, r.ID, 1, "abc123"); err != nil {
		t.Errorf("merge = %v", err)
	}
	if err := f.Host.Merge(ctx, "999", 1, "abc123"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("merge in a repository it hasn't read = %v, want ErrNotFound", err)
	}
}

func TestAdapterReadsWindows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := newFixture(t).Host
	r, _ := h.Repo(ctx, "acme/app")
	w, ok := h.(codehost.Windowed)
	if !ok {
		t.Fatal("the GitHub adapter must read windows")
	}
	from, to := time.Unix(100, 0), time.Unix(200, 0)
	cs, err := w.ChangesBetween(ctx, r.ID, from, to)
	if err != nil || len(cs) != 1 || cs[0].Number != 1 || cs[0].Base != "main" || cs[0].WebURL != "https://github.com/acme/app/pull/1" {
		t.Errorf("ChangesBetween = %+v, %v; want only #1", cs, err)
	}
	rs, err := w.RunsBetween(ctx, r.ID, "", from, to)
	if err != nil || len(rs) != 5 {
		t.Fatalf("RunsBetween = %+v, %v", rs, err)
	}
	wantFail := []codehost.RunFailure{codehost.FailureTimedOut, codehost.FailureStartup, codehost.FailureTests, codehost.FailureOther, ""}
	for i, want := range wantFail {
		if rs[i].Failure != want {
			t.Errorf("run %d failure = %q, want %q", i+1, rs[i].Failure, want)
		}
		if (want != "") != (rs[i].Result == codehost.RunFailed) {
			t.Errorf("run %d: failure %q with result %q", i+1, rs[i].Failure, rs[i].Result)
		}
	}
	if !rs[0].Created.Equal(time.Unix(120, 0)) {
		t.Errorf("Created = %v", rs[0].Created)
	}
	if dev, _ := w.RunsBetween(ctx, r.ID, "dev", from, to); len(dev) != 1 || dev[0].ID != "2" {
		t.Errorf("RunsBetween(dev) = %+v", dev)
	}
	if _, err := w.RunsBetween(ctx, "999", "", from, to); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("unread repository = %v, want ErrNotFound", err)
	}
}

// ChangedPaths is the one files read: a pull request ChangeFiles calls "too
// many to list" (it reads the pull request too) still lists what GitHub gave,
// as history replay always counted it; an unread repository is not found.
func TestAdapterChangedPaths(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	h := NewAdapter(&fakeAPI{full: "acme/app"}, "gh", "", "")
	r, _ := h.Repo(ctx, "acme/app")
	var pl codehost.PathLister = h
	if got, err := pl.ChangedPaths(ctx, r.ID, 2); err != nil || len(got) != 1 || got[0] != "a" {
		t.Errorf("ChangedPaths = %v, %v; want [a]", got, err)
	}
	if f, err := h.ChangeFiles(ctx, r.ID, 2); err != nil || !f.TooMany {
		t.Errorf("ChangeFiles = %+v, %v; want TooMany (the test's point of comparison)", f, err)
	}
	if _, err := pl.ChangedPaths(ctx, "999", 1); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a repository it hasn't read = %v, want ErrNotFound", err)
	}
}

func TestAdapterRevertsAMerge(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := &fakeAPI{full: "acme/app", head: "abc123"}
	h := NewAdapter(api, "gh", "", "")
	r, _ := h.Repo(ctx, "acme/app")
	var rv codehost.Reverter = h
	c, err := rv.RevertChange(ctx, r.ID, 1, "Undo #1", "Undoes #1")
	if err != nil || c.Number != 9 || c.Head != "revert-1" || c.Base != "main" || c.State != codehost.ChangeOpen || c.WebURL != "https://github.com/acme/app/pull/9" {
		t.Errorf("RevertChange = %+v, %v", c, err)
	}
	if api.revert != "Undo #1|Undoes #1" {
		t.Errorf("the host got %q", api.revert)
	}
	if _, err := rv.RevertChange(ctx, r.ID, 2, "t", "b"); !errors.Is(err, github.ErrNotMerged) {
		t.Errorf("an unmerged change = %v, want an error", err)
	}
	if _, err := rv.RevertChange(ctx, "999", 1, "t", "b"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a repository it hasn't read = %v, want ErrNotFound", err)
	}
}

func TestAdapterReportsTheMergeCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := &fakeAPI{full: "acme/app", head: "abc123"}
	h := NewAdapter(api, "gh", "", "").WithApp(42)
	r, _ := h.Repo(ctx, "acme/app")
	var cr codehost.CheckReporter = h
	long := strings.Repeat("é", maxSummary+5)
	for _, tc := range []struct {
		state            codehost.CheckState
		status, conclude string
	}{
		{codehost.CheckPending, "in_progress", ""},
		{codehost.CheckPass, "completed", "success"},
		{codehost.CheckFail, "completed", "failure"},
		{codehost.CheckNeutral, "completed", "neutral"},
		{"weird", "completed", "failure"},
		{"", "completed", "failure"},
	} {
		api.runs = nil
		err := cr.ReportCheck(ctx, r.ID, "sha1", codehost.Check{State: tc.state, Title: "T", Summary: "S", URL: "https://mp/x"})
		if err != nil || len(api.runs) != 1 {
			t.Fatalf("%q: %v, runs %d", tc.state, err, len(api.runs))
		}
		g := api.runs[0]
		if g.Name != "Mergepace merge rules" || g.HeadSHA != "sha1" || g.Status != tc.status || g.Conclusion != tc.conclude ||
			g.DetailsURL != "https://mp/x" || g.Output.Title != "T" || g.Output.Summary != "S" || api.appID != 42 {
			t.Errorf("%q sent %+v (app %d)", tc.state, g, api.appID)
		}
	}
	api.runs = nil
	if err := cr.ReportCheck(ctx, r.ID, "sha1", codehost.Check{State: codehost.CheckPass, Summary: long}); err != nil {
		t.Fatal(err)
	}
	if n := len([]rune(api.runs[0].Output.Summary)); n != maxSummary {
		t.Errorf("summary has %d characters, want %d", n, maxSummary)
	}
	if err := cr.ReportCheck(ctx, "999", "sha1", codehost.Check{State: codehost.CheckPass}); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("an unread repository = %v, want ErrNotFound", err)
	}
}

// A fresh check is one write with no read; the previous verdict is told
// when the existing run was read.
func TestAdapterReportCheckFreshAndPrevious(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := &fakeAPI{full: "acme/app", head: "abc123", prevSt: "completed", prevCon: "success"}
	h := NewAdapter(api, "gh", "", "")
	r, _ := h.Repo(ctx, "acme/app")
	var cp codehost.CheckPrevious = h
	prev, err := cp.ReportCheckPrevious(ctx, r.ID, "sha1", codehost.Check{State: codehost.CheckFail})
	if err != nil || prev != codehost.CheckPass || len(api.runs) != 1 {
		t.Fatalf("update: prev %q, %v, runs %d", prev, err, len(api.runs))
	}
	prev, err = cp.ReportCheckPrevious(ctx, r.ID, "sha1", codehost.Check{State: codehost.CheckPending, Fresh: true})
	if err != nil || prev != "" || len(api.runs) != 1 || len(api.created) != 1 || api.created[0].Status != "in_progress" || api.created[0].Name != CheckName {
		t.Fatalf("fresh: prev %q, %v, put %d, created %+v", prev, err, len(api.runs), api.created)
	}
}

// A refused check is told from a gone repository and a rate limit, as the
// core needs: "not accessible by integration" is a refusal, never "not found".
func TestAdapterReportCheckErrors(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	api := &fakeAPI{full: "acme/app", head: "abc123"}
	h := NewAdapter(api, "gh", "", "")
	r, _ := h.Repo(ctx, "acme/app")
	forbidden := func(body string) error { return &github.Error{Status: http.StatusForbidden, Path: "x", Body: body} }
	ck := codehost.Check{State: codehost.CheckPass}
	api.putErr = forbidden(`{"message":"Resource not accessible by integration"}`)
	var refused *codehost.RefusedError
	if err := h.ReportCheck(ctx, r.ID, "sha1", ck); !errors.As(err, &refused) || errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a missing permission = %v, want a RefusedError", err)
	}
	api.putErr = forbidden(`{"message":"You have exceeded a secondary rate limit"}`)
	if err := h.ReportCheck(ctx, r.ID, "sha1", ck); err == nil || errors.As(err, &refused) || errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a rate limit = %v, want a plain error to try again", err)
	}
	api.putErr = notFound()
	if err := h.ReportCheck(ctx, r.ID, "sha1", ck); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("a gone repository = %v, want ErrNotFound", err)
	}
}

// ChangeOf carries what callers decide on (branch, author, fork) and leaves
// the web link to the adapter, which knows the host's address.
func TestChangeOf(t *testing.T) {
	t.Parallel()
	var p github.PullRequest
	p.Number = 7
	p.User.Login = "claude-bot[bot]"
	p.Head.Ref = "claude/x"
	c := p.Neutral()
	if c.Number != 7 || c.Head != "claude/x" || c.AuthorLogin != "claude-bot[bot]" || !c.AuthorIsBot {
		t.Fatalf("ChangeOf = %+v", c)
	}
	if !c.FromFork {
		t.Error("a pull request with no head repository must count as from a fork (the stricter reading)")
	}
	if c.WebURL != "" {
		t.Errorf("ChangeOf set WebURL %q; only the adapter knows the host's address", c.WebURL)
	}
}

// The merge commit is kept for a merged pull request only: an open one has
// a trial merge commit GitHub makes, which isn't on the base branch.
func TestChangeOfMergeSHA(t *testing.T) {
	t.Parallel()
	var p github.PullRequest
	p.MergeCommitSHA = "abc123"
	if got := p.Neutral().MergeSHA; got != "" {
		t.Errorf("an open pull request's MergeSHA = %q, want none", got)
	}
	merged := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	p.MergedAt = &merged
	if got := p.Neutral().MergeSHA; got != "abc123" {
		t.Errorf("a merged pull request's MergeSHA = %q, want abc123", got)
	}
}

// A pull request counts as from a fork unless both repositories are named
// and are the same one (any letter case): what an unknown one is read as.
func TestChangeOfFromFork(t *testing.T) {
	t.Parallel()
	repo := func(name string) *github.Repo { return &github.Repo{FullName: name} }
	for name, c := range map[string]struct {
		head, base *github.Repo
		want       bool
	}{
		"another repository":    {repo("someone/r"), repo("o/r"), true},
		"same repository":       {repo("o/r"), repo("o/r"), false},
		"deleted fork":          {nil, repo("o/r"), true},
		"deleted fork, no name": {repo(""), repo("o/r"), true},
		"different letter case": {repo("Owner/Repo"), repo("owner/repo"), false},
		"nothing known":         {nil, nil, true},
		"only the head known":   {repo("someone/r"), nil, true},
		"base without a name":   {repo("someone/r"), repo(""), true},
	} {
		var p github.PullRequest
		p.Head.Repo, p.Base.Repo = c.head, c.base
		if got := p.Neutral().FromFork; got != c.want {
			t.Errorf("%s: FromFork = %v, want %v", name, got, c.want)
		}
	}
}

// memCarries is an in-memory approvals.CarryStore.
type memCarries struct {
	mu sync.Mutex
	m  map[string]approvals.Carry
}

func (s *memCarries) key(repo string, pr int, a, h string) string {
	return fmt.Sprint(repo, pr, a, h)
}

func (s *memCarries) ApprovalCarry(_ context.Context, repo string, pr int, a, h string) (approvals.Carry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.m[s.key(repo, pr, a, h)]
	return c, ok, nil
}

func (s *memCarries) SaveApprovalCarry(_ context.Context, repo string, pr int, a, h string, c approvals.Carry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]approvals.Carry{}
	}
	if _, ok := s.m[s.key(repo, pr, a, h)]; !ok {
		s.m[s.key(repo, pr, a, h)] = c
	}
	return nil
}

// #5061: the adapter reads how a head moved from GitHub (an httptest
// fake): a clean merge of main carries, a merge that resolved a conflict
// doesn't, and each head pair is read once, then served from what was
// saved.
func TestAdapterReadsHowAHeadMoved(t *testing.T) {
	t.Parallel()
	sha := func(c byte) string { return strings.Repeat(string(c), 40) }
	approved, clean, conflict, rewritten, mainOld, mainNew := sha('a'), sha('c'), sha('d'), sha('e'), sha('1'), sha('2')
	own := func(mb, hunk string) string {
		return `{"status":"diverged","merge_base_commit":{"sha":"` + mb + `"},"commits":[],
			"files":[{"filename":"a.go","status":"modified","sha":"b","patch":"` + hunk + `\n x\n-old\n+new"}]}`
	}
	var mu sync.Mutex
	calls := map[string]int{}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls[r.URL.Path]++
		mu.Unlock()
		p := strings.TrimPrefix(r.URL.Path, "/repos/acme/app")
		switch p {
		case "":
			io.WriteString(w, `{"id":42,"full_name":"acme/app","default_branch":"main","owner":{"login":"acme","id":7,"type":"Organization"}}`)
		case "/git/commits/" + clean:
			io.WriteString(w, `{"sha":"`+clean+`","parents":[{"sha":"`+approved+`"},{"sha":"`+mainNew+`"}]}`)
		case "/git/commits/" + conflict:
			io.WriteString(w, `{"sha":"`+conflict+`","parents":[{"sha":"`+approved+`"},{"sha":"`+mainNew+`"}]}`)
		case "/git/commits/" + rewritten:
			io.WriteString(w, `{"sha":"`+rewritten+`","parents":[{"sha":"`+mainOld+`"}]}`)
		case "/compare/" + mainNew + "...main":
			io.WriteString(w, `{"status":"ahead","ahead_by":1,"commits":[],"files":[]}`)
		case "/compare/main..." + approved:
			io.WriteString(w, own(mainOld, "@@ -1,2 +1,2 @@"))
		case "/compare/main..." + clean:
			io.WriteString(w, own(mainNew, "@@ -9,2 +9,2 @@"))
		case "/compare/main..." + conflict:
			io.WriteString(w, `{"status":"diverged","merge_base_commit":{"sha":"`+mainNew+`"},"commits":[],
				"files":[{"filename":"a.go","status":"modified","sha":"b","patch":"@@ -1,2 +1,2 @@\n x\n-old\n+resolved"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	a := NewAdapter(&github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}, "github", "", "")
	ctx := context.Background()
	repo, err := a.Repo(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	total := func() int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, c := range calls {
			n += c
		}
		return n
	}
	st := &memCarries{}
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		head  string
		carry bool
		why   approvals.CarryReason
	}{
		{clean, true, approvals.CarryClean},
		{conflict, false, approvals.CarryPatchesDiffer},
		{rewritten, false, approvals.CarryNotMerge},
	} {
		ask := approvals.CarryAsk{Repo: "acme/app", RepoID: repo.ID, PR: 5, Approved: approved, Head: tc.head, Base: "main", BaseHead: mainNew}
		got, err := approvals.CarryOver(ctx, a, st, ask, now)
		if err != nil || got.Carries != tc.carry || got.Reason != tc.why {
			t.Fatalf("head %.7s: %+v, %v; want carries %v (%s)", tc.head, got, err, tc.carry, tc.why)
		}
		before := total()
		again, err := approvals.CarryOver(ctx, a, st, ask, now.Add(time.Hour))
		if err != nil || again != got {
			t.Fatalf("head %.7s asked again: %+v, %v; want the saved %+v", tc.head, again, err, got)
		}
		if n := total() - before; n != 0 {
			t.Fatalf("head %.7s: a second ask made %d calls to GitHub, want none", tc.head, n)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls["/repos/acme/app/compare/main..."+rewritten] != 0 || calls["/repos/acme/app/compare/"+mainOld+"...main"] != 0 {
		t.Errorf("a head that isn't a merge must stop the reads: %v", calls)
	}
}

// #5061: a head moved on a repository the adapter hasn't read is not
// found, never a guess.
func TestAdapterReadHeadMoveUnknownRepo(t *testing.T) {
	t.Parallel()
	a := NewAdapter(&fakeAPI{full: "acme/app"}, "github", "", "")
	if _, err := a.ReadHeadMove(context.Background(), "99", "a", "b", "main"); !errors.Is(err, codehost.ErrNotFound) {
		t.Fatalf("err %v, want not found", err)
	}
}

func TestAdapterTellsRefusalsFromMissingRepositories(t *testing.T) {
	t.Parallel()
	body := func(m string) string { return `{"message":"` + m + `"}` }
	rate := &github.RateLimitError{}
	tests := []struct {
		name    string
		err     error
		missing bool
		refused string
		passes  bool
	}{
		{"404", &github.Error{Status: 404}, true, "", false},
		{"403 not accessible by integration", &github.Error{Status: 403, Body: body("Resource not accessible by integration")}, true, "", false},
		{"403 single sign-on", &github.Error{Status: 403, Body: body("Resource protected by organization SAML enforcement.")}, false, "Resource protected by organization SAML enforcement.", false},
		{"403 with no message", &github.Error{Status: 403}, false, "it gave no reason", false},
		{"rate limit keeps its own error", rate, false, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := NewAdapter(&fakeAPI{full: "acme/app", repoErr: tc.err}, "github", "https://github.com", "")
			_, err := a.Repo(context.Background(), "acme/app")
			var refused *codehost.RefusedError
			switch {
			case tc.missing:
				if !errors.Is(err, codehost.ErrNotFound) {
					t.Errorf("err = %v, want ErrNotFound", err)
				}
			case tc.passes:
				if err != tc.err {
					t.Errorf("err = %v, want the rate limit error itself", err)
				}
			default:
				if errors.Is(err, codehost.ErrNotFound) || !errors.As(err, &refused) || refused.Message != tc.refused {
					t.Errorf("err = %v, want a refusal saying %q", err, tc.refused)
				}
			}
		})
	}
}

// A cut list (github.ErrListCut) still gives the pull requests it read.
func TestOpenChangesKeepsCutList(t *testing.T) {
	t.Parallel()
	api := &cutAPI{&fakeAPI{full: "acme/app", head: "abc123"}}
	a := NewAdapter(api, "gh", "", "")
	ctx := context.Background()
	r, err := a.Repo(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	got, err := a.OpenChanges(ctx, r.ID)
	if err != nil || len(got) != 1 {
		t.Fatalf("OpenChanges = %d changes, %v; want 1 and no error", len(got), err)
	}
}

type cutAPI struct{ *fakeAPI }

func (c *cutAPI) OpenPulls(ctx context.Context, owner, name string) ([]github.PullRequest, error) {
	ps, _ := c.fakeAPI.OpenPulls(ctx, owner, name)
	return ps, github.ErrListCut
}
