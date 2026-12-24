package azuredevops

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// Pull requests whose completion the fake refuses, each in its own way.
const (
	policyPR    = 300 // 400: branch policies not met
	conflictPR  = 301 // accepted, but the merge has conflicts
	asyncPolPR  = 302 // accepted, but rejected by a policy
	failedPR    = 303 // accepted, but the merge failed
	forbiddenPR = 304 // 403: the connection may not complete it
	brokenPR    = 305 // 500
	oddPR       = 306 // 400 of a type Mergepace doesn't know
	abandonedPR = 307 // answers that it is abandoned
	otherRepoPR = 308 // answers another repository's pull request
	movedPR     = 309 // answers 200 with another source commit
	mergeConfPR = 310 // 400: a merge conflict
)

// mergeFake answers a pull request's update as Azure DevOps does: it
// completes only when lastMergeSourceCommit is the pull request's source
// commit. Its error answers quote the token, so a test sees it never
// reaches an error.
func mergeFake(w http.ResponseWriter, r *http.Request, n *counters) {
	n.merges.Add(1)
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	refuse := func(status int, typeKey string) {
		write(status, map[string]any{"$id": "1", "message": "TF401000: refused for " + token, "typeKey": typeKey, "errorCode": 0})
	}
	prefix := "/acme/_apis/git/repositories/" + repoID + "/pullRequests/"
	num, err := strconv.Atoi(strings.TrimPrefix(r.URL.EscapedPath(), prefix))
	if !strings.HasPrefix(r.URL.EscapedPath(), prefix) || err != nil || num == 999 {
		refuse(http.StatusNotFound, "GitPullRequestNotFoundException")
		return
	}
	b, _ := io.ReadAll(r.Body)
	n.mergeBody.Store(b)
	var in struct {
		Status                string `json:"status"`
		LastMergeSourceCommit struct {
			CommitID string `json:"commitId"`
		} `json:"lastMergeSourceCommit"`
	}
	if r.Header.Get("Content-Type") != "application/json" || json.Unmarshal(b, &in) != nil || in.Status != "completed" {
		refuse(http.StatusBadRequest, "InvalidArgumentValueException")
		return
	}
	if !strings.EqualFold(in.LastMergeSourceCommit.CommitID, sha(num)) {
		refuse(http.StatusConflict, "GitPullRequestStaleException")
		return
	}
	switch num {
	case policyPR:
		refuse(http.StatusBadRequest, "GitPullRequestPolicyNotMetException")
		return
	case forbiddenPR:
		refuse(http.StatusForbidden, "UnauthorizedRequestException")
		return
	case brokenPR:
		refuse(http.StatusInternalServerError, "")
		return
	case oddPR:
		refuse(http.StatusBadRequest, "SomethingNewException")
		return
	case mergeConfPR:
		refuse(http.StatusBadRequest, "GitPullRequestMergeConflictException")
		return
	}
	pr := fakePR(num)
	pr["status"], pr["mergeStatus"] = "completed", "queued"
	switch num {
	case conflictPR:
		pr["status"], pr["mergeStatus"] = "active", "conflicts"
	case asyncPolPR:
		pr["status"], pr["mergeStatus"] = "active", "rejectedByPolicy"
	case failedPR:
		pr["status"], pr["mergeStatus"] = "active", "failure"
	case abandonedPR:
		pr["status"], pr["mergeStatus"] = "abandoned", "notSet"
	case otherRepoPR:
		pr["repository"] = map[string]any{"id": siteID}
	case movedPR:
		pr["lastMergeSourceCommit"] = map[string]any{"commitId": sha(num + 1)}
	}
	write(http.StatusOK, pr)
}

func TestMergeCompletesAtExactlyTheHead(t *testing.T) {
	t.Parallel()
	srv, n := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	if err := a.Merge(context.Background(), strings.ToUpper(repoID), 1, strings.ToUpper(sha(1))); err != nil {
		t.Fatalf("Merge at the head = %v", err)
	}
	b, _ := n.mergeBody.Load().([]byte)
	var body map[string]any
	if err := json.Unmarshal(b, &body); err != nil {
		t.Fatalf("body %q: %v", b, err)
	}
	// Only the status and the commit: no auto-complete, no options that
	// would bypass a policy or pick another merge strategy.
	keys := make([]string, 0, len(body))
	for k := range body {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, []string{"lastMergeSourceCommit", "status"}) {
		t.Errorf("sent fields %v; want only status and lastMergeSourceCommit", keys)
	}
	if body["status"] != "completed" {
		t.Errorf("status = %v", body["status"])
	}
	if c, _ := body["lastMergeSourceCommit"].(map[string]any); c["commitId"] != sha(1) {
		t.Errorf("lastMergeSourceCommit = %v; want %s", body["lastMergeSourceCommit"], sha(1))
	}
	if n.merges.Load() != 1 {
		t.Errorf("%d updates sent; want 1", n.merges.Load())
	}
}

