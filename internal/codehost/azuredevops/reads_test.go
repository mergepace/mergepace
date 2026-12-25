package azuredevops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/codehost/codehosttest"
)

// People, as Azure DevOps IDs.
const (
	devID     = "aaaaaaaa-0000-0000-0000-00000000000d"
	otherID   = "aaaaaaaa-0000-0000-0000-00000000000e"
	rejectID  = "aaaaaaaa-0000-0000-0000-00000000000f"
	waitID    = "aaaaaaaa-0000-0000-0000-000000000010"
	noVoteID  = "aaaaaaaa-0000-0000-0000-000000000011"
	groupID   = "aaaaaaaa-0000-0000-0000-000000000012"
	serviceID = "aaaaaaaa-0000-0000-0000-000000000013"
)

const (
	openCount = 150 // open pull requests 1..openCount: two pages
	mergedPR  = 200
	closedPR  = 201
	forkPR    = 2
	manyPR    = 3 // 3,001 files
	pagedPR   = 4 // 250 files, three pages
	queued    = 250
)

// sha is a pull request's head commit.
func sha(i int) string { return fmt.Sprintf("%040x", 0xabc000+i) }

// mergeSHA is the commit a merged pull request became.
const mergeSHA = "fedcba9876543210fedcba9876543210fedcba98"

func repoRef() map[string]any {
	return map[string]any{"id": strings.ToUpper(repoID), "name": "api", "project": map[string]any{"id": projectID, "name": "Web App"}}
}

// fakePR is pull request i as the list answers it.
func fakePR(i int) map[string]any {
	p := map[string]any{
		"pullRequestId": i, "title": "Change " + strconv.Itoa(i), "status": "active", "isDraft": i == 5,
		"creationDate":  "2026-11-20T10:00:00.1234567Z",
		"sourceRefName": "refs/heads/feat-" + strconv.Itoa(i), "targetRefName": "refs/heads/main",
		"lastMergeSourceCommit": map[string]any{"commitId": strings.ToUpper(sha(i))},
		"createdBy":             map[string]any{"id": devID, "uniqueName": "dev@acme.example", "displayName": "Dev"},
		"labels":                []any{map[string]any{"name": "agent-ready", "active": true}, map[string]any{"name": "old", "active": false}},
		"repository":            repoRef(),
	}
	switch i {
	case forkPR:
		p["forkSource"] = map[string]any{"name": "refs/heads/x"}
		p["createdBy"] = map[string]any{"id": serviceID, "uniqueName": "Build\\service", "displayName": "Build Service"}
	case mergedPR:
		p["status"], p["closedDate"] = "completed", "2026-11-21T12:00:00Z"
		p["lastMergeCommit"] = map[string]any{"commitId": mergeSHA}
	case closedPR:
		p["status"], p["closedDate"] = "abandoned", "2026-11-22T12:00:00Z"
	}
	return p
}

func fakeFiles(n int) []any {
	out := make([]any, n)
	for i := range out {
		out[i] = map[string]any{"item": map[string]any{"path": fmt.Sprintf("/pkg/f%04d.go", i)}}
	}
	return out
}

