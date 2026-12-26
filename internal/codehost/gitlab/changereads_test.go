package gitlab

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

const (
	mergedSHA = "5555555555555555555555555555555555555555" // merges headSHA into the target
	oldSHA    = "6666666666666666666666666666666666666666" // merges another commit
)

// decisions answers what a merge decision reads of project 101's !7. !8 has a
// commit GitLab hasn't compared yet.
func decisions(w http.ResponseWriter, r *http.Request, p string) bool {
	obj := func(kv ...any) map[string]any {
		m := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	}
	pipe := func(id, project int, sha, ref, source, status string) any {
		return obj("id", id, "project_id", project, "sha", sha, "ref", ref, "source", source, "status", status)
	}
	switch p {
	case "/projects/101/merge_requests/7":
		_ = json.NewEncoder(w).Encode(mr(7, "opened", headSHA, obj("description", "Fixes mp-1", "has_conflicts", true, "merge_status", "cannot_be_merged",
			"diff_refs", obj("head_sha", headSHA, "start_sha", manySHA))))
	case "/projects/101/merge_requests/8":
		_ = json.NewEncoder(w).Encode(mr(8, "opened", headSHA, obj("has_conflicts", false, "merge_status", "checking", "diff_refs", obj("head_sha", manySHA))))
	case "/projects/101/merge_requests/7/diffs":
		pageOf(w, r, []any{
			obj("old_path", "a.sh", "new_path", "a.sh", "a_mode", "100644", "b_mode", "100644", "diff", "@@ -1,2 +1,3 @@\n-one\n+two\n+three\n same\n"),
			obj("old_path", "big", "new_path", "big", "a_mode", "100644", "b_mode", "100644", "diff", "", "too_large", true),
			obj("old_path", "lib", "new_path", "lib", "a_mode", "160000", "b_mode", "160000", "diff", "@@ -1 +1 @@\n-Subproject commit a\n+Subproject commit b\n"),
			obj("old_path", "x", "new_path", "y", "a_mode", "100644", "b_mode", "100644", "diff", "", "renamed_file", true),
			obj("old_path", "p.png", "new_path", "p.png", "a_mode", "100644", "b_mode", "100644", "diff", "Binary files a/p.png and b/p.png differ\n"),
			obj("old_path", "gone", "new_path", "gone", "a_mode", "100644", "b_mode", "100644", "diff", ""),
		})
	case "/projects/101/merge_requests/7/pipelines":
		pageOf(w, r, []any{
			pipe(9, 101, headSHA, "feat-7", "push", "success"),
			pipe(8, 101, headSHA, "feat-7", "push", "failed"),      // run again since
			pipe(7, 101, manySHA, "feat-7", "push", "failed"),      // another commit
			pipe(6, 555, headSHA, "feat-7", "push", "success"),     // the fork's own
			pipe(5, 101, headSHA, "feat-7", "external", "success"), // someone's word
			pipe(4, 101, headSHA, "refs/merge-requests/7/head", "merge_request_event", "running"),
		})
	case "/projects/101/merge_requests/8/pipelines":
		pageOf(w, r, []any{pipe(3, 101, headSHA, "feat-8", "external", "failed")})
	case "/projects/101/merge_requests/20/pipelines":
		pageOf(w, r, []any{ // each has Mergepace's own status in it, but the last two
			pipe(20, 101, headSHA, "a", "push", "running"),
			pipe(21, 101, headSHA, "b", "push", "failed"),
			pipe(22, 101, headSHA, "c", "push", "running"),
			pipe(23, 101, headSHA, "d", "external", "pending"),
			pipe(24, 101, headSHA, "e", "push", "failed"),
			pipe(25, 101, headSHA, "f", "push", "failed"),
			pipe(26, 101, headSHA, "g", "push", "canceled"),
		})
	case "/projects/101/repository/commits/" + headSHA + "/statuses":
		own := obj("name", "mergepace", "status", "pending", "target_url", "https://app.example/r/x")
		job := func(name, status string, allow bool) any {
			return obj("name", name, "status", status, "allow_failure", allow, "target_url", "https://"+r.Host+"/top/sub/app/-/jobs/1")
		}
		pageOf(w, r, map[string][]any{
			"20": {own, job("test", "success", false), job("lint", "failed", true), job("deploy", "manual", true), job("old", "skipped", false)},
			"21": {own, job("test", "failed", false), job("next", "created", false)},
			"22": {own, job("test", "success", false), job("next", "created", false)},
			"23": {own},
			"24": {job("mergepace", "failed", false), job("test", "success", false)}, // a job of the project's
			"25": {own},
			"26": {own, job("test", "canceled", false)},
		}[r.URL.Query().Get("pipeline_id")])
	case "/projects/101/merge_requests/9/pipelines":
		pageOf(w, r, []any{
			pipe(13, 101, mergedSHA, "refs/merge-requests/9/merge", "merge_request_event", "success"),
			pipe(12, 101, manySHA, "refs/merge-requests/9/merge", "merge_request_event", "failed"),
			pipe(11, 101, oldSHA, "refs/merge-requests/9/train", "merge_request_event", "success"),
			pipe(10, 101, mergedSHA, "refs/merge-requests/8/merge", "merge_request_event", "success"),
		})
	case "/projects/101/repository/commits/" + mergedSHA:
		_ = json.NewEncoder(w).Encode(obj("id", mergedSHA, "parent_ids", []string{manySHA, headSHA}))
	case "/projects/101/repository/commits/" + oldSHA:
		_ = json.NewEncoder(w).Encode(obj("id", oldSHA, "parent_ids", []string{headSHA, manySHA}))
	case "/projects/101/merge_requests/7/notes":
		pageOf(w, r, []any{
			obj("body", "changed target branch from `main` to `next`", "system", true, "created_at", "2026-11-21T11:01:00Z"),
			obj("body", "changed target branch, I think", "system", false, "created_at", "2026-11-21T11:02:00Z", "author", obj("id", 3)),
			obj("body", "added 1 commit", "system", true, "created_at", "2026-11-21T11:03:00Z"),
		})
	case "/projects/101/repository/compare":
		if q := r.URL.Query(); q.Get("from") != headSHA || q.Get("to") != "main" || q.Get("straight") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		_ = json.NewEncoder(w).Encode(obj("commits", []any{obj("id", manySHA)}, "diffs", []any{
			obj("old_path", "n", "new_path", "n", "new_file", true, "b_mode", "100644", "diff", "@@ -0,0 +1 @@\n+x\n"),
			obj("old_path", "lib", "new_path", "lib", "new_file", true, "b_mode", "160000", "diff", "@@ -0,0 +1 @@\n+Subproject commit b\n"),
			obj("old_path", "x", "new_path", "y", "renamed_file", true),
		}))
	case "/projects/101/members/all":
		pageOf(w, r, []any{
			obj("id", 1, "username", "ana", "access_level", 30, "state", "active"),
			obj("id", 2, "username", "reader", "access_level", 20, "state", "active"),
			obj("id", 3, "username", "left", "access_level", 40, "state", "blocked"),
			obj("id", 4, "username", "project_101_bot_ab", "access_level", 40, "state", "active"),
			obj("id", 5, "username", "ben", "access_level", 50, "state", "active"),
			obj("id", 6, "username", "duo-code-review-top", "access_level", 30, "state", "active"), // a service account
			obj("id", 8, "username", "unread", "access_level", 30, "state", "active"),
		})
	case "/users/1", "/users/5", "/users/6":
		id, _ := strconv.Atoi(strings.TrimPrefix(p, "/users/"))
		_ = json.NewEncoder(w).Encode(obj("id", id, "state", "active", "bot", id == 6))
	case "/projects/102/members/all":
		var many []any
		for id := 201; id <= 230; id++ {
			many = append(many, obj("id", id, "username", "m"+strconv.Itoa(id), "access_level", 30, "state", "active"))
		}
		pageOf(w, r, many)
	default:
		return false
	}
	return true
}

