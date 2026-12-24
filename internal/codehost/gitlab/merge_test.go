package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// mergeRefusals are the merge requests of project 101 that GitLab won't
// merge, by the status it answers.
var mergeRefusals = map[string]int{
	"8":  http.StatusMethodNotAllowed,    // draft, threads open, pipeline required
	"9":  http.StatusNotAcceptable,       // conflicts
	"10": http.StatusUnprocessableEntity, // not mergeable as it stands
	"11": http.StatusUnauthorized,        // the token can't merge
	"12": http.StatusForbidden,
}

// merges answers PUT /projects/101/merge_requests/:iid/merge as GitLab
// does, and checks every merge request asks for exactly one commit, now.
// It says whether it handled the request.
func merges(t *testing.T, w http.ResponseWriter, r *http.Request, p string) bool {
	rest, ok := strings.CutPrefix(p, "/projects/101/merge_requests/")
	iid, ok2 := strings.CutSuffix(rest, "/merge")
	if !ok || !ok2 {
		return false
	}
	if r.Method != http.MethodPut || r.Header.Get("Content-Type") != "application/json" {
		t.Errorf("merge sent as %s %q; want a PUT of JSON", r.Method, r.Header.Get("Content-Type"))
	}
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("merge body: %v", err)
	}
	sha, _ := body["sha"].(string)
	want := map[string]any{"sha": sha, "merge_when_pipeline_succeeds": false, "auto_merge": false}
	if sha == "" || len(body) != len(want) {
		t.Errorf("merge body = %v; want exactly sha and auto-merge off (the project's own settings apply)", body)
	}
	for k, v := range want {
		if body[k] != v {
			t.Errorf("merge body %s = %v; want %v", k, body[k], v)
		}
	}
	write := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if status, ok := mergeRefusals[iid]; ok {
		write(status, map[string]any{"message": "refused " + token})
		return true
	}
	switch iid {
	case "7":
		if sha != headSHA {
			write(http.StatusConflict, map[string]any{"message": "SHA does not match HEAD of source branch: " + headSHA})
			return true
		}
		write(http.StatusOK, mr(7, "merged", headSHA, nil))
	case "13": // a problem on GitLab's side: it may or may not have merged
		write(http.StatusInternalServerError, map[string]any{"message": "boom " + token})
	case "14": // took it, but doesn't say it merged
		write(http.StatusOK, mr(14, "opened", sha, nil))
	case "15": // set to merge later instead
		write(http.StatusOK, mr(15, "opened", sha, map[string]any{"merge_when_pipeline_succeeds": true}))
	case "16": // merged, but another commit
		write(http.StatusOK, mr(16, "merged", manySHA, nil))
	case "17": // an answer that can't be read
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("merged, " + token))
	default:
		w.WriteHeader(http.StatusNotFound)
	}
	return true
}

func TestMergeAtTheHeadMerges(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLab(t)
	a := newAdapter(t, srv)
	if err := a.Merge(context.Background(), "101", 7, headSHA); err != nil {
		t.Fatalf("Merge at the head = %v", err)
	}
	if hits.Load() != 1 {
		t.Errorf("Merge made %d calls; want 1", hits.Load())
	}
}

func TestMergeAtAStaleCommitIsStale(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	err := a.Merge(context.Background(), "101", 7, manySHA)
	if !errors.Is(err, codehost.ErrStale) {
		t.Fatalf("Merge at a stale commit = %v; want ErrStale", err)
	}
}

func TestMergeRequestCarriesTheSHAAndNeverMergesLater(t *testing.T) {
	t.Parallel()
	var got []byte
	var method string
	srv, _ := fakeGitLabWith(t, func(w http.ResponseWriter, r *http.Request, p string) bool {
		if p != "/projects/101/merge_requests/7/merge" {
			return false
		}
		method = r.Method
		var b bytes.Buffer
		_, _ = b.ReadFrom(r.Body)
		got = b.Bytes()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(mr(7, "merged", headSHA, nil))
		return true
	})
	a := newAdapter(t, srv)
	if err := a.Merge(context.Background(), "101", 7, headSHA); err != nil {
		t.Fatal(err)
	}
	want := `{"sha":"` + headSHA + `","merge_when_pipeline_succeeds":false,"auto_merge":false}`
	if method != http.MethodPut || string(got) != want {
		t.Errorf("merge sent %s %s; want PUT %s", method, got, want)
	}
}