func TestMergeRefusals(t *testing.T) {
	t.Parallel()
	srv, n := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	a.http.Retries = 0 // the default: a write is still sent only once
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		number int
		sha    string
		want   error
		sends  int32
	}{
		{"moved source commit", 1, sha(2), codehost.ErrStale, 1},
		{"stale for the kit", 1, strings.Repeat("0", 40), codehost.ErrStale, 1},
		{"not a commit", 1, "abc", codehost.ErrStale, 0},
		{"answer with another commit", movedPR, sha(movedPR), codehost.ErrStale, 1},
		{"policies not met", policyPR, sha(policyPR), errPolicy, 1},
		{"rejected by a policy later", asyncPolPR, sha(asyncPolPR), errPolicy, 1},
		{"conflicts", conflictPR, sha(conflictPR), errConflicts, 1},
		{"conflict refused", mergeConfPR, sha(mergeConfPR), errConflicts, 1},
		{"merge failed", failedPR, sha(failedPR), errFailed, 1},
		{"abandoned", abandonedPR, sha(abandonedPR), errNotActive, 1},
		{"no permission", forbiddenPR, sha(forbiddenPR), errNoMerge, 1},
		{"another repository's answer", otherRepoPR, sha(otherRepoPR), errAnswer, 1},
		{"no such pull request", 999, sha(999), codehost.ErrNotFound, 1},
		{"not a pull request number", 0, sha(0), codehost.ErrNotFound, 0},
		{"not a repository ID", 1, sha(1), codehost.ErrNotFound, 0},
	} {
		before := n.merges.Load()
		repo := repoID
		if c.name == "not a repository ID" {
			repo = "../" + repoID
		}
		err := a.Merge(ctx, repo, c.number, c.sha)
		if !errors.Is(err, c.want) {
			t.Errorf("%s: Merge = %v; want %v", c.name, err, c.want)
		}
		if got := n.merges.Load() - before; got != c.sends {
			t.Errorf("%s: %d updates sent; want %d", c.name, got, c.sends)
		}
	}
	// Failures it can't name stay errors (fail closed), are sent once even
	// on a 500, and never carry the token or Azure DevOps's message.
	for _, number := range []int{brokenPR, oddPR} {
		before := n.merges.Load()
		err := a.Merge(ctx, repoID, number, sha(number))
		if r, ok := codehost.RefusedMerge(err); ok {
			t.Errorf("Merge(%d) with no clear answer is read as a refusal: %+v", number, r)
		}
		if err == nil || errors.Is(err, codehost.ErrStale) {
			t.Errorf("Merge(%d) = %v; want an error", number, err)
		} else if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "TF401000") {
			t.Errorf("Merge(%d) error %q holds the answer's text", number, err)
		}
		if got := n.merges.Load() - before; got != 1 {
			t.Errorf("Merge(%d): %d updates sent; want 1", number, got)
		}
	}
	for _, e := range []error{errPolicy, errConflicts, errNoMerge, errNotActive, errFailed} {
		if r, ok := codehost.RefusedMerge(e); !ok || (r.Why == codehost.MergeNoPermission) != (e == errNoMerge) {
			t.Errorf("%q is refused as %+v", e, r)
		}
		if !strings.Contains(e.Error(), ". ") && !strings.Contains(e.Error(), ": ") {
			t.Errorf("%q doesn't say what to do", e)
		}
	}
}

func TestMergeWithoutAWorkingConnection(t *testing.T) {
	t.Parallel()
	srv, n := fakeAzureDevOps(t)
	a := newAdapter(t, srv)
	a.token = func(context.Context) (string, error) { return "wrong-" + token, nil }
	if err := a.Merge(context.Background(), repoID, 1, sha(1)); !errors.Is(err, errSignIn) {
		t.Errorf("Merge with a token Azure DevOps doesn't take = %v; want the sign-in error", err)
	}
	a.token = func(context.Context) (string, error) { return "", errors.New("sealed " + token) }
	before := n.hits.Load()
	err := a.Merge(context.Background(), repoID, 1, sha(1))
	if !errors.Is(err, errToken) || strings.Contains(err.Error(), token) {
		t.Errorf("Merge without a token = %v; want errToken without the token", err)
	}
	if n.hits.Load() != before {
		t.Errorf("Merge without a token sent a request")
	}
}