func TestWhatAMergeDecisionReads(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLabWith(t, decisions)
	a, ctx := newAdapter(t, srv), context.Background()

	d, err := a.ChangeDetail(ctx, "101", 7)
	if err != nil || d.HeadSHA != headSHA || d.BaseSHA != manySHA || d.Body != "Fixes mp-1" || d.Conflicts == nil || !*d.Conflicts {
		t.Errorf("the change: %+v, %v", d, err)
	}
	if _, err := a.ChangeDetail(ctx, "101", 8); !errors.Is(err, codehost.ErrStale) {
		t.Errorf("a commit not compared yet: %v, want ErrStale", err)
	}

	p, err := a.ChangePatches(ctx, "101", 7)
	if err != nil || !p.Complete || len(p.Files) != 6 {
		t.Fatalf("the files: %+v, %v", p, err)
	}
	if f := p.Files[0]; f.Additions != 2 || f.Deletions != 1 || f.Cut || f.Added[1] != (codehost.AddedLine{Line: 2, Text: "three"}) {
		t.Errorf("a changed file: %+v", f)
	}
	for i, want := range []struct{ cut, link bool }{{}, {cut: true}, {link: true}, {}, {}, {cut: true}} {
		if f := p.Files[i]; f.Cut != want.cut || f.Link != want.link {
			t.Errorf("%s: cut %v, link %v; want %v", f.Path, f.Cut, f.Link, want)
		}
	}
	if f := p.Files[3]; f.Path != "y" || f.Previous != "x" {
		t.Errorf("a renamed file: %+v", f)
	}

	ids := func(number int) string {
		runs, err := a.ChangeRuns(ctx, "101", number, headSHA)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range runs {
			out = append(out, r.ID)
		}
		return strings.Join(out, " ")
	}
	if got := ids(7); got != "9 4" {
		t.Errorf("the runs that count: %s, want 9 4", got)
	}
	if got := ids(9); got != "13" {
		t.Errorf("the tests of the merged result: %q, want 13", got)
	}
	if got := ids(8); got != "3" {
		t.Errorf("a failure someone posted: %q, want 3", got)
	}

	runs, err := a.ChangeRuns(ctx, "101", 20, headSHA)
	if err != nil {
		t.Fatal(err)
	}
	var said []string
	for _, r := range runs {
		said = append(said, r.ID+" "+cmp.Or(string(r.Result), string(r.Status)))
	}
	// 25 failed without a job, and 26 is newer (TestAPipelineWithoutAJob).
	if want := []string{"20 passed", "21 failed", "22 queued", "24 failed", "26 cancelled"}; !slices.Equal(said, want) {
		t.Errorf("with Mergepace's own status: %q, want %q", said, want)
	}

	if at, err := a.BaseChanges(ctx, "101", 7); err != nil || len(at) != 1 || at[0].Minute() != 1 {
		t.Errorf("the base branch changed at %v, %v", at, err)
	}
	ahead, err := a.AheadOf(ctx, "101", headSHA, "main")
	if err != nil || !ahead.Complete || !slices.Equal(ahead.Commits, []string{manySHA}) || !slices.Equal(ahead.Files, []string{"n", "lib", "y", "x"}) || !slices.Equal(ahead.Added, []string{"n"}) {
		t.Errorf("what main has that the change hasn't: %+v, %v", ahead, err)
	}
	if who, err := a.Writers(ctx, "101"); err != nil || !slices.Equal(who, []string{"ana", "ben", "unread"}) {
		t.Errorf("who can write: %v, %v", who, err)
	}
	for name, err := range map[string]error{
		"change":  second(a.ChangeDetail(ctx, "101", 99)),
		"files":   second(a.ChangePatches(ctx, "x", 7)),
		"runs":    second(a.ChangeRuns(ctx, "101", 7, "abc")),
		"writers": second(a.Writers(ctx, "../1")),
	} {
		if !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("%s that isn't there: %v", name, err)
		}
	}
}