func TestMergeNotMergeableSaysWhatToDo(t *testing.T) {
	t.Parallel()
	srv, _ := fakeGitLab(t)
	a := newAdapter(t, srv)
	for number, words := range map[int]string{
		8:  "is a draft",
		9:  "has conflicts",
		10: "as it stands",
		11: "api scope",
		12: "api scope",
	} {
		err := a.Merge(context.Background(), "101", number, headSHA)
		if err == nil || errors.Is(err, codehost.ErrStale) || errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Merge of !%d = %v; want a plain error", number, err)
			continue
		}
		if r, ok := codehost.RefusedMerge(err); !ok || r.Status == 0 || (r.Why == codehost.MergeNoPermission) != (number == 11 || number == 12) {
			t.Errorf("Merge of !%d refused as %+v", number, r)
		}
		msg := err.Error()
		if !strings.Contains(msg, "!"+itoa(number)) || !strings.Contains(msg, words) {
			t.Errorf("Merge of !%d = %q; want it to name !%d and say %q", number, msg, number, words)
		}
		if strings.Contains(msg, token) || strings.Contains(msg, "refused") {
			t.Errorf("Merge of !%d = %q: holds the token or GitLab's answer", number, msg)
		}
	}
	if err := a.Merge(context.Background(), "101", 99, headSHA); !errors.Is(err, codehost.ErrNotFound) {
		t.Errorf("Merge of a merge request that isn't there = %v; want ErrNotFound", err)
	}
}

func TestMergeNeverGuessesItMerged(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLab(t)
	a := newAdapter(t, srv)
	a.http.Retries = 3 // a write is still sent only once
	for _, number := range []int{13, 14, 15, 16, 17} {
		before := hits.Load()
		err := a.Merge(context.Background(), "101", number, headSHA)
		if err == nil || errors.Is(err, codehost.ErrStale) {
			t.Errorf("Merge of !%d = %v; want an error", number, err)
			continue
		}
		if r, ok := codehost.RefusedMerge(err); ok {
			t.Errorf("Merge of !%d with no clear answer is read as a refusal: %+v", number, r)
		}
		if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), "boom") {
			t.Errorf("Merge of !%d = %q: holds the token or GitLab's answer", number, err)
		}
		if n := hits.Load() - before; n != 1 {
			t.Errorf("Merge of !%d made %d calls; want 1", number, n)
		}
	}
}

func TestMergeSendsNothingItCantName(t *testing.T) {
	t.Parallel()
	srv, hits := fakeGitLab(t)
	a := newAdapter(t, srv)
	ctx := context.Background()
	for _, id := range []string{"", "abc", "0", "-1", "01", "101/../102", "101%2F"} {
		if err := a.Merge(ctx, id, 7, headSHA); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Merge in repository %q = %v; want ErrNotFound", id, err)
		}
	}
	for _, n := range []int{0, -7} {
		if err := a.Merge(ctx, "101", n, headSHA); !errors.Is(err, codehost.ErrNotFound) {
			t.Errorf("Merge of %d = %v; want ErrNotFound", n, err)
		}
	}
	for _, sha := range []string{"", "1111111", headSHA[:39], headSHA + "1", strings.Repeat("g", 40), "HEAD"} {
		if err := a.Merge(ctx, "101", 7, sha); err == nil || errors.Is(err, codehost.ErrStale) {
			t.Errorf("Merge at %q = %v; want an error", sha, err)
		}
	}
	if hits.Load() != 0 {
		t.Errorf("%d merges were sent that name no one commit", hits.Load())
	}
	a.token = func(context.Context) (string, error) { return "", errors.New("refresh failed for " + token) }
	if err := a.Merge(ctx, "101", 7, headSHA); !errors.Is(err, errToken) || strings.Contains(err.Error(), token) {
		t.Errorf("Merge without a token = %v; want errToken", err)
	}
	if hits.Load() != 0 {
		t.Errorf("a merge was sent without a token")
	}
}