// readsFake answers the reads of this part; false when the address isn't
// one of them.
func readsFake(w http.ResponseWriter, r *http.Request, n *counters) bool {
	write := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	q := r.URL.Query()
	num := func(key string) int { v, _ := strconv.Atoi(q.Get(key)); return v }
	prefix := "/acme/_apis/git/repositories/" + repoID
	p := r.URL.EscapedPath()
	switch {
	case p == "/acme/Web%20App/_apis/git/repositories/api-renamed" && n.renamed.Load():
		v := repoRef()
		v["name"], v["defaultBranch"] = "api-renamed", "refs/heads/main"
		write(map[string]any{"id": strings.ToUpper(repoID), "name": "api-renamed", "defaultBranch": "refs/heads/main", "project": v["project"]})
	case p == prefix+"/pullrequests":
		if q.Get("searchCriteria.status") != "active" {
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		top, skip := num("$top"), num("$skip")
		var list []any
		for i := skip + 1; i <= min(skip+top, openCount); i++ {
			list = append(list, fakePR(i))
		}
		write(map[string]any{"count": len(list), "value": list})
	case p == prefix+"/pullRequests/1":
		pr := fakePR(1)
		rv := func(id, name string, vote int, group bool) map[string]any {
			return map[string]any{"id": id, "uniqueName": name, "vote": vote, "isContainer": group}
		}
		pr["reviewers"] = []any{
			rv(waitID, "wait@acme.example", -5, false), rv(devID, "dev@acme.example", 10, false), rv(rejectID, "no@acme.example", -10, false),
			rv(otherID, "other@acme.example", 5, false), rv(noVoteID, "none@acme.example", 0, false),
			rv(groupID, "[acme]\\Team", 10, true), rv("not-an-id", "x@acme.example", 10, false),
		}
		write(pr)
	case p == prefix+"/pullRequests/1/threads":
		c := func(id, body, kind, at string, deleted bool) map[string]any {
			return map[string]any{"content": body, "commentType": kind, "publishedDate": at, "isDeleted": deleted,
				"lastContentUpdatedDate": map[bool]string{true: "2026-11-20T18:00:00Z", false: at}[body == "thanks"],
				"author":                 map[string]any{"id": id, "uniqueName": id}}
		}
		write(map[string]any{"value": []any{
			map[string]any{"comments": []any{
				c(otherID, "Review on abc: Approve", "text", "2026-11-20T12:00:00Z", false),
				c(devID, "thanks", "text", "2026-11-20T13:00:00Z", false),
				c(devID, "removed", "text", "2026-11-20T13:30:00Z", true),
			}},
			map[string]any{"comments": []any{c(otherID, "Earlier note", "text", "2026-11-20T11:00:00Z", false)}},
			map[string]any{"comments": []any{c(serviceID, "Reviewer voted 10", "system", "2026-11-20T14:00:00Z", false)}},
			map[string]any{"isDeleted": true, "comments": []any{c(devID, "gone", "text", "2026-11-20T15:00:00Z", false)}},
		}})
	case p == prefix+"/pullrequestquery" && r.Method == http.MethodPost:
		var in struct {
			Queries []struct {
				Items []string `json:"items"`
				Type  string   `json:"type"`
			} `json:"queries"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		var results []any
		for _, qu := range in.Queries {
			m := map[string]any{}
			for _, it := range qu.Items {
				switch {
				case qu.Type == "lastMergeCommit" && it == mergeSHA:
					m[it] = []any{fakePR(mergedPR)}
				case qu.Type == "commit" && it == sha(7):
					// the commit is in pull request 7 and also in 9, whose head is newer
					m[it] = []any{fakePR(9), fakePR(7)}
				case qu.Type == "commit" && it == sha(1000):
					m[it] = []any{fakePR(8)} // a pull request whose head is another commit
				default:
					m[it] = []any{}
				}
			}
			results = append(results, m)
		}
		write(map[string]any{"results": results})
	case strings.HasPrefix(p, prefix+"/pullRequests/"):
		parts := strings.Split(strings.TrimPrefix(p, prefix+"/pullRequests/"), "/")
		id, _ := strconv.Atoi(parts[0])
		if id < 1 || id > openCount || len(parts) < 2 {
			return false
		}
		if len(parts) == 2 && parts[1] == "iterations" {
			write(map[string]any{"value": []any{map[string]any{"id": 1}, map[string]any{"id": 2}}})
			return true
		}
		if len(parts) != 4 || parts[1] != "iterations" || parts[2] != "2" || parts[3] != "changes" {
			return false // only the newest iteration has changes
		}
		var all []any
		switch id {
		case manyPR:
			all = fakeFiles(3001)
		case pagedPR:
			all = fakeFiles(250)
		default:
			all = []any{
				map[string]any{"item": map[string]any{"path": "/src/a.go"}},
				map[string]any{"item": map[string]any{"path": "/src", "isFolder": true}},
				map[string]any{"item": map[string]any{"path": "/src/new.go"}, "originalPath": "/src/old.go"},
				map[string]any{"item": map[string]any{"path": "/src/a.go"}},
			}
		}
		top, skip := num("$top"), num("$skip")
		end := min(skip+top, len(all))
		out := map[string]any{"changeEntries": all[min(skip, end):end]}
		if end < len(all) {
			out["nextSkip"], out["nextTop"] = end, top
		} else {
			out["nextSkip"], out["nextTop"] = 0, 0
		}
		write(out)
	case p == "/acme/"+projectID+"/_apis/build/builds":
		if q.Get("repositoryId") != repoID || q.Get("repositoryType") != "TfsGit" {
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		build := func(id int, status, result string) map[string]any {
			return map[string]any{"id": id, "buildNumber": "2026." + strconv.Itoa(id), "status": status, "result": result,
				"sourceVersion": strings.ToUpper(sha(1)), "sourceBranch": "refs/heads/main", "reason": "individualCI",
				"queueTime": "2026-11-20T10:00:00Z", "startTime": "2026-11-20T10:01:00Z", "finishTime": "2026-11-20T10:05:00Z",
				"lastChangedDate": "2026-11-20T10:05:00Z", "definition": map[string]any{"name": "ci"},
				"_links": map[string]any{"web": map[string]any{"href": "https://" + r.Host + "/acme/Web%20App/_build/results?buildId=" + strconv.Itoa(id)}}}
		}
		if q.Get("statusFilter") == "notStarted" {
			start, _ := strconv.Atoi(q.Get("continuationToken"))
			end := min(start+num("$top"), queued)
			var list []any
			for i := start; i < end; i++ {
				list = append(list, build(1000+i, "notStarted", ""))
			}
			if end < queued {
				w.Header().Set("X-Ms-Continuationtoken", strconv.Itoa(end))
			}
			write(map[string]any{"value": list})
			return true
		}
		if q.Get("branchName") != "refs/heads/main" || q.Get("queryOrder") != "queueTimeDescending" {
			write(map[string]any{"value": []any{}})
			return true
		}
		list := []any{
			build(5, "completed", "succeeded"), build(4, "completed", "partiallySucceeded"), build(3, "completed", "canceled"),
			build(2, "inProgress", ""), build(1, "completed", "somethingNew"),
		}
		write(map[string]any{"value": list[:min(num("$top"), len(list))]})
	default:
		return false
	}
	return true
}

func TestAdapterPassesTheCodeHostKit(t *testing.T) {
	t.Parallel()
	codehosttest.Run(t, func(t *testing.T) codehosttest.Fixture {
		srv, n := fakeAzureDevOps(t)
		return codehosttest.Fixture{
			Host: newAdapter(t, srv), RepoPath: "acme/Web App/api", Change: 1, Head: sha(1),
			Member: "dev@acme.example", Stranger: "stranger@acme.example", Missing: "acme/Web App/nothere", Many: manyPR,
			Rename: func(string) { n.renamed.Store(true) },
		}
	})
}

func TestOpenChangesPagesAndMapsEachField(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	got, err := a.OpenChanges(context.Background(), strings.ToUpper(repoID))
	if err != nil || len(got) != openCount {
		t.Fatalf("OpenChanges = %d, %v; want %d across two pages", len(got), err, openCount)
	}
	c := got[0]
	if c.Number != 1 || c.Ref != "!1" || c.Title != "Change 1" || c.Head != "feat-1" || c.Base != "main" || c.HeadSHA != sha(1) ||
		c.AuthorID != devID || c.AuthorLogin != "dev@acme.example" || c.AuthorIsBot || c.Draft || c.State != codehost.ChangeOpen ||
		c.FromFork || !slices.Equal(c.Labels, []string{"agent-ready"}) ||
		c.WebURL != srv.URL+"/acme/Web%20App/_git/api/pullrequest/1" || c.Created.Year() != 2026 || c.Updated.IsZero() {
		t.Errorf("change 1 = %+v", c)
	}
	if !got[4].Draft {
		t.Errorf("change 5 isn't a draft: %+v", got[4])
	}
	if f := got[1]; !f.FromFork || !f.AuthorIsBot {
		t.Errorf("a fork's pull request by a service account = %+v; want from a fork, by a bot", f)
	}
	if got[openCount-1].Number != openCount {
		t.Errorf("last change = %d: the second page is missing", got[openCount-1].Number)
	}
}

func TestOpenChangesFailsClosed(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, id := range []string{"", "no-such-repo", "../x", lockedID, hiddenID} {
		if _, err := a.OpenChanges(ctx, id); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("OpenChanges(%q) = %v; want ErrNotFound", id, err)
		}
	}
}

func TestChangeFiles(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	f, err := a.ChangeFiles(ctx, repoID, 1)
	if err != nil || f.TooMany || !slices.Equal(f.Paths, []string{"src/a.go", "src/new.go", "src/old.go"}) {
		t.Errorf("files of 1 = %+v, %v; want the newest iteration's files, a rename under both names, no folder, no repeat", f, err)
	}
	f, err = a.ChangeFiles(ctx, repoID, pagedPR)
	if err != nil || f.TooMany || len(f.Paths) != 250 {
		t.Errorf("files of %d = %d, too many %v, %v; want 250 over three pages", pagedPR, len(f.Paths), f.TooMany, err)
	}
	f, err = a.ChangeFiles(ctx, repoID, manyPR)
	if err != nil || !f.TooMany || len(f.Paths) != 0 {
		t.Errorf("files of %d = %+v, %v; want too many to list", manyPR, f, err)
	}
	for _, n := range []int{0, -1, 999} {
		if _, err := a.ChangeFiles(ctx, repoID, n); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("ChangeFiles(%d) = %v; want ErrNotFound", n, err)
		}
	}
	if _, err := a.ChangeFiles(ctx, "nope", 1); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("ChangeFiles in a bad repository = %v", err)
	}
}

func TestBranchRunsAndQueuedRuns(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	runs, err := a.BranchRuns(ctx, repoID, "main", 10)
	if err != nil || len(runs) != 5 {
		t.Fatalf("BranchRuns = %d, %v", len(runs), err)
	}
	want := []struct {
		status codehost.RunStatus
		result codehost.RunResult
	}{
		{codehost.RunFinished, codehost.RunPassed},
		{codehost.RunFinished, codehost.RunFailed}, // partially succeeded isn't a pass
		{codehost.RunFinished, codehost.RunCancelled},
		{codehost.RunRunning, ""},
		{codehost.RunFinished, codehost.RunFailed}, // a result it doesn't know isn't a pass
	}
	for i, w := range want {
		if runs[i].Status != w.status || runs[i].Result != w.result || runs[i].Kind != codehost.KindCI {
			t.Errorf("run %d = %+v; want %s %q", i, runs[i], w.status, w.result)
		}
	}
	r := runs[0]
	if r.ID != "5" || r.Name != "ci" || r.SHA != sha(1) || r.Branch != "main" || r.Event != "push" || r.Started.IsZero() || r.Finished.IsZero() ||
		r.WebURL != srv.URL+"/acme/Web%20App/_build/results?buildId=5" {
		t.Errorf("run = %+v", r)
	}
	if two, _ := a.BranchRuns(ctx, repoID, "main", 2); len(two) != 2 {
		t.Errorf("BranchRuns(2) = %d runs", len(two))
	}
	if none, err := a.BranchRuns(ctx, repoID, "other", 5); err != nil || len(none) != 0 {
		t.Errorf("BranchRuns on another branch = %v, %v", none, err)
	}
	if none, err := a.BranchRuns(ctx, repoID, "main", 0); err != nil || none != nil {
		t.Errorf("BranchRuns(0) = %v, %v", none, err)
	}
	for _, b := range []string{"", "refs/heads/main", "a\nb"} {
		if _, err := a.BranchRuns(ctx, repoID, b, 5); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("BranchRuns(%q) = %v; want ErrNotFound", b, err)
		}
	}
	if _, err := a.BranchRuns(ctx, hiddenID, "main", 5); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("BranchRuns in a repository it can't read = %v", err)
	}
	if n, err := a.QueuedRuns(ctx, repoID); err != nil || n != queued {
		t.Errorf("QueuedRuns = %d, %v; want %d over three pages", n, err, queued)
	}
	if _, err := a.QueuedRuns(ctx, hiddenID); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("QueuedRuns in a repository it can't read = %v", err)
	}
}

func TestChangeForCommit(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	c, err := a.ChangeForCommit(ctx, repoID, strings.ToUpper(sha(7)))
	if err != nil || c.Number != 7 || c.State != codehost.ChangeOpen {
		t.Errorf("the head of 7 = %+v, %v; want pull request 7 (9 only contains it)", c, err)
	}
	c, err = a.ChangeForCommit(ctx, repoID, mergeSHA)
	if err != nil || c.Number != mergedPR || c.State != codehost.ChangeMerged || c.Merged.IsZero() {
		t.Errorf("a merge commit = %+v, %v; want the merged pull request", c, err)
	}
	for name, s := range map[string]string{"unknown": sha(5000), "another head": sha(1000), "not a commit": "abc", "path": "../../x"} {
		if _, err := a.ChangeForCommit(ctx, repoID, s); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("%s: error = %v; want ErrNotFound", name, err)
		}
	}
	if _, err := a.ChangeForCommit(ctx, "nope", sha(7)); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("bad repository: %v", err)
	}
}

func TestReviewsAreVotes(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	got, err := a.Reviews(context.Background(), repoID, 1)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]codehost.Verdict{devID: codehost.Approve, otherID: codehost.Approve, rejectID: codehost.RequestChanges, waitID: codehost.RequestChanges}
	if len(got) != len(want) {
		t.Fatalf("Reviews = %+v; want no vote, no group and no bad ID", got)
	}
	for _, r := range got {
		if want[r.AccountID] != r.Verdict || r.SHA != "" {
			t.Errorf("review = %+v; want %q and no commit (Azure DevOps keeps none with a vote)", r, want[r.AccountID])
		}
	}
	if _, err := a.Reviews(context.Background(), repoID, 999); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("Reviews of a missing pull request = %v", err)
	}
}

func TestNotesAreWhatPeopleWrote(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	got, err := a.Notes(context.Background(), repoID, 1)
	if err != nil {
		t.Fatal(err)
	}
	var bodies []string
	for _, n := range got {
		bodies = append(bodies, n.Body)
		if n.AccountID == "" || n.At.IsZero() || n.Login == "" || n.Unedited != (n.Body != "thanks") {
			t.Errorf("note = %+v", n)
		}
	}
	if want := []string{"Earlier note", "Review on abc: Approve", "thanks"}; !slices.Equal(bodies, want) {
		t.Errorf("notes = %q; want %q, oldest first, with no system line, no deleted comment and no deleted thread", bodies, want)
	}
	if _, err := a.Notes(context.Background(), repoID, 999); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("Notes of a missing pull request = %v", err)
	}
}

func TestReadsUseOnlyTheOrganizationAddress(t *testing.T) {
	t.Parallel()
	srv, _ := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	if u, err := a.repoURL(strings.ToUpper(repoID)); err != nil || !strings.HasPrefix(u, srv.URL+"/acme/_apis/git/repositories/") || strings.Contains(u, "?") {
		t.Errorf("repoURL = %q, %v", u, err)
	}
	if _, err := url.Parse(a.run(buildJSON{ID: 1}).WebURL); err != nil {
		t.Fatal(err)
	}
	if w := a.run(buildJSON{ID: 1, Links: struct {
		Web struct {
			Href string `json:"href"`
		} `json:"web"`
	}{Web: struct {
		Href string `json:"href"`
	}{"https://elsewhere.example/x"}}}).WebURL; w != "" {
		t.Errorf("a run's link to another address = %q; want none", w)
	}
}