// TestManyWritersCostFewReads: only some of the accounts are asked about.
func TestManyWritersCostFewReads(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		if id, ok := strings.CutPrefix(p, "/users/2"); ok {
			asked.Add(1)
			_, _ = w.Write([]byte(`{"id": 2` + id + `, "bot": true}`))
			return true
		}
		return decisions(w, r, p)
	})
	who, err := newAdapter(t, srv).Writers(context.Background(), "102")
	if err != nil || len(who) != 30-botReadsMax || asked.Load() != botReadsMax {
		t.Errorf("of 30 bots %d stay after %d reads, %v; want %d after %d", len(who), asked.Load(), err, 30-botReadsMax, botReadsMax)
	}
}

// A pipeline that failed before it had a job says nothing once a newer one ran.
// One that failed with a job is never hidden.
func TestAPipelineWithoutAJob(t *testing.T) {
	t.Parallel()
	const (
		own  = `{"name":"mergepace","status":"failed","target_url":"https://app.example/r/x"}`
		test = `{"name":"test","status":"success"}`
		bad  = `{"name":"test","status":"failed"}`
		said = `{"name":"other-ci","status":"failed","target_url":"https://ci.example/1"}`
	)
	pipe := func(id int, source, status, project string) string {
		return `{"id":` + strconv.Itoa(id) + `,"project_id":` + project + `,"sha":"` + headSHA + `","ref":"` + source + `","source":"` + source + `","status":"` + status + `"}`
	}
	for name, c := range map[string]struct {
		pipelines []string
		jobs      map[string]string // by pipeline; none: no job
		want      string
	}{
		"as seen on a real project": {[]string{pipe(3, "web", "failed", "101"), pipe(2, "merge_request_event", "failed", "101"), pipe(1, "push", "failed", "101")}, map[string]string{"3": test + "," + own}, "3 passed"},
		"the newer passed":          {[]string{pipe(2, "web", "success", "101"), pipe(1, "push", "failed", "101")}, nil, "2 passed"},
		"the newer failed":          {[]string{pipe(2, "web", "failed", "101"), pipe(1, "push", "failed", "101")}, map[string]string{"2": bad}, "2 failed"},
		"the newer has none either": {[]string{pipe(2, "web", "failed", "101"), pipe(1, "push", "failed", "101")}, nil, "2 failed, 1 failed"},
		"it is the newest":          {[]string{pipe(2, "push", "failed", "101"), pipe(1, "web", "success", "101")}, nil, "2 failed, 1 passed"},
		"only our own check in it":  {[]string{pipe(2, "web", "success", "101"), pipe(1, "push", "failed", "101")}, map[string]string{"1": own}, "2 passed"},
		"it ran a job":              {[]string{pipe(2, "web", "success", "101"), pipe(1, "push", "failed", "101")}, map[string]string{"1": bad}, "2 passed, 1 failed"},
		"another CI's failure":      {[]string{pipe(2, "web", "success", "101"), pipe(1, "external", "failed", "101")}, map[string]string{"1": said}, "2 passed, 1 failed"},
		"someone's word is newer":   {[]string{pipe(2, "external", "success", "101"), pipe(1, "push", "failed", "101")}, nil, "1 failed"},
		"a fork's own is newer":     {[]string{pipe(2, "web", "success", "555"), pipe(1, "push", "failed", "101")}, nil, "1 failed"},
	} {
		srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
			switch p {
			case "/projects/101/merge_requests/7/pipelines":
				_, _ = w.Write([]byte("[" + strings.Join(c.pipelines, ",") + "]"))
			case "/projects/101/repository/commits/" + headSHA + "/statuses":
				_, _ = w.Write([]byte("[" + c.jobs[r.URL.Query().Get("pipeline_id")] + "]"))
			default:
				return false
			}
			return true
		})
		runs, err := newAdapter(t, srv).ChangeRuns(context.Background(), "101", 7, headSHA)
		var got []string
		for _, r := range runs {
			got = append(got, r.ID+" "+string(r.Result))
		}
		if s := strings.Join(got, ", "); err != nil || s != c.want {
			t.Errorf("%s: %q, %v; want %q", name, s, err, c.want)
		}
	}
}

func second[T any](_ T, err error) error { return err }
