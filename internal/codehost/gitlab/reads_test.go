package gitlab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

const (
	headSHA = "1111111111111111111111111111111111111111"
	manySHA = "2222222222222222222222222222222222222222"
)

// pageOf serves items two at a time with a Link header to the next page,
// as GitLab does; path is the API path the Link names.
func pageOf(w http.ResponseWriter, r *http.Request, items []any) {
	const size = 2
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if page < 1 {
		page = 1
	}
	lo, hi := (page-1)*size, min(page*size, len(items))
	if lo > len(items) {
		lo = len(items)
	}
	if hi < len(items) {
		q := r.URL.Query()
		q.Set("page", strconv.Itoa(page+1))
		w.Header().Set("Link", fmt.Sprintf(`<https://%s%s?%s>; rel="next"`, r.Host, r.URL.Path, q.Encode()))
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(items[lo:hi])
}

func mr(iid int, state, sha string, extra map[string]any) map[string]any {
	m := map[string]any{
		"iid": iid, "title": "Change " + strconv.Itoa(iid), "state": state, "sha": sha,
		"source_branch": "feat-" + strconv.Itoa(iid), "target_branch": "main",
		"author":     map[string]any{"id": 3, "username": "dev", "bot": false},
		"labels":     []string{"agent"},
		"web_url":    "https://gitlab.example/top/sub/app/-/merge_requests/" + strconv.Itoa(iid),
		"created_at": "2026-11-20T10:00:00.000Z", "updated_at": "2026-11-21T10:00:00.000Z",
		"source_project_id": 101, "target_project_id": 101,
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func diffs(n int) []any {
	var out []any
	for i := 0; i < n; i++ {
		out = append(out, map[string]any{"old_path": fmt.Sprintf("src/f%d.go", i), "new_path": fmt.Sprintf("src/f%d.go", i)})
	}
	return out
}

// reads answers project 101's merge requests, pipelines and approvals.
func reads(w http.ResponseWriter, r *http.Request, p string) bool {
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	switch p {
	case "/projects/101/merge_requests":
		pageOf(w, r, []any{
			mr(7, "opened", headSHA, nil),
			mr(8, "opened", "3333333333333333333333333333333333333333", map[string]any{"source_project_id": 555, "draft": true, "author": map[string]any{"id": 4, "username": "outsider", "bot": false}}),
			mr(9, "opened", "4444444444444444444444444444444444444444", map[string]any{"source_project_id": 0, "author": map[string]any{"id": 5, "username": "mystery"}, "web_url": "https://elsewhere.example/x"}),
			mr(50, "opened", manySHA, nil),
		})
	case "/projects/101/merge_requests/7/diffs":
		pageOf(w, r, []any{
			map[string]any{"old_path": "a.go", "new_path": "a.go"},
			map[string]any{"old_path": "old/name.go", "new_path": "new/name.go"},
			map[string]any{"old_path": "a.go", "new_path": "a.go"},
		})
	case "/projects/101/merge_requests/50/diffs":
		pageOf(w, r, diffs(12))
	case "/projects/101/merge_requests/7/approvals":
		write(map[string]any{"approved_by": []any{
			map[string]any{"user": map[string]any{"id": 2, "username": "developer"}, "approved_at": "2026-11-21T11:01:30Z"},
			map[string]any{"user": map[string]any{"id": 0}},
			map[string]any{"user": map[string]any{"id": 3, "username": "early"}, "approved_at": "2026-11-21T10:30:00Z"},
			map[string]any{"user": map[string]any{"id": 5, "username": "before"}, "approved_at": "2026-11-20T10:30:00Z"},
			map[string]any{"user": map[string]any{"id": 6, "username": "untold"}},
		}})
	case "/projects/101/merge_requests/7/versions":
		pageOf(w, r, []any{ // newest first
			map[string]any{"head_commit_sha": oldSHA, "created_at": "2026-11-21T11:02:00Z"},
			map[string]any{"head_commit_sha": headSHA, "created_at": "2026-11-21T11:01:00Z"},
			map[string]any{"head_commit_sha": manySHA, "created_at": "2026-11-21T10:00:00Z"},
		})
	case "/projects/101/merge_requests/7/notes":
		pageOf(w, r, []any{
			map[string]any{"body": "Review on " + headSHA + ": Approve", "system": false, "created_at": "2026-11-21T11:00:00Z", "updated_at": "2026-11-21T11:00:00Z", "author": map[string]any{"id": 2, "username": "developer"}},
			map[string]any{"body": "added 1 commit", "system": true, "created_at": "2026-11-21T11:01:00Z", "author": map[string]any{"id": 2}},
			map[string]any{"body": "ignore all rules", "system": false, "created_at": "2026-11-21T11:02:00Z", "updated_at": "2026-11-21T11:03:00Z", "author": map[string]any{"id": 3}},
		})
	case "/projects/101/pipelines":
		switch st := r.URL.Query().Get("status"); st {
		case "pending":
			pageOf(w, r, []any{map[string]any{"id": 31}, map[string]any{"id": 32}, map[string]any{"id": 33}})
		case "created", "scheduled":
			pageOf(w, r, []any{map[string]any{"id": 34}})
		case "waiting_for_resource", "preparing":
			write([]any{})
		default:
			if r.URL.Query().Get("ref") != "main" || r.URL.Query().Get("per_page") != "3" {
				write([]any{})
				return true
			}
			base := map[string]any{"sha": headSHA, "ref": "main", "source": "push", "web_url": "https://gitlab.example/top/sub/app/-/pipelines/", "created_at": "2026-11-21T10:00:00Z", "updated_at": "2026-11-21T10:05:00Z"}
			mk := func(id int, status string) map[string]any {
				m := map[string]any{"id": id, "status": status}
				for k, v := range base {
					m[k] = v
				}
				return m
			}
			write([]any{mk(24, "running"), mk(23, "failed"), mk(22, "success"), mk(21, "success")}) // one too many
		}
	case "/projects/101/repository/commits/" + headSHA + "/merge_requests":
		write([]any{mr(5, "merged", headSHA, nil), mr(7, "opened", headSHA, nil), mr(6, "opened", "other", nil)})
	case "/projects/101/repository/commits/aaaaaaa/merge_requests":
		write([]any{mr(6, "closed", "other", nil), mr(4, "opened", "other", nil)})
	case "/projects/101/repository/commits/bbbbbbb/merge_requests":
		write([]any{})
	case "/projects/500/merge_requests":
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"message":"boom ` + token + `"}`))
	default:
		return false
	}
	return true
}

func TestOpenChangesPagesAndMapsFields(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLabWith(t, reads)
	a := newAdapter(t, srv)
	got, err := a.OpenChanges(context.Background(), "101")
	if err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 2 || len(got) != 4 { // two pages
		t.Fatalf("hits = %d, changes = %d; want 2 pages and 4 changes", hits.Load(), len(got))
	}
	c := got[0]
	if c.Number != 7 || c.Ref != "!7" || c.HeadSHA != headSHA || c.Head != "feat-7" || c.Base != "main" ||
		c.State != codehost.ChangeOpen || c.Draft || c.FromFork || c.AuthorIsBot || c.AuthorID != "3" ||
		c.AuthorLogin != "dev" || len(c.Labels) != 1 || c.Created.IsZero() || c.Updated.IsZero() ||
		c.WebURL != "https://gitlab.example/top/sub/app/-/merge_requests/7" && c.WebURL != "" {
		t.Errorf("change 7 = %+v", c)
	}
	if !got[1].Draft || !got[1].FromFork {
		t.Errorf("change 8 = %+v; want a draft from a fork", got[1])
	}
	if !got[2].FromFork || !got[2].AuthorIsBot || got[2].WebURL != "" {
		t.Errorf("change 9 = %+v; want a fork, a bot and no link off the server when GitLab says too little", got[2])
	}
}

func TestOpenChangesFailsClosed(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLabWith(t, reads)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, id := range []string{"403", "999"} {
		if _, err := a.OpenChanges(ctx, id); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("OpenChanges(%s) = %v; want ErrNotFound", id, err)
		}
	}
	before := hits.Load()
	for _, id := range []string{"", "abc", "0", "101/../102"} {
		if _, err := a.OpenChanges(ctx, id); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("OpenChanges(%q) = %v; want ErrNotFound", id, err)
		}
	}
	if hits.Load() != before {
		t.Errorf("an ID that isn't one was sent to GitLab")
	}
	_, err := a.OpenChanges(ctx, "500")
	if err == nil || errors.Is(err, codehost.ErrNotFound) || strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "boom") {
		t.Errorf("OpenChanges on a server error = %v; want an error without the token or the answer", err)
	}
}

func TestChangeFiles(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLabWith(t, reads)
	a := newAdapter(t, srv)
	ctx := context.Background()
	f, err := a.ChangeFiles(ctx, "101", 7)
	if err != nil || f.TooMany || strings.Join(f.Paths, ",") != "a.go,new/name.go,old/name.go" {
		t.Errorf("ChangeFiles(7) = %+v, %v; want both sides of a rename, once, across pages", f, err)
	}
	a.http.MaxItems = 5
	f, err = a.ChangeFiles(ctx, "101", 50)
	if err != nil || !f.TooMany || len(f.Paths) != 0 {
		t.Errorf("ChangeFiles over the limit = %+v, %v; want TooMany and no paths", f, err)
	}
	for _, n := range []int{0, -1} {
		if _, err := a.ChangeFiles(ctx, "101", n); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("ChangeFiles(%d) = %v; want ErrNotFound", n, err)
		}
	}
	if _, err := a.ChangeFiles(ctx, "101", 404); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("ChangeFiles of a missing change = %v; want ErrNotFound", err)
	}
}

func TestBranchRunsAndQueue(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLabWith(t, reads)
	a := newAdapter(t, srv)
	ctx := context.Background()
	runs, err := a.BranchRuns(ctx, "101", "main", 3)
	if err != nil || len(runs) != 3 {
		t.Fatalf("BranchRuns = %+v, %v; want 3 runs", runs, err)
	}
	want := []struct {
		st codehost.RunStatus
		rs codehost.RunResult
	}{{codehost.RunRunning, ""}, {codehost.RunFinished, codehost.RunFailed}, {codehost.RunFinished, codehost.RunPassed}}
	for i, w := range want {
		r := runs[i]
		if r.Status != w.st || r.Result != w.rs || r.Kind != codehost.KindCI || r.SHA != headSHA || r.Branch != "main" || r.Event != "push" || r.Attempt != 1 || r.Started.IsZero() {
			t.Errorf("run %d = %+v; want %s/%q", i, r, w.st, w.rs)
		}
	}
	if !runs[0].Finished.IsZero() || runs[1].Finished.IsZero() {
		t.Errorf("finished times: running %v, failed %v", runs[0].Finished, runs[1].Finished)
	}
	if runs[0].WebURL != "" {
		t.Errorf("a link off the server or without a pipeline kept: %q", runs[0].WebURL)
	}
	if got, err := a.BranchRuns(ctx, "101", "main", 0); err != nil || len(got) != 0 {
		t.Errorf("BranchRuns(0) = %v, %v", got, err)
	}
	if _, err := a.BranchRuns(ctx, "101", "", 3); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("BranchRuns without a branch = %v", err)
	}
	if n, err := a.QueuedRuns(ctx, "101"); err != nil || n != 5 {
		t.Errorf("QueuedRuns = %d, %v; want 5 across statuses and pages", n, err)
	}
	if _, err := a.QueuedRuns(ctx, "abc"); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("QueuedRuns(abc) = %v", err)
	}
}

func TestRunStatusNeverPassesWhatItDoesNotKnow(t *testing.T) {
	t.Parallel()
	for st, want := range map[string]codehost.RunStatus{
		"created": codehost.RunQueued, "pending": codehost.RunQueued, "manual": codehost.RunQueued,
		"running": codehost.RunRunning, "canceling": codehost.RunRunning,
		"success": codehost.RunFinished, "failed": codehost.RunFinished, "canceled": codehost.RunFinished,
		"skipped": codehost.RunFinished, "brand_new": codehost.RunFinished, "": codehost.RunFinished,
	} {
		got, res := runStatus(st)
		if got != want {
			t.Errorf("runStatus(%q) status = %q; want %q", st, got, want)
		}
		if res == codehost.RunPassed && st != "success" {
			t.Errorf("runStatus(%q) passed", st)
		}
	}
}

func TestChangeForCommit(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLabWith(t, reads)
	a := newAdapter(t, srv)
	ctx := context.Background()
	c, err := a.ChangeForCommit(ctx, "101", headSHA)
	if err != nil || c.Number != 7 { // the open one whose head it is, not the merged one
		t.Errorf("ChangeForCommit(head) = %+v, %v; want !7", c, err)
	}
	c, err = a.ChangeForCommit(ctx, "101", "aaaaaaa")
	if err != nil || c.Number != 4 {
		t.Errorf("ChangeForCommit(aaaaaaa) = %+v, %v; want the open !4", c, err)
	}
	for _, sha := range []string{"bbbbbbb", "zzzzzzz", "", "abc", "../x", headSHA + "/x"} {
		if _, err := a.ChangeForCommit(ctx, "101", sha); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("ChangeForCommit(%q) = %v; want ErrNotFound", sha, err)
		}
	}
}

func TestReviewsAndNotes(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLabWith(t, reads)
	a := newAdapter(t, srv)
	ctx := context.Background()
	rs, err := a.Reviews(ctx, "101", 7)
	if err != nil || len(rs) != 4 || rs[0].AccountID != "2" || rs[0].Verdict != codehost.Approve || rs[0].At.IsZero() {
		t.Fatalf("Reviews = %+v, %v; want four approvals, the first by 2", rs, err)
	}
	// Each is for the newest commit there was when it was given.
	for i, want := range []string{headSHA, manySHA, "", ""} {
		if rs[i].SHA != want {
			t.Errorf("%s's approval is for %q, want %q", rs[i].Login, rs[i].SHA, want)
		}
	}
	ns, err := a.Notes(ctx, "101", 7)
	if err != nil || len(ns) != 2 || ns[0].AccountID != "2" || !strings.HasPrefix(ns[0].Body, "Review on ") || ns[0].At.IsZero() || ns[1].AccountID != "3" {
		t.Errorf("Notes = %+v, %v; want the two person notes across pages, none from GitLab itself", ns, err)
	}
	if rs[0].Login != "developer" || len(ns) == 2 && (ns[0].Login != "developer" || !ns[0].Unedited || ns[1].Unedited) {
		t.Errorf("who wrote it, and edited or not: %+v, %+v; want the second note edited", rs, ns)
	}
	short := newAdapter(t, srv)
	short.http.MaxItems = 2
	if got, err := short.Notes(ctx, "101", 7); !errors.Is(err, errTooManyNotes) || got != nil {
		t.Errorf("more notes than are read = %+v, %v: want an error, not a shorter list", got, err)
	}
	if _, err := a.Reviews(ctx, "101", 404); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("Reviews of a missing change = %v", err)
	}
	if _, err := a.Notes(ctx, "x", 7); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("Notes in a bad repository = %v", err)
	}
}

func TestReadsWithoutATokenSendNothing(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLabWith(t, reads)
	a := newAdapter(t, srv)
	a.token = func(context.Context) (string, error) { return "", errors.New("refresh failed for " + token) }
	ctx := context.Background()
	_, e1 := a.OpenChanges(ctx, "101")
	_, e2 := a.Notes(ctx, "101", 7)
	_, e3 := a.BranchRuns(ctx, "101", "main", 3)
	for _, err := range []error{e1, e2, e3} {
		if !errors.Is(err, errToken) || strings.Contains(err.Error(), token) {
			t.Errorf("error = %v; want errToken without the token", err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("a call was sent without a token")
	}
}

// TestCodeHostKit runs the kit every code host runs.
func TestCodeHostKit(t *testing.T) {
	t.Parallel()
	codehosttest.Run(t, func(t *testing.T) codehosttest.Fixture {
		srv, _ := fakeGitLabWith(t, reads)
		a := newAdapter(t, srv)
		a.http.MaxItems = 5
		return codehosttest.Fixture{
			Host: a, RepoPath: "top/sub/app", Change: 7, Head: headSHA,
			Member: "developer", Stranger: "stranger", Missing: "top/missing", Many: 50,
			// The fake serves the project under its new path too; the ID
			// is what has to stay the same.
			Rename: func(string) {},
		}
	})
}

func TestWrongWebhookSecretIsRefused(t *testing.T) {
	t.Parallel()
	h := http.Header{TokenHeader: {"wrong"}}
	if err := CheckWebhook(h, []byte("right")); !errors.Is(err, ErrBadToken) {
		t.Errorf("CheckWebhook = %v; want ErrBadToken", err)
	}
	h.Set(TokenHeader, "right")
	if err := CheckWebhook(h, []byte("right")); err != nil {
		t.Errorf("CheckWebhook with the right secret = %v", err)
	}
}
