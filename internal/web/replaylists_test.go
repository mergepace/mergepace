package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

// fakeReplayLists is ReplayListStore in memory.
type fakeReplayLists struct {
	mu    sync.Mutex
	lists map[string][]byte
}

func (f *fakeReplayLists) SaveReplayList(_ context.Context, repo string, data []byte, _ time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lists[strings.ToLower(repo)] = append([]byte(nil), data...)
	return nil
}

func (f *fakeReplayLists) ReplayList(_ context.Context, repo string) ([]byte, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.lists[strings.ToLower(repo)]
	return d, ok, nil
}

// countingGitHub is fakeGitHub that counts changed-files reads.
func countingGitHub(t *testing.T, files *atomic.Int64) *httptest.Server {
	t.Helper()
	inner := fakeGitHub(t)
	t.Cleanup(inner.Close)
	proxy := githubtest.Proxy(inner)
	return githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/files") {
			files.Add(1)
		}
		proxy.ServeHTTP(w, r)
	}))
}

// A Report read saves the repository's kept list, and a new server copy
// (a deploy) loads it, so its first read reads no changed files again
// (#3452).
func TestReplayListSurvivesANewServerCopy(t *testing.T) {
	t.Parallel()

	var files atomic.Int64
	gh := countingGitHub(t, &files)
	defer gh.Close()
	lists := &fakeReplayLists{lists: map[string][]byte{}}

	first := newReplayApp(t, gh)
	first.ReplayLists = lists
	j := &job{ID: "j1", Repo: "acme/app", Days: 7, Started: first.Now()}
	first.addJob(j)
	first.run(j)
	if files.Load() == 0 {
		t.Fatal("the first read read no changed files: the test shows nothing")
	}
	if _, ok, _ := lists.ReplayList(context.Background(), "acme/app"); !ok {
		t.Fatal("the read saved no kept list")
	}

	files.Store(0)
	second := newReplayApp(t, gh)
	second.ReplayLists = lists
	j2 := &job{ID: "j2", Repo: "acme/app", Days: 7, Started: second.Now()}
	second.addJob(j2)
	second.run(j2)
	if n := files.Load(); n != 0 {
		t.Fatalf("the new copy read the changed files of %d pull requests again, want 0", n)
	}
	if done, rep := jobState(second, "j2"); !done || rep == nil || rep.FilesPending || rep.FilesFailed {
		t.Fatalf("the new copy's report isn't complete: done=%v rep=%+v", done, rep)
	}
}
